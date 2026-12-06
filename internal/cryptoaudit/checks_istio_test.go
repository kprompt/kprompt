package cryptoaudit

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func istioServer(port int64, name, mode string, tls map[string]any) map[string]any {
	srv := map[string]any{"port": map[string]any{"number": port, "name": name, "protocol": "HTTPS"}, "hosts": []any{"*"}}
	if mode != "" {
		if tls == nil {
			tls = map[string]any{}
		}
		tls["mode"] = mode
	}
	if tls != nil {
		srv["tls"] = tls
	}
	return srv
}

func istioGateway(name string, servers ...any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "networking.istio.io/v1", "kind": "Gateway",
		"metadata": map[string]any{"name": name, "namespace": "istio-ingress"},
		"spec":     map[string]any{"selector": map[string]any{"istio": "ingressgateway"}, "servers": servers},
	}}
}

func istioMesh(mesh string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "istio", "namespace": "istio-system"},
		"data":     map[string]any{"mesh": mesh},
	}}
}

func istioPod(name, ns, container, image string, lbls map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: lbls},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: container, Image: image}}},
	}
}

func istioPods(istiod, proxy string) []corev1.Pod {
	var out []corev1.Pod
	if istiod != "" {
		out = append(out, *istioPod("istiod-1", "istio-system", "discovery", "docker.io/istio/pilot:"+istiod, map[string]string{"app": "istiod"}))
	}
	if proxy != "" {
		out = append(out, *istioPod("ingress-1", "istio-ingress", "istio-proxy", "docker.io/istio/proxyv2:"+proxy, map[string]string{"istio": "ingressgateway"}))
	}
	return out
}

func TestIstioGatewayTLS(t *testing.T) {
	https := istioServer(443, "https", "SIMPLE", nil)
	cases := []struct {
		name    string
		pods    []corev1.Pod
		objs    []*unstructured.Unstructured
		want    map[string]string // code → reason
		notWant []string
	}{
		{
			name: "istio 1.32, nothing configured",
			pods: istioPods("1.32.1", "1.32.1-distroless"),
			objs: []*unstructured.Unstructured{istioGateway("edge", https)},
			want: map[string]string{"Crypto.IstioGatewayTLS12": "TLS12", "Crypto.IstioGatewayClassicalKeyExchange": "NotConfigured"},
		},
		{
			name: "server curves without hybrid",
			pods: istioPods("1.32.0", "1.32.0"),
			objs: []*unstructured.Unstructured{istioGateway("edge",
				istioServer(443, "https", "MUTUAL", map[string]any{"minProtocolVersion": "TLSV1_3", "ecdhCurves": []any{"X25519"}}))},
			want:    map[string]string{"Crypto.IstioGatewayClassicalKeyExchange": "Override"},
			notWant: []string{"Crypto.IstioGatewayTLS12"},
		},
		{
			name:    "mesh defaults already TLS 1.3 and hybrid",
			pods:    istioPods("1.32.0", "1.32.0"),
			objs:    []*unstructured.Unstructured{istioGateway("edge", https), istioMesh("tlsDefaults:\n  minProtocolVersion: TLSV1_3\n  ecdhCurves: [X25519MLKEM768, X25519]\n")},
			notWant: []string{"Crypto.IstioGatewayTLS12", "Crypto.IstioGatewayClassicalKeyExchange", "Crypto.IstioGatewayKeyExchangeUnknown"},
		},
		{
			name: "istio 1.28 has mesh-wide curves only",
			pods: istioPods("1.28.5", "1.28.5"),
			objs: []*unstructured.Unstructured{istioGateway("edge", https)},
			want: map[string]string{"Crypto.IstioGatewayKeyExchangeMeshOnly": "MeshOnly"},
		},
		{
			name: "older proxy than istiod wins",
			pods: istioPods("1.32.0", "1.31.2"),
			objs: []*unstructured.Unstructured{istioGateway("edge", https)},
			want: map[string]string{"Crypto.IstioGatewayKeyExchangeMeshOnly": "MeshOnly"},
		},
		{
			name: "version not visible",
			objs: []*unstructured.Unstructured{istioGateway("edge", https)},
			want: map[string]string{"Crypto.IstioGatewayKeyExchangeUnknown": "Unknown"},
		},
		{
			name: "unreadable image tag",
			pods: istioPods("latest", "1.32.0"),
			objs: []*unstructured.Unstructured{istioGateway("edge", https)},
			want: map[string]string{"Crypto.IstioGatewayKeyExchangeUnknown": "Unknown"},
		},
		{
			name: "legacy minimum",
			pods: istioPods("1.32.0", "1.32.0"),
			objs: []*unstructured.Unstructured{istioGateway("edge", istioServer(443, "", "SIMPLE", map[string]any{"minProtocolVersion": "TLSV1_1"}))},
			want: map[string]string{"Crypto.IstioGatewayLegacyTLS": "LegacyTLS"},
		},
		{
			name: "passthrough, mesh mTLS and plain servers are skipped",
			pods: istioPods("1.32.0", "1.32.0"),
			objs: []*unstructured.Unstructured{istioGateway("edge",
				istioServer(443, "tls", "PASSTHROUGH", nil), istioServer(15443, "mtls", "ISTIO_MUTUAL", nil),
				istioServer(8443, "default-mode", "", map[string]any{}), istioServer(80, "http", "", nil), "not-a-map")},
			notWant: []string{"Crypto.IstioGatewayTLS12", "Crypto.IstioGatewayClassicalKeyExchange", "Crypto.IstioGatewayKeyExchangeUnknown"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			for i := range tc.pods {
				if err := client.Tracker().Add(&tc.pods[i]); err != nil {
					t.Fatal(err)
				}
			}
			inv := runPlus(t, Request{}, client, tc.objs...)
			reasons := map[string]string{}
			for _, f := range inv.Findings {
				if strings.HasPrefix(f.Code, "Crypto.IstioGateway") {
					reasons[f.Code] = f.Evidence[0].Reason
				}
			}
			for c, reason := range tc.want {
				if reasons[c] != reason {
					t.Errorf("%s: want reason %q, got %v", c, reason, reasons)
				}
			}
			for _, c := range tc.notWant {
				if _, ok := reasons[c]; ok {
					t.Errorf("unexpected %s: %v", c, reasons)
				}
			}
		})
	}
}

func TestIstioGatewayUnreadableMeshConfig(t *testing.T) {
	dyn := newDynamic(istioGateway("edge", istioServer(443, "https", "SIMPLE", nil)))
	dyn.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "istio", nil)
	})
	a := &Analyzer{Client: fake.NewSimpleClientset(), Dynamic: dyn, Now: func() time.Time { return testNow }}
	inv, err := a.Run(context.Background(), Request{Namespace: "istio-ingress"})
	if err != nil {
		t.Fatal(err)
	}
	for c := range codes(inv) {
		if strings.HasPrefix(c, "Crypto.IstioGateway") {
			t.Errorf("without mesh defaults kprompt must not guess, got %s", c)
		}
	}
	if !strings.Contains(strings.Join(inv.Degraded, ","), "istio-mesh-config") {
		t.Errorf("want istio-mesh-config degraded, got %v", inv.Degraded)
	}
}

func TestIstioMinorAndServers(t *testing.T) {
	for image, want := range map[string]int{
		"docker.io/istio/proxyv2:1.32.1": 32, "istio/pilot:1.28.5-distroless": 28, "gcr.io/x/proxyv2:v1.30": 30,
		"istio/proxyv2:latest": 0, "proxyv2": 0, "localhost:5000/istio/pilot:1.29.0": 29,
	} {
		if got := IstioMinor(image); got != want {
			t.Errorf("IstioMinor(%q) = %d, want %d", image, got, want)
		}
	}
	srv := IstioServer{Port: 443}
	mesh := IstioMeshTLS{MinProtocolVersion: "TLSV1_3", EcdhCurves: []string{"X25519"}}
	if srv.Label() != "port 443" || srv.EffectiveMin(IstioMeshTLS{}) != "TLSV1_2" || srv.EffectiveMin(mesh) != "TLSV1_3" || srv.EffectiveCurves(mesh)[0] != "X25519" {
		t.Fatal("server effective settings")
	}
	if toInt64(443) != 443 || toInt64(float64(8443)) != 8443 || toInt64("x") != 0 {
		t.Fatal("toInt64")
	}
}
