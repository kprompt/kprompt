package planner

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// jsonPatchTarget is a custom resource kind whose list items OpJSONPatch may
// change: fields are relative to one item of the list at listPath.
type jsonPatchTarget struct {
	resource string
	listPath string
	fields   []string
}

var jsonPatchTargets = map[schema.GroupKind]jsonPatchTarget{
	{Group: "networking.istio.io", Kind: "Gateway"}: {
		resource: "gateways",
		listPath: "/spec/servers",
		fields:   []string{"tls/minProtocolVersion", "tls/ecdhCurves"},
	},
}

func jsonPatchTargetFor(obj ObjectRef) (schema.GroupVersion, jsonPatchTarget, bool) {
	gv, err := schema.ParseGroupVersion(obj.APIVersion)
	if err != nil || gv.Version == "" {
		return schema.GroupVersion{}, jsonPatchTarget{}, false
	}
	t, ok := jsonPatchTargets[schema.GroupKind{Group: gv.Group, Kind: obj.Kind}]
	return gv, t, ok
}

// JSONPatchGVR resolves the resource for an OpJSONPatch object. ok is false for
// any kind outside the allowlist.
func JSONPatchGVR(obj ObjectRef) (schema.GroupVersionResource, bool) {
	gv, t, ok := jsonPatchTargetFor(obj)
	if !ok {
		return schema.GroupVersionResource{}, false
	}
	return gv.WithResource(t.resource), true
}

// JSONPatchServerFields returns the list an OpJSONPatch on obj may address
// (for example /spec/servers) and the item-relative fields it may set.
func JSONPatchServerFields(obj ObjectRef) (listPath string, fields []string) {
	_, t, ok := jsonPatchTargetFor(obj)
	if !ok {
		return "", nil
	}
	return t.listPath, t.fields
}
