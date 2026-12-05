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
