package cryptoaudit

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/kprompt/kprompt/internal/incident"
)

var testNow = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// genCert returns a self-signed certificate PEM. keyType is "rsa" or "ecdsa".
func genCert(t *testing.T, keyType string, bits int, notBefore, notAfter time.Time) []byte {
	t.Helper()
	var pub, priv any
	switch keyType {
	case "rsa":
		k, err := rsa.GenerateKey(rand.Reader, bits)
		if err != nil {
			t.Fatalf("rsa key: %v", err)
		}
		pub, priv = &k.PublicKey, k
	default:
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("ecdsa key: %v", err)
		}
		pub, priv = &k.PublicKey, k
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test.example"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, pub, priv)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func tlsSecret(name, ns string, crt []byte, annotations map[string]string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Annotations: annotations},
		Type:       corev1.SecretTypeTLS,
		Data: map[string][]byte{
			corev1.TLSCertKey:       crt,
			corev1.TLSPrivateKeyKey: []byte("-----BEGIN PRIVATE KEY-----\nTOP-SECRET-KEY-MATERIAL\n-----END PRIVATE KEY-----\n"),
		},
	}
}

// newDynamic registers objects under explicit resources: the fake tracker would
// otherwise guess "gatewaies" as the plural of Gateway.
func newDynamic(objs ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		certificateGVR:      "CertificateList",
		gatewayGVR:          "GatewayList",
		peerAuthGVR:         "PeerAuthenticationList",
		peerAuthV1beta1GVR:  "PeerAuthenticationList",
		vulnReportGVR:       "VulnerabilityReportList",
		gatewayClassGVR:     "GatewayClassList",
		ClientTrafficGVR:    "ClientTrafficPolicyList",
		IstioGatewayGVR:     "GatewayList",
		istioGatewayBetaGVR: "GatewayList",
		configMapGVR:        "ConfigMapList",
		TraefikTLSOptionGVR: "TLSOptionList",
		ContourHTTPProxyGVR: "HTTPProxyList",
	})
	byKind := map[string]schema.GroupVersionResource{
		"GatewayClass":        gatewayClassGVR,
		"ClientTrafficPolicy": ClientTrafficGVR,
		"Certificate":         certificateGVR,
		"Gateway":             gatewayGVR,
		"PeerAuthentication":  peerAuthGVR,
		"VulnerabilityReport": vulnReportGVR,
	}
	for _, o := range objs {
		gvr := byKind[o.GetKind()]
		switch o.GetAPIVersion() {
		case "networking.istio.io/v1":
			gvr = IstioGatewayGVR
		case "v1":
			gvr = configMapGVR
		case "traefik.io/v1alpha1":
			gvr = TraefikTLSOptionGVR
		case "projectcontour.io/v1":
			gvr = ContourHTTPProxyGVR
		}
		if err := dyn.Tracker().Create(gvr, o, o.GetNamespace()); err != nil {
			panic(err)
		}
	}
	return dyn
}

func certificate(name, ns, duration, rotation string) *unstructured.Unstructured {
	spec := map[string]any{"secretName": name + "-tls"}
	if duration != "" {
		spec["duration"] = duration
	}
	if rotation != "" {
		spec["privateKey"] = map[string]any{"rotationPolicy": rotation}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1",
		"kind":       "Certificate",
		"metadata":   map[string]any{"name": name, "namespace": ns},
		"spec":       spec,
	}}
}

func gateway(name, ns string, protocols ...string) *unstructured.Unstructured {
	listeners := make([]any, 0, len(protocols))
	for i, p := range protocols {
		listeners = append(listeners, map[string]any{"name": "l" + string(rune('a'+i)), "protocol": p, "port": int64(443)})
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1",
		"kind":       "Gateway",
		"metadata":   map[string]any{"name": name, "namespace": ns},
		"spec":       map[string]any{"gatewayClassName": "eg", "listeners": listeners},
	}}
}

func codes(inv incident.Investigation) map[string]int {
	m := map[string]int{}
	for _, f := range inv.Findings {
		m[f.Code]++
	}
	return m
}

func probeReturning(obs TLSObservation, err error) func(context.Context) (TLSObservation, error) {
	return func(context.Context) (TLSObservation, error) { return obs, err }
}

func TestRunClusterWide(t *testing.T) {
	nginx := "nginx"
	ecdsaSoon := genCert(t, "ecdsa", 0, testNow.AddDate(0, -2, 0), testNow.AddDate(0, 0, 10))
	rsaWeak := genCert(t, "rsa", 1024, testNow.AddDate(0, -1, 0), testNow.AddDate(1, 0, 0))
	expired := genCert(t, "ecdsa", 0, testNow.AddDate(-1, 0, 0), testNow.AddDate(0, 0, -1))
	clientCert := genCert(t, "rsa", 2048, testNow.AddDate(-1, 0, 0), testNow.AddDate(1, 0, 0)) // two-year validity

	client := fake.NewSimpleClientset(
		tlsSecret("api-tls", "payments", ecdsaSoon, map[string]string{certManagerNameAnnotation: "api"}),
		tlsSecret("legacy-tls", "payments", rsaWeak, nil),
		tlsSecret("old-tls", "shop", expired, map[string]string{certManagerNameAnnotation: "old"}),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "opaque", Namespace: "payments"}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{"x": []byte("y")}},
		&networkingv1.IngressClass{ObjectMeta: metav1.ObjectMeta{Name: "nginx"}, Spec: networkingv1.IngressClassSpec{Controller: ingressNginxController}},
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop"},
			Spec: networkingv1.IngressSpec{
				IngressClassName: &nginx,
				Rules:            []networkingv1.IngressRule{{Host: "shop.example"}},
			},
		},
		&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "ingress-nginx-controller", Namespace: "ingress-nginx"},
			Data:       map[string]string{"ssl-protocols": "TLSv1 TLSv1.2 TLSv1.3"},
		},
		apiServerPod("--etcd-servers=https://127.0.0.1:2379"),
	)
	dyn := newDynamic(
		certificate("api", "payments", "8760h", "Never"),
		certificate("short", "payments", "720h", "Always"),
		gateway("public", "edge", "HTTP"),
		gateway("secure", "edge", "HTTP", "HTTPS"),
	)

	a := &Analyzer{
		Client:  client,
		Dynamic: dyn,
		Config:  &rest.Config{Host: "https://k8s.example:6443", TLSClientConfig: rest.TLSClientConfig{CertData: clientCert}},
		ProbeAPIServer: probeReturning(TLSObservation{
			Endpoint:    "k8s.example:6443",
			Version:     tls.VersionTLS13,
			KeyExchange: tls.X25519,
			Leaf:        CertInfo{KeyAlgo: "ECDSA", KeyBits: 256, NotBefore: testNow.AddDate(0, -1, 0), NotAfter: testNow.AddDate(1, 0, 0)},
		}, nil),
		Now: func() time.Time { return testNow },
	}

	inv, err := a.Run(context.Background(), Request{Prompt: "crypto audit"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := incident.ValidateInvestigation(inv); err != nil {
		t.Fatalf("invalid investigation: %v", err)
	}
	got := codes(inv)

	want := []string{
		"Crypto.APIServerTLS",
		"Crypto.APIServerClassicalKeyExchange",
		"Crypto.KubeconfigClientCert",
		"Crypto.KubeconfigClientCertLongLived",
		"Crypto.TLSSecretExpiringSoon",
		"Crypto.TLSSecretWeakKey",
		"Crypto.TLSSecretManualRotation",
		"Crypto.TLSSecretExpired",
		"Crypto.CertManagerLongDuration",
		"Crypto.CertManagerKeyReuse",
		"Crypto.IngressWithoutTLS",
		"Crypto.IngressNginxRetired",
		"Crypto.IngressNginxLegacyTLS",
		"Crypto.GatewayWithoutTLS",
		"Crypto.KeyInventory",
		"Crypto.SecretsNotEncryptedAtRest",
	}
	for _, c := range want {
		if got[c] == 0 {
			t.Errorf("missing finding %s; got %v", c, got)
		}
	}
	for _, c := range []string{"Crypto.APIServerTLS12", "Crypto.APIServerLegacyTLS", "Crypto.TLSSecretUnparseable"} {
		if got[c] != 0 {
			t.Errorf("unexpected finding %s", c)
		}
	}
	// Only the unmanaged secret needs manual rotation; only one Gateway lacks TLS; only one cert is long-lived.
	for c, n := range map[string]int{"Crypto.TLSSecretManualRotation": 1, "Crypto.GatewayWithoutTLS": 1, "Crypto.CertManagerLongDuration": 1} {
		if got[c] != n {
			t.Errorf("%s count = %d, want %d", c, got[c], n)
		}
	}
	if len(inv.Degraded) != 0 {
		t.Errorf("unexpected degraded areas: %v", inv.Degraded)
	}
	if first := inv.Findings[0].Severity; first != incident.SeverityHigh {
		t.Errorf("findings not sorted by severity: first is %s", first)
	}
	if inv.Namespace != "all" || inv.Target == nil || inv.Target.Kind != "Cluster" {
		t.Errorf("unexpected scope: namespace=%q target=%+v", inv.Namespace, inv.Target)
	}

	raw, err := json.Marshal(inv)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if s := string(raw); strings.Contains(s, "TOP-SECRET-KEY-MATERIAL") || strings.Contains(s, "PRIVATE KEY") {
		t.Fatalf("output leaks private key material: %s", s)
	}
}

func TestAPIServerKeyExchange(t *testing.T) {
	leaf := CertInfo{KeyAlgo: "ECDSA", KeyBits: 256, NotBefore: testNow.AddDate(0, -1, 0), NotAfter: testNow.AddDate(1, 0, 0)}
	cases := []struct {
		name    string
		version uint16
		kex     tls.CurveID
		want    []string
		notWant []string
	}{
		{"hybrid ML-KEM", tls.VersionTLS13, tls.X25519MLKEM768, nil, []string{"Crypto.APIServerClassicalKeyExchange", "Crypto.APIServerTLS12"}},
		{"classical on TLS 1.3", tls.VersionTLS13, tls.CurveP256, []string{"Crypto.APIServerClassicalKeyExchange"}, []string{"Crypto.APIServerTLS12"}},
		{"TLS 1.2", tls.VersionTLS12, tls.CurveP256, []string{"Crypto.APIServerTLS12"}, []string{"Crypto.APIServerClassicalKeyExchange"}},
		{"legacy TLS 1.1", tls.VersionTLS11, tls.CurveP256, []string{"Crypto.APIServerLegacyTLS"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &Analyzer{
				Client:         fake.NewSimpleClientset(),
				Dynamic:        newDynamic(),
				ProbeAPIServer: probeReturning(TLSObservation{Endpoint: "k8s:6443", Version: tc.version, KeyExchange: tc.kex, Leaf: leaf}, nil),
				Now:            func() time.Time { return testNow },
			}
			inv, err := a.Run(context.Background(), Request{})
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			got := codes(inv)
			for _, c := range tc.want {
				if got[c] == 0 {
					t.Errorf("missing %s; got %v", c, got)
				}
			}
			for _, c := range tc.notWant {
				if got[c] != 0 {
					t.Errorf("unexpected %s", c)
				}
			}
		})
	}
}

func TestKubeadmOneYearClientCertIsNotLongLived(t *testing.T) {
	crt := genCert(t, "rsa", 2048, testNow.Add(-5*time.Minute), testNow.AddDate(1, 0, 0))
	a := &Analyzer{
		Client:         fake.NewSimpleClientset(),
		Dynamic:        newDynamic(),
		Config:         &rest.Config{Host: "https://k8s.example", TLSClientConfig: rest.TLSClientConfig{CertData: crt}},
		ProbeAPIServer: probeReturning(TLSObservation{}, errors.New("skip")),
		Now:            func() time.Time { return testNow },
	}
	inv, err := a.Run(context.Background(), Request{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := codes(inv); got["Crypto.KubeconfigClientCertLongLived"] != 0 || got["Crypto.KubeconfigClientCert"] != 1 {
		t.Fatalf("one-year kubeadm cert should be inventoried, not flagged: %v", got)
	}
}

func TestNamespaceScopeSkipsClusterChecks(t *testing.T) {
	a := &Analyzer{
		Client:  fake.NewSimpleClientset(),
		Dynamic: newDynamic(),
		Config:  &rest.Config{Host: "https://k8s.example"},
		ProbeAPIServer: func(context.Context) (TLSObservation, error) {
			t.Fatal("API server must not be probed for a namespace scan")
			return TLSObservation{}, nil
		},
		Now: func() time.Time { return testNow },
	}
	inv, err := a.Run(context.Background(), Request{Namespace: "payments"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if inv.Target == nil || inv.Target.Kind != "Namespace" || inv.Namespace != "payments" {
		t.Errorf("unexpected scope: %+v", inv.Target)
	}
	if !strings.Contains(inv.Summary, "no issues") {
		t.Errorf("summary = %q", inv.Summary)
	}
}

func TestDegradedAreas(t *testing.T) {
	client := fake.NewSimpleClientset()
	client.PrependReactor("list", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", errors.New("rbac"))
	})
	a := &Analyzer{
		Client:         client,
		ProbeAPIServer: probeReturning(TLSObservation{}, errors.New("connection refused")),
		Now:            func() time.Time { return testNow },
	}
	inv, err := a.Run(context.Background(), Request{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, area := range []string{"apiserver-tls", "secrets", "cert-manager", "gateway-api"} {
		found := false
		for _, d := range inv.Degraded {
			if d == area {
				found = true
			}
		}
		if !found {
			t.Errorf("degraded missing %q: %v", area, inv.Degraded)
		}
	}
	if inv.Confidence != 0.7 {
		t.Errorf("confidence = %v, want 0.7 when degraded", inv.Confidence)
	}
}

func TestMissingCRDsAreNotDegraded(t *testing.T) {
	dyn := newDynamic()
	notFound := func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "certificates"}, "")
	}
	dyn.PrependReactor("list", "certificates", notFound)
	dyn.PrependReactor("list", "gateways", notFound)
	a := &Analyzer{Client: fake.NewSimpleClientset(), Dynamic: dyn, Now: func() time.Time { return testNow }}
	inv, err := a.Run(context.Background(), Request{Namespace: "default"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(inv.Degraded) != 0 {
		t.Errorf("absent CRDs should not degrade: %v", inv.Degraded)
	}
}

func TestProbeAPIServerHandshake(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})

	obs, err := ProbeAPIServer(context.Background(), &rest.Config{Host: srv.URL, TLSClientConfig: rest.TLSClientConfig{CAData: ca}}, 3*time.Second)
	if err != nil {
		t.Fatalf("ProbeAPIServer: %v", err)
	}
	if obs.Version != tls.VersionTLS13 {
		t.Errorf("version = %s, want TLS 1.3", tlsVersionName(obs.Version))
	}
	if !hybridPQ(obs.KeyExchange) {
		t.Errorf("key exchange = %s, want a hybrid ML-KEM group (Go default since 1.24)", obs.KeyExchange)
	}
	if obs.Leaf.KeyAlgo == "unknown" || obs.Leaf.NotAfter.IsZero() {
		t.Errorf("leaf not described: %+v", obs.Leaf)
	}
}

func TestProbeAPIServerRejectsPlainHTTP(t *testing.T) {
	if _, err := ProbeAPIServer(context.Background(), &rest.Config{Host: "http://k8s.example:8080"}, time.Second); err == nil {
		t.Fatal("expected error for a non-https API server")
	}
}

func TestParseFirstCertSkipsKeys(t *testing.T) {
	crt := genCert(t, "ecdsa", 0, testNow.AddDate(0, -1, 0), testNow.AddDate(0, 1, 0))
	bundle := append([]byte("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"), crt...)
	cert, err := parseFirstCert(bundle)
	if err != nil {
		t.Fatalf("parseFirstCert: %v", err)
	}
	if got := describeCert(cert).Label(); got != "ECDSA P-256" {
		t.Errorf("label = %q, want ECDSA P-256", got)
	}
	if _, err := parseFirstCert([]byte("not pem")); err == nil {
		t.Error("expected error for non-PEM input")
	}
}
