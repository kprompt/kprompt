package cryptoaudit

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"
)

func envoyClass(name, controller string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "GatewayClass",
		"metadata": map[string]any{"name": name},
		"spec":     map[string]any{"controllerName": controller},
	}}
}

func clientTraffic(name, ns string, targets []any, tls map[string]any) *unstructured.Unstructured {
	spec := map[string]any{"targetRefs": targets}
	if tls != nil {
		spec["tls"] = tls
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.envoyproxy.io/v1alpha1", "kind": "ClientTrafficPolicy",
		"metadata": map[string]any{"name": name, "namespace": ns}, "spec": spec,
	}}
}

func gwRef(name, section string) map[string]any {
	r := map[string]any{"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": name}
	if section != "" {
		r["sectionName"] = section
	}
	return r
}

func envoyProxyPod(gw, ns, image string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "envoy-" + gw, Namespace: "envoy-gateway-system", Labels: map[string]string{
			envoyOwnerName: gw, envoyOwnerNamespace: ns,
		}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "envoy", Image: image}, {Name: "shutdown-manager", Image: "envoyproxy/gateway:v1.10.0"}}},
	}
}

func TestEnvoyGatewayTLS(t *testing.T) {
	eg := envoyClass("eg", envoyGatewayController)
	cases := []struct {
		name    string
		pods    []corev1.Pod
		objs    []*unstructured.Unstructured
		want    []string
		notWant []string
	}{
		{
			name: "envoy 1.39, no policy",
			pods: []corev1.Pod{*envoyProxyPod("web", "prod", "docker.io/envoyproxy/envoy:distroless-v1.39.6")},
			want: []string{"Crypto.GatewayTLS12", "Crypto.GatewayClassicalKeyExchange"},
		},
		{
			name:    "envoy 1.40 offers hybrid by default",
			pods:    []corev1.Pod{*envoyProxyPod("web", "prod", "docker.io/envoyproxy/envoy:distroless-v1.40.1")},
			want:    []string{"Crypto.GatewayTLS12"},
			notWant: []string{"Crypto.GatewayClassicalKeyExchange", "Crypto.GatewayKeyExchangeUnknown"},
		},
		{
			name: "envoy 1.38 cannot",
			pods: []corev1.Pod{*envoyProxyPod("web", "prod", "envoyproxy/envoy:distroless-v1.38.4")},
			want: []string{"Crypto.GatewayKeyExchangeUnsupported"},
		},
		{
			name: "no proxy pods visible",
			want: []string{"Crypto.GatewayKeyExchangeUnknown"},
		},
		{
			name: "policy overrides curves on 1.40, TLS 1.3 set",
			pods: []corev1.Pod{*envoyProxyPod("web", "prod", "envoyproxy/envoy:distroless-v1.40.1")},
			objs: []*unstructured.Unstructured{clientTraffic("tls", "prod", []any{gwRef("web", "")},
				map[string]any{"minVersion": "1.3", "ecdhCurves": []any{"X25519", "P-256"}})},
			want:    []string{"Crypto.GatewayClassicalKeyExchange"},
			notWant: []string{"Crypto.GatewayTLS12"},
		},
		{
			name: "legacy minimum",
			pods: []corev1.Pod{*envoyProxyPod("web", "prod", "envoyproxy/envoy:distroless-v1.40.1")},
			objs: []*unstructured.Unstructured{clientTraffic("tls", "prod", []any{gwRef("web", "")}, map[string]any{"minVersion": "1.1"})},
			want: []string{"Crypto.GatewayLegacyTLS"},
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
			objs := append([]*unstructured.Unstructured{eg, gateway("web", "prod", "HTTPS")}, tc.objs...)
			inv := runPlus(t, Request{}, client, objs...)
			got := codes(inv)
			for _, c := range tc.want {
				if got[c] == 0 {
					t.Errorf("missing %s: %v", c, got)
				}
			}
			for _, c := range tc.notWant {
				if got[c] > 0 {
					t.Errorf("unexpected %s: %v", c, got)
				}
			}
		})
	}
}

func TestEnvoyGatewayTLSSkips(t *testing.T) {
	passthrough := gateway("pt", "prod")
	_ = unstructured.SetNestedSlice(passthrough.Object, []any{map[string]any{"name": "tls", "protocol": "TLS", "port": int64(443), "tls": map[string]any{"mode": "Passthrough"}}}, "spec", "listeners")
	other := gateway("istio-gw", "prod", "HTTPS")
	_ = unstructured.SetNestedField(other.Object, "istio", "spec", "gatewayClassName")
	inv := runPlus(t, Request{}, fake.NewSimpleClientset(),
		envoyClass("eg", envoyGatewayController), envoyClass("istio", "istio.io/gateway-controller"), passthrough, other)
	for c := range codes(inv) {
		if strings.HasPrefix(c, "Crypto.Gateway") && c != "Crypto.GatewayWithoutTLS" {
			t.Errorf("passthrough and non-Envoy Gateways must be skipped, got %s", c)
		}
	}
}

func TestGatewayPolicies(t *testing.T) {
	items := []unstructured.Unstructured{
		*clientTraffic("wide", "prod", []any{gwRef("web", ""), gwRef("api", "")}, nil),
		*clientTraffic("listener", "prod", []any{gwRef("web", "https")}, nil),
		*clientTraffic("other", "prod", []any{gwRef("api", "")}, nil),
	}
	sel := clientTraffic("selected", "prod", nil, nil)
	_ = unstructured.SetNestedSlice(sel.Object, []any{map[string]any{"kind": "Gateway", "matchLabels": map[string]any{"tier": "edge"}}}, "spec", "targetSelectors")
	items = append(items, *sel)
	legacy := clientTraffic("legacy", "prod", nil, nil)
	delete(legacy.Object["spec"].(map[string]any), "targetRefs")
	_ = unstructured.SetNestedMap(legacy.Object, map[string]any{"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": "old"}, "spec", "targetRef")
	items = append(items, *legacy)

	wide, unclear := GatewayPolicies(items, "web")
	if wide == nil || wide.GetName() != "wide" {
		t.Fatalf("gateway-wide policy: %v", wide)
	}
	if len(unclear) != 2 || !strings.Contains(strings.Join(unclear, " "), "listener https") || !strings.Contains(strings.Join(unclear, " "), "targetSelectors") {
		t.Fatalf("unclear: %v", unclear)
	}
	if w, u := GatewayPolicies(items, "old"); w == nil || w.GetName() != "legacy" || len(u) != 1 {
		t.Fatalf("deprecated targetRef: %v %v", w, u)
	}
}

func TestEnvoyMinor(t *testing.T) {
	for image, want := range map[string]int{
		"docker.io/envoyproxy/envoy:distroless-v1.40.1": 40,
		"envoyproxy/envoy:v1.39.6":                      39,
		"registry.local:5000/envoy:v1.38-latest":        38,
		"envoyproxy/envoy:dev-latest":                   0,
		"envoyproxy/envoy@sha256:abc":                   0,
	} {
		if got := EnvoyMinor(image); got != want {
			t.Errorf("%s: got %d want %d", image, got, want)
		}
	}
}
