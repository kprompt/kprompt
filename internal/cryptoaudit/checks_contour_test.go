package cryptoaudit

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"
)

func httpProxy(name string, tls map[string]any) *unstructured.Unstructured {
	vh := map[string]any{"fqdn": name + ".example.com"}
	if tls != nil {
		vh["tls"] = tls
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "projectcontour.io/v1", "kind": "HTTPProxy",
		"metadata": map[string]any{"name": name, "namespace": "web"},
		"spec":     map[string]any{"virtualhost": vh},
	}}
}

// contourEnvoyPod is an Envoy pod as Contour's example manifests run it: an
// envoy container with a Contour shutdown-manager sidecar.
func contourEnvoyPod(name, envoyImage string, lbls map[string]string) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "projectcontour", Labels: lbls},
		Spec: corev1.PodSpec{
			InitContainers: []corev1.Container{{Name: "envoy-initconfig", Image: "ghcr.io/projectcontour/contour:v1.33.8"}},
			Containers: []corev1.Container{
				{Name: "shutdown-manager", Image: "ghcr.io/projectcontour/contour:v1.33.8"},
				{Name: "envoy", Image: envoyImage},
			},
		},
	}
}

var quickstart = map[string]string{"app": "envoy"}

func TestContourTLS(t *testing.T) {
	secret := map[string]any{"secretName": "web-tls"}
	tls13 := map[string]any{"secretName": "web-tls", "minimumProtocolVersion": "1.3"}
	cases := []struct {
		name    string
		pods    []corev1.Pod
		objs    []*unstructured.Unstructured
		want    map[string]string // code → reason
		notWant []string
	}{
		{
			name:    "default minimum on Envoy 1.38",
			pods:    []corev1.Pod{contourEnvoyPod("envoy-a", "docker.io/envoyproxy/envoy:distroless-v1.38.9", quickstart)},
			objs:    []*unstructured.Unstructured{httpProxy("shop", secret)},
			want:    map[string]string{"Crypto.ContourTLS12": "TLS12", "Crypto.ContourKeyExchangeUpgrade": ""},
			notWant: []string{"Crypto.ContourMaxTLS12", "Crypto.ContourKeyExchangeUnknown"},
		},
		{
			name:    "TLS 1.3 host on Envoy 1.40 has nothing to report",
			pods:    []corev1.Pod{contourEnvoyPod("envoy-a", "envoyproxy/envoy:v1.40.2", quickstart)},
			objs:    []*unstructured.Unstructured{httpProxy("shop", tls13)},
			notWant: []string{"Crypto.ContourTLS12", "Crypto.ContourKeyExchangeUpgrade", "Crypto.ContourKeyExchangeUnknown"},
		},
		{
			name: "invalid minimum means TLS 1.2",
			pods: []corev1.Pod{contourEnvoyPod("envoy-a", "envoyproxy/envoy:v1.40.2", quickstart)},
			objs: []*unstructured.Unstructured{httpProxy("shop", map[string]any{"secretName": "web-tls", "minimumProtocolVersion": "1.1"})},
			want: map[string]string{"Crypto.ContourTLS12": "TLS12"},
		},
		{
			name: "maximum 1.2 rules out hybrid",
			pods: []corev1.Pod{contourEnvoyPod("envoy-a", "envoyproxy/envoy:v1.40.2", quickstart)},
			objs: []*unstructured.Unstructured{httpProxy("legacy", map[string]any{"secretName": "web-tls", "maximumProtocolVersion": "1.2"})},
			want: map[string]string{"Crypto.ContourTLS12": "TLS12", "Crypto.ContourMaxTLS12": "MaxVersion"},
		},
		{
			name:    "passthrough and non-TLS hosts are skipped",
			objs:    []*unstructured.Unstructured{httpProxy("tcp", map[string]any{"passthrough": true}), httpProxy("plain", nil)},
			notWant: []string{"Crypto.ContourTLS12", "Crypto.ContourKeyExchangeUnknown"},
		},
		{
			name: "provisioner labels and bitnami tag without v",
			pods: []corev1.Pod{contourEnvoyPod("envoy-b", "bitnami/envoy:1.39.1-debian-12-r0", map[string]string{"app.kubernetes.io/name": "contour"})},
			objs: []*unstructured.Unstructured{httpProxy("shop", tls13)},
			want: map[string]string{"Crypto.ContourKeyExchangeUpgrade": ""},
		},
		{
			name: "oldest Envoy wins",
			pods: []corev1.Pod{
				contourEnvoyPod("envoy-a", "envoyproxy/envoy:v1.40.2", quickstart),
				contourEnvoyPod("envoy-b", "envoyproxy/envoy:v1.36.0", map[string]string{"app.kubernetes.io/name": "contour"}),
			},
			objs: []*unstructured.Unstructured{httpProxy("shop", tls13)},
			want: map[string]string{"Crypto.ContourKeyExchangeUpgrade": ""},
		},
		{
			name: "unreadable tag",
			pods: []corev1.Pod{contourEnvoyPod("envoy-a", "envoyproxy/envoy:latest", quickstart)},
			objs: []*unstructured.Unstructured{httpProxy("shop", tls13)},
			want: map[string]string{"Crypto.ContourKeyExchangeUnknown": ""},
		},
		{
			name: "an app=envoy pod without Contour is not Contour's",
			pods: []corev1.Pod{*istioPod("envoy-x", "other", "envoy", "envoyproxy/envoy:v1.30.0", quickstart)},
			objs: []*unstructured.Unstructured{httpProxy("shop", tls13)},
			want: map[string]string{"Crypto.ContourKeyExchangeUnknown": ""},
		},
		{
			name:    "no HTTPProxy at all",
			pods:    []corev1.Pod{contourEnvoyPod("envoy-a", "envoyproxy/envoy:v1.38.0", quickstart)},
			notWant: []string{"Crypto.ContourKeyExchangeUpgrade", "Crypto.ContourKeyExchangeUnknown"},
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
				if strings.HasPrefix(f.Code, "Crypto.Contour") {
					reason := ""
					if len(f.Evidence) > 0 {
						reason = f.Evidence[0].Reason
					}
					reasons[f.Code] = reason
				}
			}
			for c, reason := range tc.want {
				if got, ok := reasons[c]; !ok || got != reason {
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

func TestEnvoyTagMinor(t *testing.T) {
	for image, want := range map[string]int{
		"docker.io/envoyproxy/envoy:distroless-v1.38.9": 38, "envoyproxy/envoy:v1.40.2": 40,
		"bitnami/envoy:1.39.1-debian-12-r0": 39, "localhost:5000/envoy:v1.37": 37,
		"envoyproxy/envoy:latest": 0, "envoyproxy/envoy": 0, "envoyproxy/envoy:dev-2025.1.5": 0,
	} {
		if got := EnvoyTagMinor(image); got != want {
			t.Errorf("EnvoyTagMinor(%q) = %d, want %d", image, got, want)
		}
	}
}
