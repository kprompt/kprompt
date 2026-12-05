package cryptoaudit

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kprompt/kprompt/internal/incident"
)

func gatewayWithAddress(name, ns, addr string, listeners ...map[string]any) *unstructured.Unstructured {
	ls := make([]any, 0, len(listeners))
	for _, l := range listeners {
		ls = append(ls, l)
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1",
		"kind":       "Gateway",
		"metadata":   map[string]any{"name": name, "namespace": ns},
		"spec":       map[string]any{"listeners": ls},
		"status":     map[string]any{"addresses": []any{map[string]any{"type": "IPAddress", "value": addr}}},
	}}
}

func edgeClient() *fake.Clientset {
	return fake.NewSimpleClientset(
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop"},
			Spec: networkingv1.IngressSpec{TLS: []networkingv1.IngressTLS{
				{Hosts: []string{"shop.example", "*.shop.example"}},
			}},
			Status: networkingv1.IngressStatus{LoadBalancer: networkingv1.IngressLoadBalancerStatus{
				Ingress: []networkingv1.IngressLoadBalancerIngress{{IP: "203.0.113.7"}},
			}},
		},
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Name: "dns-only", Namespace: "shop"},
			Spec:       networkingv1.IngressSpec{TLS: []networkingv1.IngressTLS{{Hosts: []string{"api.shop.example"}}}},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "edge", Namespace: "edge"},
			Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer, Ports: []corev1.ServicePort{
				{Name: "http", Port: 80}, {Name: "https", Port: 443}, {Name: "dns", Port: 53, Protocol: corev1.ProtocolUDP},
			}},
			Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{Hostname: "lb.example"}}}},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "internal", Namespace: "edge"},
			Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeClusterIP, Ports: []corev1.ServicePort{{Port: 443}}},
		},
	)
}

func TestEdgeEndpointDiscovery(t *testing.T) {
	a := &Analyzer{
		Client: edgeClient(),
		Dynamic: newDynamic(
			gatewayWithAddress("public", "edge", "198.51.100.9",
				map[string]any{"name": "web", "protocol": "HTTP", "port": int64(80)},
				map[string]any{"name": "tls", "protocol": "HTTPS", "port": int64(8443), "hostname": "gw.example"},
			),
			gateway("pending", "edge", "HTTPS"), // no status address yet
		),
	}
	s := &scan{a: a, out: &incident.Investigation{}, keys: map[string]int{}}
	var got []string
	for _, ep := range s.edgeEndpoints(context.Background()) {
		got = append(got, ep.Address+"|"+ep.ServerName+"|"+ep.Source.Kind)
	}
	want := []string{
		"198.51.100.9:8443|gw.example|Gateway",
		"203.0.113.7:443|shop.example|Ingress",
		"api.shop.example:443|api.shop.example|Ingress",
		"lb.example:443|lb.example|Service",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("endpoints:\n got %v\nwant %v", got, want)
	}
}

func TestProbeFindings(t *testing.T) {
	leaf := CertInfo{KeyAlgo: "ECDSA", KeyBits: 256, NotBefore: testNow.AddDate(0, -1, 0), NotAfter: testNow.AddDate(0, 0, 3)}
	var mu sync.Mutex
	var probed []string
	a := &Analyzer{
		Client:         edgeClient(),
		Dynamic:        newDynamic(),
		ProbeAPIServer: probeReturning(TLSObservation{}, errors.New("skip")),
		ProbeEndpoint: func(_ context.Context, ep Endpoint) (TLSObservation, error) {
			mu.Lock()
			probed = append(probed, ep.Address)
			mu.Unlock()
			switch ep.ServerName {
			case "shop.example":
				return TLSObservation{Endpoint: ep.Address, Version: tls.VersionTLS13, KeyExchange: tls.X25519MLKEM768, Leaf: leaf}, nil
			case "lb.example":
				return TLSObservation{Endpoint: ep.Address, Version: tls.VersionTLS12, KeyExchange: tls.CurveP256, Leaf: leaf}, nil
			default:
				return TLSObservation{}, errors.New("i/o timeout")
			}
		},
		Now: func() time.Time { return testNow },
	}
	inv, err := a.Run(context.Background(), Request{Probe: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := incident.ValidateInvestigation(inv); err != nil {
		t.Fatalf("invalid: %v", err)
	}
	got := codes(inv)
	for c, n := range map[string]int{
		"Crypto.EndpointTLS":                  2,
		"Crypto.EndpointTLS12":                1,
		"Crypto.EndpointClassicalKeyExchange": 0, // TLS 1.2 is reported as TLS12, hybrid as nothing
		"Crypto.EndpointCertExpiringSoon":     2,
		"Crypto.ProbeUnreachable":             1,
	} {
		if got[c] != n {
			t.Errorf("%s = %d, want %d (%v)", c, got[c], n, got)
		}
	}
	if len(probed) != 3 {
		t.Errorf("probed %v, want 3 endpoints", probed)
	}
	if f := findingsWithCode(inv, "Crypto.ProbeUnreachable"); len(f) == 1 && !strings.Contains(f[0].Message, "api.shop.example") {
		t.Errorf("unreachable message: %s", f[0].Message)
	}

	// Without --probe nothing is dialed.
	probed = nil
	if _, err := a.Run(context.Background(), Request{}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(probed) != 0 {
		t.Fatalf("probe ran without opt-in: %v", probed)
	}
}

func TestProbeClassicalAndNoEndpoints(t *testing.T) {
	a := &Analyzer{
		Client:  edgeClient(),
		Dynamic: newDynamic(),
		ProbeEndpoint: func(_ context.Context, ep Endpoint) (TLSObservation, error) {
			return TLSObservation{Endpoint: ep.Address, Version: tls.VersionTLS13, KeyExchange: tls.X25519}, nil
		},
		Now: func() time.Time { return testNow },
	}
	inv, err := a.Run(context.Background(), Request{Namespace: "edge", Probe: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := codes(inv); got["Crypto.EndpointClassicalKeyExchange"] != 1 {
		t.Fatalf("classical KEX: %v", got)
	}
	inv, err = a.Run(context.Background(), Request{Namespace: "empty", Probe: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := codes(inv); got["Crypto.ProbeNoEndpoints"] != 1 {
		t.Fatalf("no endpoints: %v", got)
	}
}

func TestProbeCapsEndpoints(t *testing.T) {
	var objs []*unstructured.Unstructured
	listeners := []map[string]any{}
	for i := 0; i < maxProbeEndpoints+5; i++ {
		listeners = append(listeners, map[string]any{"name": fmt.Sprintf("l%d", i), "protocol": "TLS", "port": int64(10000 + i)})
	}
	objs = append(objs, gatewayWithAddress("many", "edge", "198.51.100.1", listeners...))
	var mu sync.Mutex
	n := 0
	a := &Analyzer{
		Client:  fake.NewSimpleClientset(),
		Dynamic: newDynamic(objs...),
		ProbeEndpoint: func(_ context.Context, ep Endpoint) (TLSObservation, error) {
			mu.Lock()
			n++
			mu.Unlock()
			return TLSObservation{Version: tls.VersionTLS13, KeyExchange: tls.X25519MLKEM768}, nil
		},
		Now: func() time.Time { return testNow },
	}
	inv, err := a.Run(context.Background(), Request{Namespace: "edge", Probe: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if n != maxProbeEndpoints {
		t.Fatalf("probed %d, want cap %d", n, maxProbeEndpoints)
	}
	found := false
	for _, d := range inv.Degraded {
		found = found || strings.HasPrefix(d, degradedProbe)
	}
	if !found {
		t.Fatalf("cap should be listed as degraded: %v", inv.Degraded)
	}
}

func TestDialEndpoint(t *testing.T) {
	// httptest's certificate is self-signed: verification fails, the handshake is still reported.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "https://")
	obs, err := DialEndpoint(context.Background(), Endpoint{Address: addr, ServerName: "example.com"}, 2*time.Second)
	if err != nil {
		t.Fatalf("DialEndpoint: %v", err)
	}
	if obs.Version != tls.VersionTLS13 || !hybridPQ(obs.KeyExchange) || obs.Leaf.KeyAlgo == "" || obs.Leaf.KeyAlgo == "unknown" {
		t.Fatalf("observation: %+v (kex %s)", obs, obs.KeyExchange)
	}
	if obs.Verified || obs.VerifyError != "issuer not trusted by this machine" {
		t.Fatalf("verification: verified=%v reason=%q", obs.Verified, obs.VerifyError)
	}
	if got := endpointSummary(obs); !strings.Contains(got, "X25519MLKEM768") || !strings.Contains(got, "not trusted here") {
		t.Fatalf("summary: %s", got)
	}

	old := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	old.TLS = &tls.Config{MaxVersion: tls.VersionTLS12}
	old.StartTLS()
	defer old.Close()
	obs, err = DialEndpoint(context.Background(), Endpoint{Address: strings.TrimPrefix(old.URL, "https://")}, 2*time.Second)
	if err != nil {
		t.Fatalf("DialEndpoint TLS 1.2: %v", err)
	}
	if obs.Version != tls.VersionTLS12 {
		t.Fatalf("version = %s, want TLS 1.2", tls.VersionName(obs.Version))
	}

	// A server that only speaks old TLS answers a modern ClientHello with a
	// protocol_version alert (level fatal, description 70).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Read(make([]byte, 4096))
		_, _ = c.Write([]byte{0x15, 0x03, 0x01, 0x00, 0x02, 0x02, 0x46})
	}()
	obs, err = DialEndpoint(context.Background(), Endpoint{Address: ln.Addr().String()}, 2*time.Second)
	if err != nil {
		t.Fatalf("DialEndpoint legacy: %v", err)
	}
	if !obs.NoModernTLS {
		t.Fatalf("legacy server not reported: %+v", obs)
	}

	if _, err := DialEndpoint(context.Background(), Endpoint{Address: "127.0.0.1:1"}, 500*time.Millisecond); err == nil {
		t.Fatal("closed port should fail")
	}
}

func TestLegacyVersion(t *testing.T) {
	if v := legacyVersion(errors.New("tls: server selected unsupported protocol version 301")); v != tls.VersionTLS10 {
		t.Fatalf("got %x", v)
	}
	if v := legacyVersion(errors.New("tls: server selected unsupported protocol version 304")); v != 0 {
		t.Fatalf("TLS 1.3 is not legacy: %x", v)
	}
	if v := legacyVersion(errors.New("connection reset")); v != 0 {
		t.Fatalf("got %x", v)
	}
}

func TestLegacyEndpointFinding(t *testing.T) {
	s := &scan{out: &incident.Investigation{}, keys: map[string]int{}, now: testNow}
	s.endpointFindings(Endpoint{Address: "198.51.100.1:443"}, TLSObservation{NoModernTLS: true})
	if got := codes(*s.out); got["Crypto.EndpointLegacyTLS"] != 1 {
		t.Fatalf("codes: %v", got)
	}
}
