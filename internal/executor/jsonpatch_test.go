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

var istioGatewayGVR = schema.GroupVersionResource{Group: "networking.istio.io", Version: "v1", Resource: "gateways"}

func istioGatewayDynamic(t *testing.T) *dynamicfake.FakeDynamicClient {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	gw := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "networking.istio.io/v1", "kind": "Gateway",
		"metadata": map[string]any{"name": "edge", "namespace": "istio-ingress"},
		"spec": map[string]any{"servers": []any{
			map[string]any{"port": map[string]any{"number": int64(80), "name": "http"}, "hosts": []any{"*"}},
			map[string]any{"port": map[string]any{"number": int64(443), "name": "https"}, "hosts": []any{"*"},
				"tls": map[string]any{"mode": "SIMPLE", "credentialName": "edge-tls"}},
		}},
	}}
	if err := dyn.Tracker().Create(istioGatewayGVR, gw, "istio-ingress"); err != nil {
		t.Fatal(err)
	}
	return dyn
}

func istioJSONPatch(patch string) planner.ExecutionPlan {
	return planner.ExecutionPlan{Actions: []planner.Action{{
		Op:       planner.OpJSONPatch,
		Object:   planner.ObjectRef{APIVersion: "networking.istio.io/v1", Kind: "Gateway", Name: "edge", Namespace: "istio-ingress"},
		Manifest: patch,
	}}}
}

const pinHTTPS = `{"op":"test","path":"/spec/servers/1/port/number","value":443},{"op":"test","path":"/spec/servers/1/tls/mode","value":"SIMPLE"}`

func TestApplyJSONPatch(t *testing.T) {
	dyn := istioGatewayDynamic(t)
	verified, err := ApplyMergePatch(context.Background(), dyn, istioJSONPatch(`[`+pinHTTPS+`,
		{"op":"add","path":"/spec/servers/1/tls/minProtocolVersion","value":"TLSV1_3"},
		{"op":"add","path":"/spec/servers/1/tls/ecdhCurves","value":["X25519MLKEM768","X25519","P-256"]}]`))
	if err != nil {
		t.Fatal(err)
	}
	if len(verified) != 1 || !strings.Contains(verified[0], "minProtocolVersion=TLSV1_3") || !strings.Contains(verified[0], "ecdhCurves=X25519MLKEM768,X25519,P-256") {
		t.Fatalf("verify lines: %v", verified)
	}
	got, err := dyn.Resource(istioGatewayGVR).Namespace("istio-ingress").Get(context.Background(), "edge", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	servers, _, _ := unstructured.NestedSlice(got.Object, "spec", "servers")
	tls := servers[1].(map[string]any)["tls"].(map[string]any)
	if tls["credentialName"] != "edge-tls" || len(servers) != 2 {
		t.Fatalf("json patch must keep the rest of the Gateway: %v", servers)
	}
}

func TestApplyJSONPatchFailsWhenServersMoved(t *testing.T) {
	dyn := istioGatewayDynamic(t)
	// The plan pinned the HTTPS server at index 0, but it is at index 1 now.
	_, err := ApplyMergePatch(context.Background(), dyn, istioJSONPatch(`[
		{"op":"test","path":"/spec/servers/0/port/number","value":443},
		{"op":"test","path":"/spec/servers/0/tls/mode","value":"SIMPLE"},
		{"op":"add","path":"/spec/servers/0/tls/minProtocolVersion","value":"TLSV1_3"}]`))
	if err == nil || !strings.Contains(err.Error(), "re-run the audit") {
		t.Fatalf("want test-op failure, got %v", err)
	}
	got, _ := dyn.Resource(istioGatewayGVR).Namespace("istio-ingress").Get(context.Background(), "edge", metav1.GetOptions{})
	servers, _, _ := unstructured.NestedSlice(got.Object, "spec", "servers")
	if _, ok := servers[0].(map[string]any)["tls"]; ok {
		t.Fatal("a failed test must leave the Gateway unchanged")
	}
}

func TestApplyJSONPatchRefusesOtherKinds(t *testing.T) {
	plan := istioJSONPatch(`[` + pinHTTPS + `]`)
	plan.Actions[0].Object.APIVersion = "gateway.networking.k8s.io/v1"
	if _, err := ApplyMergePatch(context.Background(), istioGatewayDynamic(t), plan); err == nil || !strings.Contains(err.Error(), "not an allowed target") {
		t.Fatalf("want refusal, got %v", err)
	}
}

func TestPointerValue(t *testing.T) {
	obj := map[string]any{"a": []any{map[string]any{"b": "x"}}}
	if pointerValue(obj, "/a/0/b") != "x" || pointerValue(obj, "/a/5/b") != nil || pointerValue(obj, "/a/z") != nil || pointerValue(obj, "/a/0/b/c") != nil {
		t.Fatal("pointerValue")
	}
	if valueString(nil) != "" || valueString(int64(3)) != "3" {
		t.Fatal("valueString")
	}
}
