package planner

import (
	"slices"
	"testing"
)

func TestMergePatchTraefikTLSOption(t *testing.T) {
	obj := ObjectRef{APIVersion: "traefik.io/v1alpha1", Kind: "TLSOption", Name: "default", Namespace: "traefik"}
	gvr, ok := MergePatchGVR(obj)
	if !ok || gvr.Resource != "tlsoptions" || gvr.Group != "traefik.io" {
		t.Fatalf("gvr: %v %v", gvr, ok)
	}
	if f := MergePatchFields(obj); !slices.Equal(f, []string{"spec.minVersion", "spec.curvePreferences"}) {
		t.Fatalf("fields: %v", f)
	}
	if MergePatchCreatable(obj) {
		t.Fatal("a TLSOption is never created")
	}
	if _, ok := MergePatchGVR(ObjectRef{APIVersion: "traefik.containo.us/v1alpha1", Kind: "TLSOption"}); ok {
		t.Fatal("legacy traefik.containo.us group is not allowlisted")
	}
}

func TestMergePatchContourHTTPProxy(t *testing.T) {
	obj := ObjectRef{APIVersion: "projectcontour.io/v1", Kind: "HTTPProxy", Name: "shop", Namespace: "web"}
	gvr, ok := MergePatchGVR(obj)
	if !ok || gvr.Resource != "httpproxies" || gvr.Group != "projectcontour.io" {
		t.Fatalf("gvr: %v %v", gvr, ok)
	}
	if f := MergePatchFields(obj); !slices.Equal(f, []string{"spec.virtualhost.tls.minimumProtocolVersion"}) {
		t.Fatalf("fields: %v", f)
	}
	if MergePatchCreatable(obj) {
		t.Fatal("an HTTPProxy is never created")
	}
}
