package suggest

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/kprompt/kprompt/internal/cryptoaudit"
	"github.com/kprompt/kprompt/internal/incident"
	"github.com/kprompt/kprompt/internal/planner"
)

const (
	clientTrafficAPIVersion = "gateway.envoyproxy.io/v1alpha1"
	clientTrafficKind       = "ClientTrafficPolicy"
)

// Envoy's default groups in non-FIPS builds before 1.40; kept as fallbacks.
var classicalFallback = []string{"X25519", "P-256"}

// gatewayTLSPlan builds one Envoy Gateway TLS plan (CR-006) for a Gateway finding:
// a TLS 1.3 minimum (TLS12 / LegacyTLS) or hybrid key exchange first
// (ClassicalKeyExchange, only emitted when the proxy's Envoy supports it).
// It patches the Gateway-wide ClientTrafficPolicy, or creates kprompt-tls-<gateway>
// when there is none. Listener-level or label-selected policies make it guidance only.
func gatewayTLSPlan(ctx context.Context, dyn dynamic.Interface, gw *incident.ResourceRef, code string) (*Suggestion, *Suggestion) {
	if dyn == nil {
		return nil, &Suggestion{Code: "Crypto.GatewayTLSPolicy", Title: "Gateway TLS changes need a fresh read", Summary: "no dynamic client"}
	}
	list, err := dyn.Resource(cryptoaudit.ClientTrafficGVR).Namespace(gw.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, &Suggestion{Code: "Crypto.GatewayTLSPolicy", Title: "Gateway TLS changes need a fresh read",
			Summary: fmt.Sprintf("Could not list ClientTrafficPolicies in %s: %v", gw.Namespace, err)}
	}
	policy, unclear := cryptoaudit.GatewayPolicies(list.Items, gw.Name)
	if len(unclear) > 0 {
		return nil, &Suggestion{Code: "Crypto.GatewayTLSPolicy", Title: "Change Gateway TLS by hand",
			Summary: fmt.Sprintf("Gateway %s/%s has listener-level or label-selected ClientTrafficPolicies (%s); kprompt cannot tell which one applies, so it does not patch", gw.Namespace, gw.Name, strings.Join(unclear, ", "))}
	}
	name := "kprompt-tls-" + gw.Name
	if policy != nil {
		name = policy.GetName()
	} else if taken(list.Items, name) {
		return nil, &Suggestion{Code: "Crypto.GatewayTLSPolicy", Title: "Change Gateway TLS by hand",
			Summary: fmt.Sprintf("ClientTrafficPolicy %s/%s exists but does not target Gateway %s; kprompt will not reuse the name", gw.Namespace, name, gw.Name)}
	}

	obj := planner.ObjectRef{APIVersion: clientTrafficAPIVersion, Kind: clientTrafficKind, Name: name, Namespace: gw.Namespace}
	tls, diff, title, summary := minVersionChange(policy, gw)
	if code == "Crypto.GatewayClassicalKeyExchange" {
		tls, diff, title, summary = curvesChange(policy, gw)
	}
	if others := otherGateways(policy, gw.Name); len(others) > 0 {
		diff = append(diff, "! the policy also applies to Gateway(s) "+strings.Join(others, ", "))
	}
	diff = append(diff, `  verify the handshake afterwards: kprompt "crypto audit" --probe`)

	act := mergePatchAction(obj, map[string]any{"spec": map[string]any{"tls": tls}}, diff)
	if policy == nil {
		create, _ := json.Marshal(map[string]any{
			"apiVersion": clientTrafficAPIVersion,
			"kind":       clientTrafficKind,
			"metadata":   map[string]any{"name": name, "namespace": gw.Namespace},
			"spec": map[string]any{
				"targetRefs": []any{map[string]any{"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": gw.Name}},
				"tls":        tls,
			},
		})
		act.Create = string(create)
		act.Diff = strings.Replace(act.Diff, "(merge patch)", "(created if missing, targets Gateway "+gw.Name+")", 1)
	}
	plan := cryptoPlan([]planner.Action{*act}, summary)
	return &Suggestion{Code: "Crypto.GatewayTLSPolicy", Title: title, Plan: &plan, Summary: plan.Summary}, nil
}

func policyCurves(p *unstructured.Unstructured) []string {
	if p == nil {
		return nil
	}
	c, _, _ := unstructured.NestedStringSlice(p.Object, "spec", "tls", "ecdhCurves")
	return c
}

func otherGateways(p *unstructured.Unstructured, gateway string) []string {
	if p == nil {
		return nil
	}
	var out []string
	refs, _, _ := unstructured.NestedSlice(p.Object, "spec", "targetRefs")
	for _, r := range refs {
		if m, ok := r.(map[string]any); ok && m["kind"] == "Gateway" && m["name"] != gateway {
			out = append(out, fmt.Sprint(m["name"]))
		}
	}
	return out
}

func taken(items []unstructured.Unstructured, name string) bool {
	for i := range items {
		if items[i].GetName() == name {
			return true
		}
	}
	return false
}

// minVersionChange raises the Gateway's TLS minimum to 1.3.
func minVersionChange(policy *unstructured.Unstructured, gw *incident.ResourceRef) (map[string]any, []string, string, string) {
	cur := "(default 1.2)"
	if policy != nil {
		if v, _, _ := unstructured.NestedString(policy.Object, "spec", "tls", "minVersion"); v != "" {
			cur = v
		}
	}
	diff := []string{
		fmt.Sprintf("~ spec.tls.minVersion: %s → 1.3", cur),
		"! clients that only speak TLS 1.2 or older are refused; kprompt cannot list them, check client libraries first",
	}
	return map[string]any{"minVersion": "1.3"}, diff,
		"TLS 1.3 minimum on Gateway " + gw.Name,
		fmt.Sprintf("Require TLS 1.3 on Gateway %s/%s", gw.Namespace, gw.Name)
}

// curvesChange puts the hybrid group first and keeps the current groups (or
// Envoy's classical defaults) as fallbacks.
func curvesChange(policy *unstructured.Unstructured, gw *incident.ResourceRef) (map[string]any, []string, string, string) {
	cur := policyCurves(policy)
	from := strings.Join(cur, ",")
	if len(cur) == 0 {
		cur, from = classicalFallback, "(Envoy default X25519,P-256)"
	}
	next := append([]string{cryptoaudit.HybridGroup}, cur...)
	diff := []string{
		fmt.Sprintf("~ spec.tls.ecdhCurves: %s → %s", from, strings.Join(next, ",")),
		"  clients without ML-KEM keep using the classical groups; TLS 1.2 clients are unaffected",
	}
	return map[string]any{"ecdhCurves": next}, diff,
		"Prefer hybrid key exchange on Gateway " + gw.Name,
		fmt.Sprintf("Offer %s first on Gateway %s/%s", cryptoaudit.HybridGroup, gw.Namespace, gw.Name)
}
