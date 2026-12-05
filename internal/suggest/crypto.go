package suggest

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/kprompt/kprompt/internal/incident"
	"github.com/kprompt/kprompt/internal/intent"
	"github.com/kprompt/kprompt/internal/planner"
)

// Target values for CR-006 cert-manager plans: the cert-manager defaults
// (90-day certificates renewed 30 days before expiry).
const (
	cryptoCertDuration    = 90 * 24 * time.Hour
	cryptoCertRenewBefore = 30 * 24 * time.Hour
	istioRootNamespace    = "istio-system"
)

// FromCrypto turns crypto inventory findings into approve-gated migration plans
// (CR-006) plus guidance for findings kprompt will not patch.
//
// Plans only use OpMergePatch on fields the safety layer allowlists:
//   - cert-manager Certificate: shorter duration / renewBefore, rotationPolicy Always
//     (one plan for all Certificates);
//   - Istio PeerAuthentication: PERMISSIVE → STRICT, one plan per namespace object.
//
// Live objects are read first, so a plan never repeats a change that is already
// in place, and Certificates that ingress-shim or Gateway shim regenerate get
// guidance instead of a patch that would be overwritten.
func FromCrypto(ctx context.Context, dyn dynamic.Interface, inv incident.Investigation) ([]Suggestion, error) {
	var (
		certActions []planner.Action
		meshPlans   []Suggestion
		guidance    []Suggestion
	)
	seenGuide := map[string]bool{}
	guide := func(code, title, prompt, summary string) {
		addDriftGuidance(&guidance, seenGuide, code, title, prompt, summary)
	}
	certFindings := map[string][]string{}
	var certOrder []*incident.ResourceRef

	for _, f := range inv.Findings {
		ref := findingResource(f)
		switch f.Code {
		case "Crypto.CertManagerLongDuration", "Crypto.CertManagerKeyReuse":
			if ref == nil {
				continue
			}
			key := ref.Namespace + "/" + ref.Name
			if _, ok := certFindings[key]; !ok {
				certOrder = append(certOrder, ref)
			}
			certFindings[key] = append(certFindings[key], f.Code)
		case "Crypto.MeshMTLSPermissive":
			if ref == nil {
				continue
			}
			s, g := strictMeshPlan(ctx, dyn, ref)
			if s != nil {
				meshPlans = append(meshPlans, *s)
			}
			if g != nil {
				guide(g.Code, g.Title, g.Prompt, g.Summary)
			}
		case "Crypto.MeshMTLSPermissiveDefault":
			guide(f.Code, "Make mTLS STRICT one namespace at a time",
				"",
				"Mesh-wide STRICT is not auto-patched: apply STRICT per namespace once every client there has a sidecar, then add a STRICT PeerAuthentication in istio-system")
		case "Crypto.MeshMTLSDisabled":
			guide(f.Code, "Re-enable mTLS",
				"",
				"DISABLE is usually deliberate (a port or workload outside the mesh); review it by hand, kprompt does not patch it")
		case "Crypto.IngressNginxRetired":
			guide(f.Code, "Plan the move off ingress-nginx",
				"migrate ingress to gateway api",
				"ingress-nginx is retired and gets no security fixes; kprompt does not tune it. The recipe lists Ingress objects and Gateway API readiness (read-only)")
		case "Crypto.IngressNginxLegacyTLS", "Crypto.EndpointLegacyTLS", "Crypto.EndpointTLS12",
			"Crypto.EndpointClassicalKeyExchange", "Crypto.APIServerClassicalKeyExchange", "Crypto.APIServerTLS12":
			guide("Crypto.EdgeTLSPolicy", "Raise TLS version and prefer hybrid key exchange",
				"",
				"No automatic plan yet: Gateway TLS policy plans (TLS 1.3 minimum, X25519MLKEM768 first) are not shipped. Change the proxy or Gateway TLS settings in Git")
		}
	}

	for _, ref := range certOrder {
		act, g := certificatePatch(ctx, dyn, ref, certFindings[ref.Namespace+"/"+ref.Name])
		if act != nil {
			certActions = append(certActions, *act)
		}
		if g != nil {
			guide(g.Code, g.Title, g.Prompt, g.Summary)
		}
	}

	// Plan suggestions carry no Prompt: the hint would read `kprompt "..." --approve`,
	// and --approve on a crypto audit approves every offered plan, STRICT included.
	// Each plan is offered for approval right after the list instead.
	var out []Suggestion
	if len(certActions) > 0 {
		plan := cryptoPlan(certActions, fmt.Sprintf("Shorten lifetimes / rotate keys on %d cert-manager Certificate(s)", len(certActions)))
		out = append(out, Suggestion{
			Code:    "Crypto.CertManagerMigration",
			Title:   "Short-lived certificates with a new key on every renewal",
			Plan:    &plan,
			Summary: plan.Summary + ". If a Certificate is managed in Git or Helm, change it there too or it will be reverted",
		})
	}
	out = append(out, meshPlans...)
	out = append(out, guidance...)
	return out, nil
}

func cryptoPlan(actions []planner.Action, summary string) planner.ExecutionPlan {
	return planner.ExecutionPlan{
		Intent: intent.Intent{
			Kind:   intent.KindPatch,
			Target: intent.Target{Kind: actions[0].Object.Kind, Namespace: actions[0].Object.Namespace},
			Params: map[string]any{"reason": "CryptoMigration"},
		},
		Actions:          actions,
		Summary:          summary,
		RequiresApproval: true,
	}
}

// certificatePatch builds the merge patch for one Certificate, or guidance when
// it cannot be patched safely.
func certificatePatch(ctx context.Context, dyn dynamic.Interface, ref *incident.ResourceRef, codes []string) (*planner.Action, *Suggestion) {
	obj := planner.ObjectRef{APIVersion: "cert-manager.io/v1", Kind: "Certificate", Name: ref.Name, Namespace: ref.Namespace}
	live, err := readLive(ctx, dyn, obj)
	if err != nil {
		return nil, &Suggestion{Code: "Crypto.CertManagerMigration", Title: "Certificate changes need a fresh read",
			Summary: fmt.Sprintf("Could not read Certificate %s/%s: %v", ref.Namespace, ref.Name, err)}
	}
	if owner := shimOwner(live); owner != "" {
		return nil, &Suggestion{Code: "Crypto.CertManagerShim", Title: "Set lifetimes on the " + owner,
			Summary: fmt.Sprintf("Certificate %s/%s is generated from %s; cert-manager would overwrite a patch. Set the cert-manager.io/duration, cert-manager.io/renew-before and cert-manager.io/private-key-rotation-policy annotations there", ref.Namespace, ref.Name, owner)}
	}

	spec := map[string]any{}
	var diff []string
	if hasCode(codes, "Crypto.CertManagerLongDuration") {
		cur, _, _ := unstructured.NestedString(live.Object, "spec", "duration")
		if d, err := time.ParseDuration(cur); err == nil && d > cryptoCertDuration {
			spec["duration"] = cryptoCertDuration.String()
			diff = append(diff, fmt.Sprintf("~ spec.duration: %s → %s (90 days)", cur, cryptoCertDuration))
			if rb, _, _ := unstructured.NestedString(live.Object, "spec", "renewBefore"); rb != "" {
				if r, err := time.ParseDuration(rb); err == nil && r > cryptoCertRenewBefore {
					spec["renewBefore"] = cryptoCertRenewBefore.String()
					diff = append(diff, fmt.Sprintf("~ spec.renewBefore: %s → %s (30 days)", rb, cryptoCertRenewBefore))
				}
			}
		}
	}
	if hasCode(codes, "Crypto.CertManagerKeyReuse") {
		if p, _, _ := unstructured.NestedString(live.Object, "spec", "privateKey", "rotationPolicy"); p == "Never" {
			spec["privateKey"] = map[string]any{"rotationPolicy": "Always"}
			diff = append(diff, "~ spec.privateKey.rotationPolicy: Never → Always")
		}
	}
	if len(spec) == 0 {
		return nil, nil // already fixed since the scan
	}
	return mergePatchAction(obj, map[string]any{"spec": spec}, diff), nil
}

// strictMeshPlan builds a PERMISSIVE → STRICT plan for one namespace-scoped
// PeerAuthentication. The mesh-wide default in istio-system gets guidance only.
func strictMeshPlan(ctx context.Context, dyn dynamic.Interface, ref *incident.ResourceRef) (*Suggestion, *Suggestion) {
	obj := planner.ObjectRef{APIVersion: ref.APIVersion, Kind: "PeerAuthentication", Name: ref.Name, Namespace: ref.Namespace}
	if obj.APIVersion == "" {
		obj.APIVersion = "security.istio.io/v1"
	}
	live, err := readLive(ctx, dyn, obj)
	if err != nil {
		return nil, &Suggestion{Code: "Crypto.MeshStrict", Title: "PeerAuthentication changes need a fresh read",
			Summary: fmt.Sprintf("Could not read PeerAuthentication %s/%s: %v", ref.Namespace, ref.Name, err)}
	}
	_, hasSelector, _ := unstructured.NestedMap(live.Object, "spec", "selector")
	if ref.Namespace == istioRootNamespace && !hasSelector {
		return nil, &Suggestion{Code: "Crypto.MeshMTLSPermissiveDefault", Title: "Make mTLS STRICT one namespace at a time",
			Summary: "The mesh-wide PeerAuthentication in istio-system is not auto-patched: go STRICT per namespace first"}
	}
	if mode, _, _ := unstructured.NestedString(live.Object, "spec", "mtls", "mode"); !strings.EqualFold(mode, "PERMISSIVE") {
		return nil, nil
	}
	scope := "every workload in namespace " + ref.Namespace
	if hasSelector {
		scope = "the selected workloads in namespace " + ref.Namespace
	}
	diff := []string{
		"~ spec.mtls.mode: PERMISSIVE → STRICT",
		"! applies to " + scope + "; callers without an Istio sidecar will be refused",
		"  portLevelMtls entries are left as they are",
	}
	act := mergePatchAction(obj, map[string]any{"spec": map[string]any{"mtls": map[string]any{"mode": "STRICT"}}}, diff)
	plan := cryptoPlan([]planner.Action{*act}, fmt.Sprintf("Require mTLS (STRICT) for PeerAuthentication %s/%s", ref.Namespace, ref.Name))
	return &Suggestion{
		Code:    "Crypto.MeshStrict",
		Title:   "Refuse plaintext in " + ref.Namespace,
		Plan:    &plan,
		Summary: plan.Summary + ". Check that every client of these workloads has a sidecar first",
	}, nil
}

func mergePatchAction(obj planner.ObjectRef, patch map[string]any, diff []string) *planner.Action {
	raw, _ := json.Marshal(patch) // maps of strings always marshal
	header := fmt.Sprintf("~ %s %s/%s (merge patch)", obj.Kind, obj.Namespace, obj.Name)
	return &planner.Action{
		Op:       planner.OpMergePatch,
		Backend:  "cryptoaudit",
		Object:   obj,
		Manifest: string(raw),
		Diff:     header + "\n  " + strings.Join(diff, "\n  "),
	}
}

func readLive(ctx context.Context, dyn dynamic.Interface, obj planner.ObjectRef) (*unstructured.Unstructured, error) {
	if dyn == nil {
		return nil, fmt.Errorf("no dynamic client")
	}
	gvr, ok := planner.MergePatchGVR(obj)
	if !ok {
		return nil, fmt.Errorf("%s %s is not patchable", obj.APIVersion, obj.Kind)
	}
	live, err := dyn.Resource(gvr).Namespace(obj.Namespace).Get(ctx, obj.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("not found (deleted since the scan?)")
	}
	return live, err
}

// shimOwner names the Ingress or Gateway a Certificate was generated from.
func shimOwner(obj *unstructured.Unstructured) string {
	for _, o := range obj.GetOwnerReferences() {
		if o.Kind == "Ingress" || o.Kind == "Gateway" {
			return o.Kind + " " + o.Name
		}
	}
	return ""
}

func findingResource(f incident.Finding) *incident.ResourceRef {
	for _, e := range f.Evidence {
		if e.Resource != nil && e.Resource.Name != "" {
			return e.Resource
		}
	}
	return nil
}

func hasCode(codes []string, code string) bool {
	for _, c := range codes {
		if c == code {
			return true
		}
	}
	return false
}
