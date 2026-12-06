package suggest

import (
	"context"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/kprompt/kprompt/internal/cryptoaudit"
	"github.com/kprompt/kprompt/internal/incident"
	"github.com/kprompt/kprompt/internal/planner"
)

// traefikTLSPlan builds one Traefik TLSOption plan (CR-010) for a finding: a TLS 1.3
// minimum (TraefikTLS12 / TraefikLegacyTLS) or X25519MLKEM768 added to an explicit
// classical curvePreferences list (TraefikClassicalKeyExchange, only emitted on
// Traefik v3.5.0+, which accepts the name). The live object is read first, so a
// change already made since the scan yields no plan.
func traefikTLSPlan(ctx context.Context, dyn dynamic.Interface, ref *incident.ResourceRef, code string) (*Suggestion, *Suggestion) {
	obj := planner.ObjectRef{APIVersion: "traefik.io/v1alpha1", Kind: "TLSOption", Name: ref.Name, Namespace: ref.Namespace}
	live, err := readLive(ctx, dyn, obj)
	if err != nil {
		return nil, &Suggestion{Code: "Crypto.TraefikTLSOption", Title: "Traefik TLS changes need a fresh read",
			Summary: fmt.Sprintf("Could not read TLSOption %s/%s: %v", ref.Namespace, ref.Name, err)}
	}
	change := traefikMinVersionChange
	if code == "Crypto.TraefikClassicalKeyExchange" {
		change = traefikCurvesChange
	}
	spec, diff, title, summary := change(live)
	if spec == nil {
		return nil, nil // already changed since the scan
	}
	if ref.Name == "default" {
		diff = append(diff, "! TLSOption default applies to every router that names no other TLS option")
	}
	diff = append(diff,
		"  routers that reference this option pick up the change on Traefik's next configuration reload",
		"  verify afterwards: openssl s_client -connect <host>:443 -servername <host> -groups X25519MLKEM768 (OpenSSL 3.5+)")
	act := mergePatchAction(obj, map[string]any{"spec": spec}, diff)
	plan := cryptoPlan([]planner.Action{*act}, summary)
	return &Suggestion{Code: "Crypto.TraefikTLSOption", Title: title, Plan: &plan,
		Summary: plan.Summary + ". If the TLSOption comes from Helm values or Git, change it there too or it will be reverted"}, nil
}

// traefikMinVersionChange raises the option's TLS minimum to VersionTLS13.
func traefikMinVersionChange(live *unstructured.Unstructured) (map[string]any, []string, string, string) {
	cur, _, _ := unstructured.NestedString(live.Object, "spec", "minVersion")
	if cur == "VersionTLS13" {
		return nil, nil, "", ""
	}
	if cur == "" {
		cur = "(default VersionTLS12)"
	}
	id := live.GetNamespace() + "/" + live.GetName()
	diff := []string{
		fmt.Sprintf("~ spec.minVersion: %s → VersionTLS13", cur),
		"! clients that only speak TLS 1.2 or older are refused; kprompt cannot list them, check client libraries first",
	}
	return map[string]any{"minVersion": "VersionTLS13"}, diff,
		"TLS 1.3 minimum on Traefik TLSOption " + live.GetName(),
		"Require TLS 1.3 on Traefik TLSOption " + id
}

// traefikCurvesChange adds X25519MLKEM768 to an explicit classical list and keeps
// every current group. Go ignores the order; the name is listed first for readers.
func traefikCurvesChange(live *unstructured.Unstructured) (map[string]any, []string, string, string) {
	cur, _, _ := unstructured.NestedStringSlice(live.Object, "spec", "curvePreferences")
	if len(cur) == 0 || cryptoaudit.HasPostQuantumCurve(cur) {
		return nil, nil, "", "" // no explicit list (defaults apply) or already hybrid
	}
	next := append([]string{cryptoaudit.HybridGroup}, cur...)
	id := live.GetNamespace() + "/" + live.GetName()
	diff := []string{
		fmt.Sprintf("~ spec.curvePreferences: %s → %s", strings.Join(cur, ","), strings.Join(next, ",")),
		"  clients without ML-KEM keep using the classical groups; TLS 1.2 clients are unaffected",
	}
	return map[string]any{"curvePreferences": next}, diff,
		"Add hybrid key exchange to Traefik TLSOption " + live.GetName(),
		fmt.Sprintf("Offer %s on Traefik TLSOption %s", cryptoaudit.HybridGroup, id)
}
