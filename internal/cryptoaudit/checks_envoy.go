package cryptoaudit

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kprompt/kprompt/internal/incident"
)

// Envoy Gateway edge TLS policy (CR-006). For Gateways run by Envoy Gateway,
// the effective TLS minimum and key-exchange groups come from a ClientTrafficPolicy.
// Whether hybrid ML-KEM is offered depends on the Envoy version the proxy pods
// actually run, which kprompt reads from their image:
//   - Envoy 1.40+ offers X25519MLKEM768 by default (Envoy 1.40.0 changelog);
//   - Envoy 1.39 can negotiate it but does not offer it by default;
//   - older or unreadable versions are not assumed to support it.

var (
	gatewayClassGVR  = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gatewayclasses"}
	ClientTrafficGVR = schema.GroupVersionResource{Group: "gateway.envoyproxy.io", Version: "v1alpha1", Resource: "clienttrafficpolicies"}

	envoyImageVersion = regexp.MustCompile(`v1\.(\d+)(?:\.(\d+))?`)
)

const (
	envoyGatewayController = "gateway.envoyproxy.io/gatewayclass-controller"
	envoyOwnerName         = "gateway.envoyproxy.io/owning-gateway-name"
	envoyOwnerNamespace    = "gateway.envoyproxy.io/owning-gateway-namespace"
	// HybridGroup is the hybrid post-quantum TLS 1.3 key-exchange group.
	HybridGroup = "X25519MLKEM768"
	// Envoy minor versions: first that can negotiate HybridGroup, first that offers it by default.
	envoyHybridSupported = 39
	envoyHybridDefault   = 40
)

// GatewayPolicies sorts the ClientTrafficPolicies of one namespace for a Gateway:
// the single Gateway-wide policy (targetRefs / targetRef without sectionName),
// and the names of policies kprompt cannot reason about safely (listener-level
// sectionName, label targetSelectors, or a second Gateway-wide policy).
func GatewayPolicies(policies []unstructured.Unstructured, gateway string) (gatewayWide *unstructured.Unstructured, unclear []string) {
	for i := range policies {
		p := &policies[i]
		if sel, _, _ := unstructured.NestedSlice(p.Object, "spec", "targetSelectors"); len(sel) > 0 {
			unclear = append(unclear, p.GetName()+" (targetSelectors)")
			continue
		}
		for _, ref := range policyTargets(p) {
			if ref["kind"] != "Gateway" || ref["name"] != gateway {
				continue
			}
			if s, _ := ref["sectionName"].(string); s != "" {
				unclear = append(unclear, p.GetName()+" (listener "+s+")")
				continue
			}
			if gatewayWide != nil {
				unclear = append(unclear, p.GetName()+" (second Gateway-wide policy)")
				continue
			}
			gatewayWide = p
		}
	}
	return gatewayWide, unclear
}

func policyTargets(p *unstructured.Unstructured) []map[string]any {
	var out []map[string]any
	refs, _, _ := unstructured.NestedSlice(p.Object, "spec", "targetRefs")
	for _, r := range refs {
		if m, ok := r.(map[string]any); ok {
			out = append(out, m)
		}
	}
	if ref, ok, _ := unstructured.NestedMap(p.Object, "spec", "targetRef"); ok {
		out = append(out, ref)
	}
	return out
}

// EnvoyMinor returns the Envoy minor version (40 for v1.40.x) of a proxy image,
// or 0 when the tag does not say.
func EnvoyMinor(image string) int {
	tag := image
	if i := strings.LastIndex(image, ":"); i >= 0 {
		tag = image[i+1:]
	}
	m := envoyImageVersion.FindStringSubmatch(tag)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// envoyGatewayTLS adds TLS-minimum and key-exchange findings for one Gateway
// that Envoy Gateway runs and that terminates TLS.
func (s *scan) envoyGatewayTLS(ctx context.Context, g *unstructured.Unstructured, classes map[string]string) {
	if !s.isEnvoyGateway(ctx, g, classes) || !terminatesTLS(g) {
		return
	}
	list, err := s.a.Dynamic.Resource(ClientTrafficGVR).Namespace(g.GetNamespace()).List(ctx, metav1.ListOptions{})
	if s.optionalListErr(err, "envoy-gateway-tls") {
		return
	}
	policy, unclear := GatewayPolicies(list.Items, g.GetName())
	r := &incident.ResourceRef{APIVersion: "gateway.networking.k8s.io/v1", Kind: "Gateway", Name: g.GetName(), Namespace: g.GetNamespace()}
	note := ""
	if len(unclear) > 0 {
		note = "; other ClientTrafficPolicies may override this for some listeners: " + strings.Join(unclear, ", ")
	}
	var minVersion string
	var curves []string
	if policy != nil {
		minVersion, _, _ = unstructured.NestedString(policy.Object, "spec", "tls", "minVersion")
		curves, _, _ = unstructured.NestedStringSlice(policy.Object, "spec", "tls", "ecdhCurves")
	}
	switch minVersion {
	case "1.0", "1.1":
		s.add("Crypto.GatewayLegacyTLS", incident.SeverityHigh,
			fmt.Sprintf("Gateway %s/%s allows TLS %s", g.GetNamespace(), g.GetName(), minVersion),
			fmt.Sprintf("ClientTrafficPolicy %s sets tls.minVersion %s%s", policy.GetName(), minVersion, note), r, "LegacyTLS")
	case "1.3":
	default:
		s.add("Crypto.GatewayTLS12", incident.SeverityLow,
			fmt.Sprintf("Gateway %s/%s accepts TLS 1.2", g.GetNamespace(), g.GetName()),
			"Envoy Gateway's default minimum is TLS 1.2; hybrid key exchange needs TLS 1.3"+note, r, "TLS12")
	}
	s.gatewayKeyExchange(ctx, g, r, curves, note)
}

func (s *scan) gatewayKeyExchange(ctx context.Context, g *unstructured.Unstructured, r *incident.ResourceRef, curves []string, note string) {
	if len(curves) > 0 && containsString(curves, HybridGroup) {
		return
	}
	minor, image := s.envoyProxyMinor(ctx, g)
	title := fmt.Sprintf("Gateway %s/%s uses classical key exchange", g.GetNamespace(), g.GetName())
	switch {
	case len(curves) > 0 && minor >= envoyHybridSupported:
		s.add("Crypto.GatewayClassicalKeyExchange", incident.SeverityLow, title,
			fmt.Sprintf("tls.ecdhCurves is %s, without %s; Envoy %s supports it%s", strings.Join(curves, ","), HybridGroup, image, note), r, "Override")
	case len(curves) == 0 && minor >= envoyHybridDefault:
		// Envoy 1.40+ offers the hybrid group by default.
	case len(curves) == 0 && minor == envoyHybridSupported:
		s.add("Crypto.GatewayClassicalKeyExchange", incident.SeverityLow, title,
			fmt.Sprintf("Envoy %s can negotiate %s but does not offer it by default (Envoy 1.40+ does)%s", image, HybridGroup, note), r, "NotDefault")
	case minor > 0:
		s.add("Crypto.GatewayKeyExchangeUnsupported", incident.SeverityLow, title,
			fmt.Sprintf("Envoy %s predates %s support; upgrade Envoy Gateway to v1.9 or later (Envoy 1.39+, default from 1.40)", image, HybridGroup), r, "Unsupported")
	default:
		s.add("Crypto.GatewayKeyExchangeUnknown", incident.SeverityInfo,
			fmt.Sprintf("Gateway %s/%s: Envoy version not visible", g.GetNamespace(), g.GetName()),
			fmt.Sprintf("kprompt could not read the proxy pods (labels %s / %s) to tell whether %s is offered; check the envoy image tag (1.40+ offers it by default)", envoyOwnerName, envoyOwnerNamespace, HybridGroup), r, "Unknown")
	}
}

// envoyProxyMinor reads the Envoy image of the Gateway's proxy pods. Pods usually
// live in the Envoy Gateway namespace, so a namespace-scoped scan may not see them.
func (s *scan) envoyProxyMinor(ctx context.Context, g *unstructured.Unstructured) (int, string) {
	sel := fmt.Sprintf("%s=%s,%s=%s", envoyOwnerName, g.GetName(), envoyOwnerNamespace, g.GetNamespace())
	pods, err := s.a.Client.CoreV1().Pods("").List(ctx, metav1.ListOptions{LabelSelector: sel, Limit: 20})
	if err != nil {
		return 0, ""
	}
	lowest, image := 0, ""
	for _, p := range pods.Items {
		for _, c := range p.Spec.Containers {
			if c.Name != "envoy" {
				continue
			}
			m := EnvoyMinor(c.Image)
			if m == 0 {
				return 0, "" // one unreadable image makes the answer unknown
			}
			if lowest == 0 || m < lowest {
				lowest, image = m, c.Image
			}
		}
	}
	return lowest, image
}

func (s *scan) isEnvoyGateway(ctx context.Context, g *unstructured.Unstructured, classes map[string]string) bool {
	class, _, _ := unstructured.NestedString(g.Object, "spec", "gatewayClassName")
	if class == "" {
		return false
	}
	ctrl, seen := classes[class]
	if !seen {
		gc, err := s.a.Dynamic.Resource(gatewayClassGVR).Get(ctx, class, metav1.GetOptions{})
		switch {
		case err == nil:
			ctrl, _, _ = unstructured.NestedString(gc.Object, "spec", "controllerName")
		case !apierrors.IsNotFound(err):
			s.degrade("envoy-gateway-tls")
		}
		classes[class] = ctrl
	}
	return ctrl == envoyGatewayController
}

// terminatesTLS reports an HTTPS listener or a TLS listener that is not passthrough.
func terminatesTLS(g *unstructured.Unstructured) bool {
	listeners, _, _ := unstructured.NestedSlice(g.Object, "spec", "listeners")
	for _, l := range listeners {
		lm, ok := l.(map[string]any)
		if !ok {
			continue
		}
		switch strings.ToUpper(fmt.Sprint(lm["protocol"])) {
		case "HTTPS":
			return true
		case "TLS":
			if mode, _, _ := unstructured.NestedString(lm, "tls", "mode"); !strings.EqualFold(mode, "Passthrough") {
				return true
			}
		}
	}
	return false
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}
