package suggest

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/kprompt/kprompt/internal/incident"
	"github.com/kprompt/kprompt/internal/planner"
)

// contourHTTPProxyPlan builds the Contour plan (CR-011) for a ContourTLS12
// finding: minimumProtocolVersion "1.3" on one root HTTPProxy's TLS host. The
// live object is read first; no plan when the host is already TLS 1.3, is TLS
// passthrough, or caps TLS at 1.2 (a minimum above the maximum makes Contour
// mark the HTTPProxy invalid, which would take the host down).
func contourHTTPProxyPlan(ctx context.Context, dyn dynamic.Interface, ref *incident.ResourceRef) (*Suggestion, *Suggestion) {
	obj := planner.ObjectRef{APIVersion: "projectcontour.io/v1", Kind: "HTTPProxy", Name: ref.Name, Namespace: ref.Namespace}
	id := ref.Namespace + "/" + ref.Name
	live, err := readLive(ctx, dyn, obj)
	if err != nil {
		return nil, &Suggestion{Code: "Crypto.ContourHTTPProxy", Title: "Contour TLS changes need a fresh read",
			Summary: fmt.Sprintf("Could not read HTTPProxy %s: %v", id, err)}
	}
	tls, ok, _ := unstructured.NestedMap(live.Object, "spec", "virtualhost", "tls")
	if !ok {
		return nil, nil
	}
	if pass, _ := tls["passthrough"].(bool); pass {
		return nil, nil
	}
	cur, _ := tls["minimumProtocolVersion"].(string)
	if cur == "1.3" {
		return nil, nil // already changed since the scan
	}
	if maxV, _ := tls["maximumProtocolVersion"].(string); maxV == "1.2" {
		return nil, &Suggestion{Code: "Crypto.ContourHTTPProxyMax", Title: "Allow TLS 1.3 on the HTTPProxy first",
			Summary: fmt.Sprintf("HTTPProxy %s sets maximumProtocolVersion 1.2; a 1.3 minimum would make Contour reject the whole HTTPProxy. kprompt does not remove fields: drop maximumProtocolVersion (or set 1.3) by hand first", id)}
	}
	if cur == "" {
		cur = "(default 1.2)"
	}
	fqdn, _, _ := unstructured.NestedString(live.Object, "spec", "virtualhost", "fqdn")
	if fqdn == "" {
		fqdn = "<host>"
	}
	diff := []string{
		fmt.Sprintf("~ spec.virtualhost.tls.minimumProtocolVersion: %s → 1.3", cur),
		fmt.Sprintf("! clients that only speak TLS 1.2 are refused on %s; kprompt cannot list them, check client libraries first", fqdn),
		"  only this host changes: Envoy uses the higher of this value and Contour's global minimum",
		"  Contour sends the new listener config to Envoy; no restart",
		fmt.Sprintf("  verify afterwards: openssl s_client -connect %s:443 -servername %s -tls1_2 should fail", fqdn, fqdn),
	}
	patch := map[string]any{"spec": map[string]any{"virtualhost": map[string]any{"tls": map[string]any{"minimumProtocolVersion": "1.3"}}}}
	act := mergePatchAction(obj, patch, diff)
	plan := cryptoPlan([]planner.Action{*act}, "Require TLS 1.3 on Contour HTTPProxy "+id)
	return &Suggestion{Code: "Crypto.ContourHTTPProxy", Title: "TLS 1.3 minimum on Contour HTTPProxy " + ref.Name, Plan: &plan,
		Summary: plan.Summary + ". If the HTTPProxy comes from Helm values or Git, change it there too or it will be reverted"}, nil
}
