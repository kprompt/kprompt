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
// Plans only use OpMergePatch / OpJSONPatch on fields the safety layer allowlists:
//   - cert-manager Certificate: shorter duration / renewBefore, rotationPolicy Always
//     (one plan for all Certificates);
//   - Istio PeerAuthentication: PERMISSIVE → STRICT, one plan per namespace object;
//   - Envoy Gateway ClientTrafficPolicy: TLS 1.3 minimum and hybrid key exchange
//     first, up to two plans per Gateway (see gatewayTLSPlan);
//   - Istio Gateway servers (OpJSONPatch): the same two changes, pinned per server
//     (see istioGatewayPlan);
//   - Traefik TLSOption: TLS 1.3 minimum, and X25519MLKEM768 added to an explicit
//     classical curvePreferences list (see traefikTLSPlan);
//   - Contour HTTPProxy: TLS 1.3 minimum per host (see contourHTTPProxyPlan).
//
// Live objects are read first, so a plan never repeats a change that is already
// in place, and Certificates that ingress-shim or Gateway shim regenerate get
// guidance instead of a patch that would be overwritten.
func FromCrypto(ctx context.Context, dyn dynamic.Interface, inv incident.Investigation) ([]Suggestion, error) {
	b := &cryptoSuggester{ctx: ctx, dyn: dyn, seen: map[string]bool{}, certFindings: map[string][]string{}}
	for _, f := range inv.Findings {
		b.add(f)
	}
	return b.result(), nil
}

// cryptoGuidance is the fixed follow-up for findings kprompt never patches.
var cryptoGuidance = map[string][3]string{
	"Crypto.MeshMTLSPermissiveDefault": {"Make mTLS STRICT one namespace at a time", "",
		"Mesh-wide STRICT is not auto-patched: apply STRICT per namespace once every client there has a sidecar, then add a STRICT PeerAuthentication in istio-system"},
	"Crypto.MeshMTLSDisabled": {"Re-enable mTLS", "",
		"DISABLE is usually deliberate (a port or workload outside the mesh); review it by hand, kprompt does not patch it"},
	"Crypto.IngressNginxRetired": {"Plan the move off ingress-nginx", "migrate ingress to gateway api",
		"ingress-nginx is retired and gets no security fixes; kprompt does not tune it. The recipe lists Ingress objects and Gateway API readiness (read-only)"},
	"Crypto.GatewayKeyExchangeUnsupported": {"Upgrade Envoy Gateway before preferring hybrid key exchange", "",
		"This Envoy cannot negotiate X25519MLKEM768, so kprompt refuses the plan. Envoy Gateway v1.9 (Envoy 1.39) supports it; v1.10 (Envoy 1.40) offers it by default"},
	"Crypto.IstioGatewayKeyExchangeMeshOnly": {"Prefer hybrid key exchange mesh-wide, or upgrade Istio", "",
		"Before Istio 1.32 a Gateway server cannot set ecdhCurves, so kprompt offers no plan. Set meshConfig.tlsDefaults.ecdhCurves with X25519MLKEM768 first in your Istio install values (it applies to all non-ISTIO_MUTUAL TLS), or upgrade to Istio 1.32+"},
	"Crypto.IstioGatewayKeyExchangeUnknown": {"Check the Istio version first", "",
		"kprompt could not read the istiod and gateway proxy images, so it offers no key-exchange plan. Re-run cluster-wide, or check the istiod image tag (per-server ecdhCurves needs Istio 1.32+)"},
	"Crypto.TraefikDefaultTLS12": {"Create a default TLSOption with TLS 1.3", "",
		"Traefik has no TLSOption named default, so there is nothing to patch. If every client speaks TLS 1.3, add a TLSOption named default with minVersion: VersionTLS13 (only one default may exist, in any namespace) in Git or your Helm values"},
	"Crypto.TraefikMaxTLS12": {"Allow TLS 1.3 on this TLSOption", "",
		"maxVersion below VersionTLS13 rules out hybrid key exchange. kprompt does not remove fields: drop maxVersion (or set VersionTLS13) by hand once the reason for the cap is gone"},
	"Crypto.TraefikKeyExchangeUpgrade": {"Upgrade Traefik before adding hybrid key exchange", "",
		"Traefik v3.4.2+ offers X25519MLKEM768 by default; v3.5.0+ also accepts it in curvePreferences. Older versions reject the name and the whole TLS option, so kprompt offers no plan. Upgrade Traefik, or on v3.4.2+ remove curvePreferences to use Go's defaults"},
	"Crypto.TraefikKeyExchangeUnknown": {"Check the Traefik version first", "",
		"kprompt could not read the Traefik image tag (pods app.kubernetes.io/name=traefik), so it offers no key-exchange plan. Re-run cluster-wide, or check the tag: v3.4.2+ offers X25519MLKEM768 by default, v3.5.0+ accepts it in curvePreferences"},
	"Crypto.ContourMaxTLS12": {"Allow TLS 1.3 on this HTTPProxy", "",
		"maximumProtocolVersion 1.2 rules out hybrid key exchange, and a 1.3 minimum would make Contour reject the HTTPProxy. kprompt does not remove fields: drop maximumProtocolVersion (or set 1.3) by hand once the reason for the cap is gone"},
	"Crypto.ContourKeyExchangeUpgrade": {"Upgrade Contour's Envoy for hybrid key exchange", "",
		"Contour v1.33 and older set no key-exchange groups, so Envoy's defaults apply: Envoy 1.40+ offers X25519MLKEM768, older Envoy does not. kprompt offers no plan. Move to a Contour release that ships Envoy 1.40+ (or the ecdhCurves setting, on Contour's main branch for the next release), following Contour's compatibility matrix"},
	"Crypto.ContourKeyExchangeUnknown": {"Check the Envoy version under Contour first", "",
		"kprompt could not read the image tag of Contour's Envoy pods (labels app=envoy or app.kubernetes.io/name=contour), so it cannot tell whether X25519MLKEM768 is offered. Re-run cluster-wide, or check the envoy image tag (1.40+ offers it by default)"},
	"Crypto.GatewayKeyExchangeUnknown": {"Check the Envoy version first", "",
		"kprompt could not see the proxy pods, so it cannot confirm ML-KEM support and offers no key-exchange plan. Re-run cluster-wide, or check the envoy image tag (1.40+ offers X25519MLKEM768 by default)"},
}

// edgeTLSCodes share one guidance line: TLS findings kprompt cannot patch.
var edgeTLSCodes = map[string]bool{
	"Crypto.IngressNginxLegacyTLS": true, "Crypto.EndpointLegacyTLS": true, "Crypto.EndpointTLS12": true,
	"Crypto.EndpointClassicalKeyExchange": true, "Crypto.APIServerClassicalKeyExchange": true, "Crypto.APIServerTLS12": true,
}

type cryptoSuggester struct {
	ctx          context.Context
	dyn          dynamic.Interface
	seen         map[string]bool
	certFindings map[string][]string
	certOrder    []*incident.ResourceRef
	plans        []Suggestion // mesh, then Gateway plans, in finding order
	guidance     []Suggestion
}

func (b *cryptoSuggester) guide(code, title, prompt, summary string) {
	addDriftGuidance(&b.guidance, b.seen, code, title, prompt, summary)
}

func (b *cryptoSuggester) keep(plan, guidance *Suggestion) {
	if plan != nil {
		b.plans = append(b.plans, *plan)
	}
	if guidance != nil {
		b.guide(guidance.Code, guidance.Title, guidance.Prompt, guidance.Summary)
	}
}

func (b *cryptoSuggester) add(f incident.Finding) {
	if g, ok := cryptoGuidance[f.Code]; ok {
		b.guide(f.Code, g[0], g[1], g[2])
		return
	}
	if edgeTLSCodes[f.Code] {
		b.guide("Crypto.EdgeTLSPolicy", "Raise TLS version and prefer hybrid key exchange", "",
			"No automatic plan for this endpoint: kprompt patches TLS policy only for Gateways run by Envoy Gateway, Istio Gateway resources, Traefik TLSOptions and Contour HTTPProxy hosts. Change the proxy or ingress TLS settings in Git")
		return
	}
	ref := findingResource(f)
	if ref == nil {
		return
	}
	switch f.Code {
	case "Crypto.CertManagerLongDuration", "Crypto.CertManagerKeyReuse":
		key := ref.Namespace + "/" + ref.Name
		if _, ok := b.certFindings[key]; !ok {
			b.certOrder = append(b.certOrder, ref)
		}
		b.certFindings[key] = append(b.certFindings[key], f.Code)
	case "Crypto.MeshMTLSPermissive":
		b.keep(strictMeshPlan(b.ctx, b.dyn, ref))
	case "Crypto.GatewayTLS12", "Crypto.GatewayLegacyTLS", "Crypto.GatewayClassicalKeyExchange":
		b.keep(gatewayTLSPlan(b.ctx, b.dyn, ref, f.Code))
	case "Crypto.IstioGatewayTLS12", "Crypto.IstioGatewayLegacyTLS", "Crypto.IstioGatewayClassicalKeyExchange":
		b.keep(istioGatewayPlan(b.ctx, b.dyn, ref, f.Code))
	case "Crypto.TraefikTLS12", "Crypto.TraefikLegacyTLS", "Crypto.TraefikClassicalKeyExchange":
		b.keep(traefikTLSPlan(b.ctx, b.dyn, ref, f.Code))
	case "Crypto.ContourTLS12":
		b.keep(contourHTTPProxyPlan(b.ctx, b.dyn, ref))
	}
}

// result puts the cert-manager plan first, then the other plans, then guidance.
// Plan suggestions carry no Prompt: the hint would read `kprompt "..." --approve`,
// and --approve on a crypto audit approves every offered plan, STRICT included.
// Each plan is offered for approval right after the list instead.
func (b *cryptoSuggester) result() []Suggestion {
	var certActions []planner.Action
	for _, ref := range b.certOrder {
		act, g := certificatePatch(b.ctx, b.dyn, ref, b.certFindings[ref.Namespace+"/"+ref.Name])
		if act != nil {
			certActions = append(certActions, *act)
		}
		if g != nil {
			b.guide(g.Code, g.Title, g.Prompt, g.Summary)
		}
	}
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
	out = append(out, b.plans...)
	return append(out, b.guidance...)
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
