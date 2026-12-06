package planner

import "testing"

func TestJSONPatchTargets(t *testing.T) {
	gw := ObjectRef{APIVersion: "networking.istio.io/v1", Kind: "Gateway", Name: "edge", Namespace: "istio-ingress"}
	gvr, ok := JSONPatchGVR(gw)
	if !ok || gvr.Resource != "gateways" || gvr.Version != "v1" {
		t.Fatalf("Istio Gateway: %v %v", gvr, ok)
	}
	list, fields := JSONPatchServerFields(gw)
	if list != "/spec/servers" || len(fields) != 2 {
		t.Fatalf("fields: %s %v", list, fields)
	}
	for _, ref := range []ObjectRef{
		{APIVersion: "gateway.networking.k8s.io/v1", Kind: "Gateway"},
		{APIVersion: "networking.istio.io", Kind: "Gateway"},
		{APIVersion: "a/b/c", Kind: "Gateway"},
	} {
		if _, ok := JSONPatchGVR(ref); ok {
			t.Errorf("%v must not be a json-patch target", ref)
		}
		if l, f := JSONPatchServerFields(ref); l != "" || f != nil {
			t.Errorf("%v: unexpected fields", ref)
		}
	}
}
