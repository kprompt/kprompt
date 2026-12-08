package cryptoaudit

import (
	"context"
	"crypto/tls"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kprompt/kprompt/internal/incident"
)

// istioEdgeClient runs one ingress gateway pod in istio-ingress behind a
// LoadBalancer Service that maps 443 → 8443 and 9443 → 9443, plus an unrelated
// LoadBalancer that selects other pods.
func istioEdgeClient(addr corev1.LoadBalancerIngress) *fake.Clientset {
	gwLabels := map[string]string{"istio": "ingressgateway", "app": "istio-ingressgateway"}
	return fake.NewSimpleClientset(
		istioPod("ingress-1", "istio-ingress", "istio-proxy", "docker.io/istio/proxyv2:1.32.0", gwLabels),
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "istio-ingressgateway", Namespace: "istio-ingress"},
			Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer, Selector: gwLabels, Ports: []corev1.ServicePort{
				{Name: "http2", Port: 80, TargetPort: intstr.FromInt32(8080)},
				{Name: "https", Port: 443, TargetPort: intstr.FromInt32(8443)},
				{Name: "tls-alt", Port: 9443, TargetPort: intstr.FromInt32(9443)},
			}},
			Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{addr}}},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "other", Namespace: "istio-ingress"},
			Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer, Selector: map[string]string{"app": "other"},
				Ports: []corev1.ServicePort{{Name: "web", Port: 8000}}},
			Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{IP: "192.0.2.99"}}}},
		},
	)
}

func istioServerHosts(port int64, mode string, hosts ...any) map[string]any {
	srv := istioServer(port, "s", mode, nil)
	srv["hosts"] = hosts
	return srv
}

func TestIstioGatewayProbeEndpoints(t *testing.T) {
	gw := istioGateway("edge",
		istioServerHosts(80, "", "*"), // plain HTTP: no TLS
		istioServerHosts(443, "SIMPLE", "shop/shop.example", "./api.example", "*.wild.example"),
		istioServerHosts(8443, "OPTIONAL_MUTUAL", "*"),   // targetPort 8443 → Service port 443, no SNI on an IP
		istioServerHosts(9443, "MUTUAL", "mtls.example"), // needs a client cert: skipped
		istioServerHosts(10443, "PASSTHROUGH", "pass.example"),
		istioServerHosts(7443, "SIMPLE", "noport.example"), // no Service port: skipped
	)
	cases := []struct {
		name string
		addr corev1.LoadBalancerIngress
		want []string
	}{
		{"ip address", corev1.LoadBalancerIngress{IP: "203.0.113.5"}, []string{
			"203.0.113.5:443||Gateway",
			"203.0.113.5:443|api.example|Gateway",
			"203.0.113.5:443|shop.example|Gateway",
		}},
		{"hostname address", corev1.LoadBalancerIngress{Hostname: "lb.example"}, []string{
			"lb.example:443|api.example|Gateway",
			"lb.example:443|lb.example|Gateway",
			"lb.example:443|shop.example|Gateway",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &Analyzer{Client: istioEdgeClient(tc.addr), Dynamic: newDynamic(gw)}
			s := &scan{a: a, out: &incident.Investigation{}, keys: map[string]int{}}
			var got []string
			for _, ep := range s.edgeEndpoints(context.Background()) {
				if ep.Source.Kind == "Service" {
					continue // the plain LoadBalancer Service probe is covered elsewhere
				}
				if ep.Source.APIVersion != "networking.istio.io/v1" || ep.Source.Name != "edge" {
					t.Fatalf("source: %+v", ep.Source)
				}
				got = append(got, ep.Address+"|"+ep.ServerName+"|"+ep.Source.Kind)
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("endpoints:\n got %v\nwant %v", got, tc.want)
			}
		})
	}
}

func TestIstioGatewayProbeSkips(t *testing.T) {
	client := istioEdgeClient(corev1.LoadBalancerIngress{IP: "203.0.113.5"})
	https := istioServerHosts(443, "SIMPLE", "shop.example")
	noSelector := istioGateway("no-selector", https)
	noSelector.Object["spec"].(map[string]any)["selector"] = map[string]any{}
	otherPods := istioGateway("other-pods", https)
	otherPods.Object["spec"].(map[string]any)["selector"] = map[string]any{"istio": "eastwestgateway"}
	a := &Analyzer{Client: client, Dynamic: newDynamic(noSelector, otherPods)}
	s := &scan{a: a, out: &incident.Investigation{}, keys: map[string]int{}}
	if eps := s.istioGatewayEndpoints(context.Background()); len(eps) != 0 {
		t.Fatalf("empty selector or no matching pods must give no endpoints: %+v", eps)
	}
	// A LoadBalancer in another namespace than the pods does not select them.
	moved := istioEdgeClient(corev1.LoadBalancerIngress{IP: "203.0.113.5"})
	svc, _ := moved.CoreV1().Services("istio-ingress").Get(context.Background(), "istio-ingressgateway", metav1.GetOptions{})
	_ = moved.CoreV1().Services("istio-ingress").Delete(context.Background(), svc.Name, metav1.DeleteOptions{})
	svc.Namespace, svc.ResourceVersion = "default", ""
	if _, err := moved.CoreV1().Services("default").Create(context.Background(), svc, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	a = &Analyzer{Client: moved, Dynamic: newDynamic(istioGateway("edge", https))}
	s = &scan{a: a, out: &incident.Investigation{}, keys: map[string]int{}}
	if eps := s.istioGatewayEndpoints(context.Background()); len(eps) != 0 {
		t.Fatalf("Service in another namespace: %+v", eps)
	}
}

func TestIstioGatewayProbeFindings(t *testing.T) {
	var probed []string
	a := &Analyzer{
		Client:         istioEdgeClient(corev1.LoadBalancerIngress{IP: "203.0.113.5"}),
		Dynamic:        newDynamic(istioGateway("edge", istioServerHosts(443, "SIMPLE", "shop.example"))),
		ProbeAPIServer: probeReturning(TLSObservation{}, fmt.Errorf("skip")),
		ProbeEndpoint: func(_ context.Context, ep Endpoint) (TLSObservation, error) {
			probed = append(probed, ep.Label())
			return TLSObservation{Endpoint: ep.Address, Version: tls.VersionTLS13, KeyExchange: tls.X25519}, nil
		},
		Now: func() time.Time { return testNow },
	}
	inv, err := a.Run(context.Background(), Request{Namespace: "istio-ingress", Probe: true})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range findingsWithCode(inv, "Crypto.EndpointClassicalKeyExchange") {
		for _, e := range f.Evidence {
			if e.Resource != nil && e.Resource.Kind == "Gateway" && e.Resource.APIVersion == "networking.istio.io/v1" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("want a classical key-exchange finding on the Istio Gateway; probed %v, findings %v", probed, codes(inv))
	}
}
