package cryptoaudit

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"
)

func tlsOption(name string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "traefik.io/v1alpha1", "kind": "TLSOption",
		"metadata": map[string]any{"name": name, "namespace": "traefik"},
		"spec":     spec,
	}}
}

func traefikPods(images ...string) []corev1.Pod {
	var out []corev1.Pod
	for i, img := range images {
		out = append(out, *istioPod("traefik-"+string(rune('a'+i)), "traefik", "traefik", img, map[string]string{"app.kubernetes.io/name": "traefik"}))
	}
	return out
}

func TestTraefikTLS(t *testing.T) {
	classical := map[string]any{"minVersion": "VersionTLS13", "curvePreferences": []any{"CurveP256", "X25519"}}
	cases := []struct {
		name    string
		pods    []corev1.Pod
		objs    []*unstructured.Unstructured
		want    map[string]string // code → reason
		notWant []string
	}{
		{
			name: "default option without minVersion on v3.5",
			pods: traefikPods("traefik:v3.5.2"),
			objs: []*unstructured.Unstructured{tlsOption("default", map[string]any{})},
			want: map[string]string{"Crypto.TraefikTLS12": "TLS12"},
			notWant: []string{"Crypto.TraefikClassicalKeyExchange", "Crypto.TraefikKeyExchangeUpgrade",
				"Crypto.TraefikKeyExchangeUnknown", "Crypto.TraefikDefaultTLS12"},
		},
		{
			name:    "explicit classical curves on v3.5",
			pods:    traefikPods("docker.io/traefik:v3.5.0"),
			objs:    []*unstructured.Unstructured{tlsOption("default", classical)},
			want:    map[string]string{"Crypto.TraefikClassicalKeyExchange": "Override"},
			notWant: []string{"Crypto.TraefikTLS12"},
		},
		{
			name: "explicit classical curves on v3.4 cannot name the hybrid group",
			pods: traefikPods("traefik:v3.4.5"),
			objs: []*unstructured.Unstructured{tlsOption("strict", classical)},
			want: map[string]string{"Crypto.TraefikKeyExchangeUpgrade": "Unsupported"},
		},
		{
			name: "k3s Traefik 3.3 predates the hybrid default",
			pods: traefikPods("rancher/mirrored-library-traefik:3.3.6"),
			objs: []*unstructured.Unstructured{tlsOption("default", map[string]any{"minVersion": "VersionTLS12"})},
			want: map[string]string{"Crypto.TraefikTLS12": "TLS12", "Crypto.TraefikKeyExchangeUpgrade": "Unsupported"},
		},
		{
			name: "v3.4.0 and v3.4.1 still build with go 1.23",
			pods: traefikPods("traefik:v3.4.1"),
			objs: []*unstructured.Unstructured{tlsOption("default", map[string]any{"minVersion": "VersionTLS13"})},
			want: map[string]string{"Crypto.TraefikKeyExchangeUpgrade": "Unsupported"},
		},
		{
			name:    "v3.4.2 offers the hybrid group by default",
			pods:    traefikPods("traefik:v3.4.2"),
			objs:    []*unstructured.Unstructured{tlsOption("default", map[string]any{"minVersion": "VersionTLS13"})},
			notWant: []string{"Crypto.TraefikKeyExchangeUpgrade", "Crypto.TraefikKeyExchangeUnknown", "Crypto.TraefikTLS12"},
		},
		{
			name: "v3.4 without a patch number is unknown",
			pods: traefikPods("traefik:3.4"),
			objs: []*unstructured.Unstructured{tlsOption("default", map[string]any{"minVersion": "VersionTLS13"})},
			want: map[string]string{"Crypto.TraefikKeyExchangeUnknown": "Unknown"},
		},
		{
			name: "oldest pod wins",
			pods: traefikPods("traefik:v3.5.1", "traefik:v3.3.0"),
			objs: []*unstructured.Unstructured{tlsOption("default", map[string]any{"minVersion": "VersionTLS13"})},
			want: map[string]string{"Crypto.TraefikKeyExchangeUpgrade": "Unsupported"},
		},
		{
			name: "no visible pods",
			objs: []*unstructured.Unstructured{tlsOption("default", map[string]any{"minVersion": "VersionTLS13"})},
			want: map[string]string{"Crypto.TraefikKeyExchangeUnknown": "Unknown"},
		},
		{
			name: "unreadable tag",
			pods: traefikPods("traefik:v3.5.0", "traefik:latest"),
			objs: []*unstructured.Unstructured{tlsOption("default", map[string]any{"minVersion": "VersionTLS13"})},
			want: map[string]string{"Crypto.TraefikKeyExchangeUnknown": "Unknown"},
		},
		{
			name: "legacy minimum",
			pods: traefikPods("traefik:v3.5.0"),
			objs: []*unstructured.Unstructured{tlsOption("old-clients", map[string]any{"minVersion": "VersionTLS11"})},
			want: map[string]string{"Crypto.TraefikLegacyTLS": "LegacyTLS"},
		},
		{
			name:    "maxVersion TLS 1.2 rules out hybrid",
			pods:    traefikPods("traefik:v3.5.0"),
			objs:    []*unstructured.Unstructured{tlsOption("capped", map[string]any{"maxVersion": "VersionTLS12", "curvePreferences": []any{"X25519"}})},
			want:    map[string]string{"Crypto.TraefikMaxTLS12": "MaxVersion", "Crypto.TraefikTLS12": "TLS12"},
			notWant: []string{"Crypto.TraefikClassicalKeyExchange"},
		},
		{
			name:    "post-quantum list already set",
			pods:    traefikPods("traefik:v3.6.0"),
			objs:    []*unstructured.Unstructured{tlsOption("default", map[string]any{"minVersion": "VersionTLS13", "curvePreferences": []any{"SecP256r1MLKEM768", "CurveP256"}})},
			notWant: []string{"Crypto.TraefikClassicalKeyExchange", "Crypto.TraefikTLS12"},
		},
		{
			name:    "running Traefik without a default TLSOption",
			pods:    traefikPods("traefik:v3.5.0"),
			objs:    []*unstructured.Unstructured{tlsOption("strict", map[string]any{"minVersion": "VersionTLS13"})},
			want:    map[string]string{"Crypto.TraefikDefaultTLS12": ""}, // no object: guidance only
			notWant: []string{"Crypto.TraefikKeyExchangeUpgrade", "Crypto.TraefikKeyExchangeUnknown"},
		},
		{
			name: "old Traefik with no TLSOption at all",
			pods: traefikPods("traefik:v3.3.6"),
			want: map[string]string{"Crypto.TraefikDefaultTLS12": "", "Crypto.TraefikKeyExchangeUpgrade": ""},
		},
		{
			name:    "no Traefik at all",
			notWant: []string{"Crypto.TraefikDefaultTLS12", "Crypto.TraefikKeyExchangeUnknown"},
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
				if strings.HasPrefix(f.Code, "Crypto.Traefik") {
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

func TestTraefikNamespaceScanSkipsImplicitDefault(t *testing.T) {
	client := fake.NewSimpleClientset()
	pods := traefikPods("traefik:v3.3.6")
	if err := client.Tracker().Add(&pods[0]); err != nil {
		t.Fatal(err)
	}
	inv := runPlus(t, Request{Namespace: "payments"}, client)
	if _, ok := codes(inv)["Crypto.TraefikDefaultTLS12"]; ok {
		t.Fatal("a namespace scan cannot tell whether a default TLSOption exists elsewhere")
	}
}

func TestParseTraefikImage(t *testing.T) {
	for image, want := range map[string]string{
		"traefik:v3.5.2": "v3.5.2", "docker.io/traefik:3.4": "v3.4", "rancher/mirrored-library-traefik:3.3.6": "v3.3.6",
		"localhost:5000/traefik:v3.6.1-alpine": "v3.6.1", "traefik:v2.11.30": "v2.11.30",
	} {
		v, ok := ParseTraefikImage(image)
		if !ok || v.String() != want {
			t.Errorf("ParseTraefikImage(%q) = %v %v, want %s", image, v, ok, want)
		}
	}
	for _, image := range []string{"traefik", "traefik:latest", "localhost:5000/traefik"} {
		if _, ok := ParseTraefikImage(image); ok {
			t.Errorf("ParseTraefikImage(%q) should be unknown", image)
		}
	}
	v2, _ := ParseTraefikImage("traefik:v2.11.30")
	v4, _ := ParseTraefikImage("traefik:v4.0.0")
	if v2.DefaultHybrid() != SupportUnknown || v2.HybridCurveName() != SupportUnknown {
		t.Error("Traefik v2 is unknown")
	}
	if v4.DefaultHybrid() != SupportYes || v4.HybridCurveName() != SupportYes {
		t.Error("Traefik v4 supports both")
	}
	if !HasPostQuantumCurve([]string{"X25519", "mlkem1024"}) || HasPostQuantumCurve([]string{"X25519", "CurveP256"}) {
		t.Error("HasPostQuantumCurve")
	}
}
