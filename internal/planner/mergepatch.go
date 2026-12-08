package planner

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// mergePatchTarget is a custom resource kind that OpMergePatch may change, with
// the only field paths a patch may set (CR-006, Traefik TLSOption CR-010,
// Contour HTTPProxy CR-011).
type mergePatchTarget struct {
	resource  string
	fields    []string
	creatable bool
}

var mergePatchTargets = map[schema.GroupKind]mergePatchTarget{
	{Group: "cert-manager.io", Kind: "Certificate"}: {
		resource: "certificates",
		fields:   []string{"spec.duration", "spec.renewBefore", "spec.privateKey.rotationPolicy"},
	},
	{Group: "security.istio.io", Kind: "PeerAuthentication"}: {
		resource: "peerauthentications",
		fields:   []string{"spec.mtls.mode"},
	},
	{Group: "gateway.envoyproxy.io", Kind: "ClientTrafficPolicy"}: {
		resource:  "clienttrafficpolicies",
		fields:    []string{"spec.tls.minVersion", "spec.tls.ecdhCurves"},
		creatable: true,
	},
	{Group: "traefik.io", Kind: "TLSOption"}: {
		resource: "tlsoptions",
		fields:   []string{"spec.minVersion", "spec.curvePreferences"},
	},
	{Group: "projectcontour.io", Kind: "HTTPProxy"}: {
		resource: "httpproxies",
		fields:   []string{"spec.virtualhost.tls.minimumProtocolVersion"},
	},
}

// MergePatchCreatable reports whether an OpMergePatch on obj may carry a
// Create manifest (the object is created when it does not exist yet).
func MergePatchCreatable(obj ObjectRef) bool {
	gv, err := schema.ParseGroupVersion(obj.APIVersion)
	if err != nil {
		return false
	}
	return mergePatchTargets[schema.GroupKind{Group: gv.Group, Kind: obj.Kind}].creatable
}

// MergePatchGVR resolves the resource for an OpMergePatch object. ok is false
// for any kind outside the CR-006 allowlist.
func MergePatchGVR(obj ObjectRef) (schema.GroupVersionResource, bool) {
	gv, err := schema.ParseGroupVersion(obj.APIVersion)
	if err != nil || gv.Version == "" {
		return schema.GroupVersionResource{}, false
	}
	t, ok := mergePatchTargets[schema.GroupKind{Group: gv.Group, Kind: obj.Kind}]
	if !ok {
		return schema.GroupVersionResource{}, false
	}
	return gv.WithResource(t.resource), true
}

// MergePatchFields lists the dotted field paths an OpMergePatch may set on obj.
func MergePatchFields(obj ObjectRef) []string {
	gv, err := schema.ParseGroupVersion(obj.APIVersion)
	if err != nil {
		return nil
	}
	return mergePatchTargets[schema.GroupKind{Group: gv.Group, Kind: obj.Kind}].fields
}
