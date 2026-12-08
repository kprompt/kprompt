package executor

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/kprompt/kprompt/internal/planner"
)

func TestApplyMergePatch(t *testing.T) {
	cert := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
		"metadata": map[string]any{"name": "api", "namespace": "prod"},
		"spec":     map[string]any{"duration": "8760h", "secretName": "api-tls", "privateKey": map[string]any{"rotationPolicy": "Never", "algorithm": "ECDSA"}},
	}}
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), cert)
	plan := planner.ExecutionPlan{Actions: []planner.Action{{
		Op:       planner.OpMergePatch,
		Object:   planner.ObjectRef{APIVersion: "cert-manager.io/v1", Kind: "Certificate", Name: "api", Namespace: "prod"},
		Manifest: `{"spec":{"duration":"2160h0m0s","privateKey":{"rotationPolicy":"Always"}}}`,
	}}}
	verified, err := ApplyMergePatch(context.Background(), dyn, plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(verified) != 1 || !strings.Contains(verified[0], "spec.duration=2160h0m0s") || !strings.Contains(verified[0], "rotationPolicy=Always") {
		t.Fatalf("verify lines: %v", verified)
	}
	got, err := dyn.Resource(schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}).Namespace("prod").Get(context.Background(), "api", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if s, _, _ := unstructured.NestedString(got.Object, "spec", "secretName"); s != "api-tls" {
		t.Fatal("merge patch must keep fields it does not name")
	}
	if a, _, _ := unstructured.NestedString(got.Object, "spec", "privateKey", "algorithm"); a != "ECDSA" {
		t.Fatal("merge patch must keep sibling fields")
	}
}

func TestApplyMergePatchRefusesOtherKinds(t *testing.T) {
	plan := planner.ExecutionPlan{Actions: []planner.Action{{
		Op:       planner.OpMergePatch,
		Object:   planner.ObjectRef{APIVersion: "v1", Kind: "Secret", Name: "tls", Namespace: "prod"},
		Manifest: `{"data":{}}`,
	}}}
	if _, err := ApplyMergePatch(context.Background(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), plan); err == nil {
		t.Fatal("Secret is not a merge patch target")
	}
	if _, err := ApplyMergePatch(context.Background(), nil, plan); err == nil {
		t.Fatal("nil dynamic client must fail")
	}
}

func TestApplyMergePatchCreatesMissingPolicy(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "gateway.envoyproxy.io", Version: "v1alpha1", Resource: "clienttrafficpolicies"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{gvr: "ClientTrafficPolicyList"})
	obj := planner.ObjectRef{APIVersion: "gateway.envoyproxy.io/v1alpha1", Kind: "ClientTrafficPolicy", Name: "kprompt-tls-web", Namespace: "prod"}
	create := `{"apiVersion":"gateway.envoyproxy.io/v1alpha1","kind":"ClientTrafficPolicy","metadata":{"name":"kprompt-tls-web","namespace":"prod"},"spec":{"targetRefs":[{"group":"gateway.networking.k8s.io","kind":"Gateway","name":"web"}],"tls":{"minVersion":"1.3"}}}`
	plans := []planner.ExecutionPlan{
		{Actions: []planner.Action{{Op: planner.OpMergePatch, Object: obj, Manifest: `{"spec":{"tls":{"minVersion":"1.3"}}}`, Create: create}}},
		{Actions: []planner.Action{{Op: planner.OpMergePatch, Object: obj, Manifest: `{"spec":{"tls":{"ecdhCurves":["X25519MLKEM768","X25519","P-256"]}}}`, Create: create}}},
	}
	for _, p := range plans {
		if _, err := ApplyMergePatch(context.Background(), dyn, p); err != nil {
			t.Fatal(err)
		}
	}
	got, err := dyn.Resource(gvr).Namespace("prod").Get(context.Background(), "kprompt-tls-web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if v, _, _ := unstructured.NestedString(got.Object, "spec", "tls", "minVersion"); v != "1.3" {
		t.Fatalf("second plan dropped minVersion: %v", got.Object)
	}
	if c, _, _ := unstructured.NestedStringSlice(got.Object, "spec", "tls", "ecdhCurves"); strings.Join(c, ",") != "X25519MLKEM768,X25519,P-256" {
		t.Fatalf("curves: %v", c)
	}
}

func TestApplyMergePatchNoCreateForOtherKinds(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	plan := planner.ExecutionPlan{Actions: []planner.Action{{
		Op:       planner.OpMergePatch,
		Object:   planner.ObjectRef{APIVersion: "cert-manager.io/v1", Kind: "Certificate", Name: "api", Namespace: "prod"},
		Manifest: `{"spec":{"duration":"2160h0m0s"}}`,
		Create:   `{"apiVersion":"cert-manager.io/v1","kind":"Certificate","metadata":{"name":"api","namespace":"prod"}}`,
	}}}
	if _, err := ApplyMergePatch(context.Background(), dyn, plan); err == nil {
		t.Fatal("a missing Certificate must not be created")
	}
}

func TestApplyMergePatchTraefikTLSOption(t *testing.T) {
	opt := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "traefik.io/v1alpha1", "kind": "TLSOption",
		"metadata": map[string]any{"name": "default", "namespace": "traefik"},
		"spec":     map[string]any{"curvePreferences": []any{"CurveP256", "X25519"}, "sniStrict": true},
	}}
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), opt)
	plan := planner.ExecutionPlan{Actions: []planner.Action{{
		Op:       planner.OpMergePatch,
		Object:   planner.ObjectRef{APIVersion: "traefik.io/v1alpha1", Kind: "TLSOption", Name: "default", Namespace: "traefik"},
		Manifest: `{"spec":{"curvePreferences":["X25519MLKEM768","CurveP256","X25519"]}}`,
	}}}
	verified, err := ApplyMergePatch(context.Background(), dyn, plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(verified) != 1 || !strings.Contains(verified[0], "TLSOption traefik/default: spec.curvePreferences=X25519MLKEM768,CurveP256,X25519") {
		t.Fatalf("verify lines: %v", verified)
	}
	got, _ := dyn.Resource(schema.GroupVersionResource{Group: "traefik.io", Version: "v1alpha1", Resource: "tlsoptions"}).Namespace("traefik").Get(context.Background(), "default", metav1.GetOptions{})
	if s, _, _ := unstructured.NestedBool(got.Object, "spec", "sniStrict"); !s {
		t.Fatal("merge patch must keep sniStrict")
	}
}

func TestApplyMergePatchContourHTTPProxy(t *testing.T) {
	proxy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "projectcontour.io/v1", "kind": "HTTPProxy",
		"metadata": map[string]any{"name": "shop", "namespace": "web"},
		"spec": map[string]any{"virtualhost": map[string]any{"fqdn": "shop.example.com",
			"tls": map[string]any{"secretName": "shop-tls"}}},
	}}
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), proxy)
	plan := planner.ExecutionPlan{Actions: []planner.Action{{
		Op:       planner.OpMergePatch,
		Object:   planner.ObjectRef{APIVersion: "projectcontour.io/v1", Kind: "HTTPProxy", Name: "shop", Namespace: "web"},
		Manifest: `{"spec":{"virtualhost":{"tls":{"minimumProtocolVersion":"1.3"}}}}`,
	}}}
	verified, err := ApplyMergePatch(context.Background(), dyn, plan)
	if err != nil {
		t.Fatal(err)
	}
	if len(verified) != 1 || !strings.Contains(verified[0], "HTTPProxy web/shop: spec.virtualhost.tls.minimumProtocolVersion=1.3") {
		t.Fatalf("verify lines: %v", verified)
	}
	got, _ := dyn.Resource(schema.GroupVersionResource{Group: "projectcontour.io", Version: "v1", Resource: "httpproxies"}).Namespace("web").Get(context.Background(), "shop", metav1.GetOptions{})
	if s, _, _ := unstructured.NestedString(got.Object, "spec", "virtualhost", "tls", "secretName"); s != "shop-tls" {
		t.Fatal("merge patch must keep secretName")
	}
	if f, _, _ := unstructured.NestedString(got.Object, "spec", "virtualhost", "fqdn"); f != "shop.example.com" {
		t.Fatal("merge patch must keep fqdn")
	}
}
