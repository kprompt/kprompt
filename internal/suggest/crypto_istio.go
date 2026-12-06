package suggest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"

	"github.com/kprompt/kprompt/internal/cryptoaudit"
	"github.com/kprompt/kprompt/internal/incident"
	"github.com/kprompt/kprompt/internal/planner"
)

// istioGatewayPlan builds one Istio Gateway TLS plan for a finding: TLS 1.3 minimum
// (IstioGatewayTLS12 / IstioGatewayLegacyTLS) or hybrid key exchange first
// (IstioGatewayClassicalKeyExchange, only emitted on Istio 1.32+). It is a JSON
// patch on the servers that need it; each changed server is pinned by test
// operations on its port and TLS mode, so a reordered list makes the patch fail.
func istioGatewayPlan(ctx context.Context, dyn dynamic.Interface, gw *incident.ResourceRef, code string) (*Suggestion, *Suggestion) {
	fresh := func(err error) *Suggestion {
		return &Suggestion{Code: "Crypto.IstioGatewayTLS", Title: "Istio Gateway TLS changes need a fresh read",
			Summary: fmt.Sprintf("Could not read Istio Gateway %s/%s: %v", gw.Namespace, gw.Name, err)}
	}
	if dyn == nil {
		return nil, fresh(fmt.Errorf("no dynamic client"))
	}
	obj := planner.ObjectRef{APIVersion: gw.APIVersion, Kind: "Gateway", Name: gw.Name, Namespace: gw.Namespace}
	gvr, ok := planner.JSONPatchGVR(obj)
	if !ok {
		return nil, fresh(fmt.Errorf("%s Gateway is not patchable", gw.APIVersion))
	}
	live, err := dyn.Resource(gvr).Namespace(gw.Namespace).Get(ctx, gw.Name, metav1.GetOptions{})
	if err != nil {
		return nil, fresh(err)
	}
	mesh, err := cryptoaudit.ReadIstioMeshTLS(ctx, dyn)
	if err != nil {
		return nil, fresh(err)
	}
	change := istioMinVersionChange
	title, summary := "TLS 1.3 minimum on Istio Gateway "+gw.Name, fmt.Sprintf("Require TLS 1.3 on Istio Gateway %s/%s", gw.Namespace, gw.Name)
	if code == "Crypto.IstioGatewayClassicalKeyExchange" {
		change = istioCurvesChange
		title, summary = "Prefer hybrid key exchange on Istio Gateway "+gw.Name, fmt.Sprintf("Offer %s first on Istio Gateway %s/%s", cryptoaudit.HybridGroup, gw.Namespace, gw.Name)
	}
	var ops []map[string]any
	var diff []string
	for _, srv := range cryptoaudit.TerminatingServers(live) {
		op, line := change(srv, mesh)
		if op == nil {
			continue
		}
		if srv.Port == 0 {
			diff = append(diff, fmt.Sprintf("  server %d has no port number to pin; change it by hand", srv.Index))
			continue
		}
		base := fmt.Sprintf("/spec/servers/%d", srv.Index)
		op["path"] = base + "/" + op["path"].(string)
		ops = append(ops,
			map[string]any{"op": "test", "path": base + "/port/number", "value": srv.Port},
			map[string]any{"op": "test", "path": base + "/tls/mode", "value": srv.Mode},
			op)
		diff = append(diff, fmt.Sprintf("~ spec.servers[%d] %s: %s", srv.Index, srv.Label(), line))
	}
	if len(ops) == 0 {
		return nil, nil // already fixed since the scan
	}
	diff = append(diff, istioNotes(code)...)
	raw, _ := json.Marshal(ops) // strings, ints and string lists always marshal
	act := planner.Action{
		Op:       planner.OpJSONPatch,
		Backend:  "cryptoaudit",
		Object:   obj,
		Manifest: string(raw),
		Diff:     fmt.Sprintf("~ Gateway %s/%s (json patch; each server pinned by port and TLS mode)\n  %s", gw.Namespace, gw.Name, strings.Join(diff, "\n  ")),
	}
	plan := cryptoPlan([]planner.Action{act}, summary)
	return &Suggestion{Code: "Crypto.IstioGatewayTLS", Title: title, Plan: &plan,
		Summary: plan.Summary + ". If the Gateway is managed in Git or Helm, change it there too or it will be reverted"}, nil
}

func istioNotes(code string) []string {
	if code == "Crypto.IstioGatewayClassicalKeyExchange" {
		return []string{
			"  clients without ML-KEM keep using the classical groups; TLS 1.2 clients are unaffected",
			"  verify: openssl s_client -groups X25519MLKEM768 -connect <host>:<port> (OpenSSL 3.5+)",
		}
	}
	return []string{
		"! clients that only speak TLS 1.2 or older are refused; kprompt cannot list them, check client libraries first",
		"  verify: openssl s_client -tls1_2 -connect <host>:<port> should now fail",
	}
}

// istioMinVersionChange raises one server's TLS minimum to TLSV1_3.
func istioMinVersionChange(srv cryptoaudit.IstioServer, mesh cryptoaudit.IstioMeshTLS) (map[string]any, string) {
	cur := srv.EffectiveMin(mesh)
	if cur == "TLSV1_3" {
		return nil, ""
	}
	from := cur
	switch {
	case srv.MinVersion != "":
	case mesh.MinProtocolVersion != "":
		from = "(mesh default " + cur + ")"
	default:
		from = "(default TLSV1_2)"
	}
	return map[string]any{"op": "add", "path": "tls/minProtocolVersion", "value": "TLSV1_3"},
		"tls.minProtocolVersion: " + from + " → TLSV1_3"
}

// istioCurvesChange puts the hybrid group first on one server and keeps its
// current groups (or X25519, P-256) as fallbacks.
func istioCurvesChange(srv cryptoaudit.IstioServer, mesh cryptoaudit.IstioMeshTLS) (map[string]any, string) {
	cur := srv.EffectiveCurves(mesh)
	if slices.Contains(cur, cryptoaudit.HybridGroup) {
		return nil, ""
	}
	from := strings.Join(cur, ",")
	switch {
	case len(srv.Curves) > 0:
	case len(cur) > 0:
		from = "(mesh default " + from + ")"
	default:
		cur, from = classicalFallback, "(proxy default)"
	}
	next := append([]string{cryptoaudit.HybridGroup}, cur...)
	return map[string]any{"op": "add", "path": "tls/ecdhCurves", "value": next},
		"tls.ecdhCurves: " + from + " → " + strings.Join(next, ",")
}
