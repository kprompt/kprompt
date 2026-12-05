package suggest

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/kprompt/kprompt/internal/incident"
	"github.com/kprompt/kprompt/internal/planner"
)

func certificate(name, ns string, spec map[string]any, owner string) *unstructured.Unstructured {
	meta := map[string]any{"name": name, "namespace": ns}
	if owner != "" {
		meta["ownerReferences"] = []any{map[string]any{"apiVersion": "networking.k8s.io/v1", "kind": owner, "name": "web", "uid": "u1"}}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate", "metadata": meta, "spec": spec,
	}}
}

func peerAuthentication(name, ns, mode string, selector bool) *unstructured.Unstructured {
	spec := map[string]any{"mtls": map[string]any{"mode": mode}}
	if selector {
		spec["selector"] = map[string]any{"matchLabels": map[string]any{"app": "api"}}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "security.istio.io/v1", "kind": "PeerAuthentication",
		"metadata": map[string]any{"name": name, "namespace": ns}, "spec": spec,
	}}
}

func cryptoFinding(code, apiVersion, kind, name, ns string) incident.Finding {
	return incident.Finding{Code: code, Namespace: ns, Evidence: []incident.EvidenceRef{{
		Type: incident.EvidenceObject, Resource: &incident.ResourceRef{APIVersion: apiVersion, Kind: kind, Name: name, Namespace: ns},
	}}}
}

func dynWith(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), objs...)
}

func patchOf(t *testing.T, a planner.Action) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(a.Manifest), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestFromCryptoCertificates(t *testing.T) {
	dyn := dynWith(
		certificate("api", "prod", map[string]any{"duration": "8760h", "renewBefore": "1440h", "privateKey": map[string]any{"rotationPolicy": "Never"}}, ""),
		certificate("web", "prod", map[string]any{"duration": "8760h"}, "Ingress"),
	)
	inv := incident.Investigation{Findings: []incident.Finding{
		cryptoFinding("Crypto.CertManagerLongDuration", "cert-manager.io/v1", "Certificate", "api", "prod"),
		cryptoFinding("Crypto.CertManagerKeyReuse", "cert-manager.io/v1", "Certificate", "api", "prod"),
		cryptoFinding("Crypto.CertManagerLongDuration", "cert-manager.io/v1", "Certificate", "web", "prod"),
		cryptoFinding("Crypto.CertManagerLongDuration", "cert-manager.io/v1", "Certificate", "gone", "prod"),
	}}
	out, err := FromCrypto(context.Background(), dyn, inv)
	if err != nil {
		t.Fatal(err)
	}
	plans := ActionablePlans(out)
	if len(plans) != 1 || len(plans[0].Plan.Actions) != 1 {
		t.Fatalf("want one plan with one action, got %+v", out)
	}
	p := plans[0].Plan
	if !p.RequiresApproval {
		t.Fatal("migration plans must require approval")
	}
	a := p.Actions[0]
	if a.Op != planner.OpMergePatch || a.Object.Name != "api" {
		t.Fatalf("unexpected action %+v", a)
	}
	spec := patchOf(t, a)["spec"].(map[string]any)
	if spec["duration"] != "2160h0m0s" || spec["renewBefore"] != "720h0m0s" {
		t.Fatalf("lifetimes not shortened: %v", spec)
	}
	if spec["privateKey"].(map[string]any)["rotationPolicy"] != "Always" {
		t.Fatalf("rotation not set: %v", spec)
	}
	if !strings.Contains(a.Diff, "8760h → 2160h0m0s") {
		t.Fatalf("diff should show old and new duration:\n%s", a.Diff)
	}
	codes := map[string]string{}
	for _, s := range out {
		codes[s.Code] = s.Summary
	}
	if !strings.Contains(codes["Crypto.CertManagerShim"], "Ingress web") {
		t.Fatalf("shim-owned Certificate needs guidance, got %v", codes)
	}
	if !strings.Contains(codes["Crypto.CertManagerMigration"], "gone") {
		t.Fatalf("missing Certificate should be reported, got %v", codes)
	}
}

func TestFromCryptoCertificateAlreadyFixed(t *testing.T) {
	dyn := dynWith(certificate("api", "prod", map[string]any{"duration": "2160h"}, ""))
	inv := incident.Investigation{Findings: []incident.Finding{
		cryptoFinding("Crypto.CertManagerLongDuration", "cert-manager.io/v1", "Certificate", "api", "prod"),
	}}
	out, err := FromCrypto(context.Background(), dyn, inv)
	if err != nil {
		t.Fatal(err)
	}
	if len(ActionablePlans(out)) != 0 {
		t.Fatalf("no plan when the live object is already fixed: %+v", out)
	}
}

func TestFromCryptoMeshStrict(t *testing.T) {
	dyn := dynWith(
		peerAuthentication("default", "payments", "PERMISSIVE", false),
		peerAuthentication("legacy", "orders", "PERMISSIVE", true),
		peerAuthentication("default", "istio-system", "PERMISSIVE", false),
	)
	inv := incident.Investigation{Findings: []incident.Finding{
		cryptoFinding("Crypto.MeshMTLSPermissive", "security.istio.io/v1", "PeerAuthentication", "default", "payments"),
		cryptoFinding("Crypto.MeshMTLSPermissive", "security.istio.io/v1", "PeerAuthentication", "legacy", "orders"),
		cryptoFinding("Crypto.MeshMTLSPermissive", "security.istio.io/v1", "PeerAuthentication", "default", "istio-system"),
		cryptoFinding("Crypto.IngressNginxRetired", "apps/v1", "Deployment", "ingress-nginx-controller", "ingress-nginx"),
	}}
	out, err := FromCrypto(context.Background(), dyn, inv)
	if err != nil {
		t.Fatal(err)
	}
	plans := ActionablePlans(out)
	if len(plans) != 2 {
		t.Fatalf("want one STRICT plan per namespace object (root excluded), got %d: %+v", len(plans), out)
	}
	for _, p := range plans {
		a := p.Plan.Actions[0]
		if a.Object.Namespace == "istio-system" {
			t.Fatal("mesh-wide default must not be auto-patched")
		}
		mode := patchOf(t, a)["spec"].(map[string]any)["mtls"].(map[string]any)["mode"]
		if mode != "STRICT" || !strings.Contains(a.Diff, "without an Istio sidecar") {
			t.Fatalf("unexpected STRICT action %+v", a)
		}
	}
	if !strings.Contains(plans[1].Plan.Actions[0].Diff, "selected workloads") {
		t.Fatalf("selector scope should be named:\n%s", plans[1].Plan.Actions[0].Diff)
	}
	var sawRoot, sawNginx bool
	for _, s := range out {
		sawRoot = sawRoot || s.Code == "Crypto.MeshMTLSPermissiveDefault"
		sawNginx = sawNginx || (s.Code == "Crypto.IngressNginxRetired" && s.Prompt == "migrate ingress to gateway api")
	}
	if !sawRoot || !sawNginx {
		t.Fatalf("missing guidance (root=%v nginx=%v): %+v", sawRoot, sawNginx, out)
	}
}

func TestFromCryptoWithoutDynamic(t *testing.T) {
	inv := incident.Investigation{Findings: []incident.Finding{
		cryptoFinding("Crypto.CertManagerKeyReuse", "cert-manager.io/v1", "Certificate", "api", "prod"),
	}}
	out, err := FromCrypto(context.Background(), nil, inv)
	if err != nil {
		t.Fatal(err)
	}
	if len(ActionablePlans(out)) != 0 || len(out) != 1 {
		t.Fatalf("without a dynamic client only guidance is possible: %+v", out)
	}
}

// No suggestion may hint `kprompt "..." --approve`: on a crypto audit that flag
// approves every offered plan, STRICT included.
func TestFromCryptoNoApproveHints(t *testing.T) {
	dyn := dynWith(
		certificate("api", "prod", map[string]any{"duration": "8760h"}, ""),
		peerAuthentication("default", "payments", "PERMISSIVE", false),
	)
	inv := incident.Investigation{Findings: []incident.Finding{
		cryptoFinding("Crypto.CertManagerLongDuration", "cert-manager.io/v1", "Certificate", "api", "prod"),
		cryptoFinding("Crypto.MeshMTLSPermissive", "security.istio.io/v1", "PeerAuthentication", "default", "payments"),
		cryptoFinding("Crypto.MeshMTLSPermissiveDefault", "", "Namespace", "istio-system", ""),
		cryptoFinding("Crypto.MeshMTLSDisabled", "security.istio.io/v1", "PeerAuthentication", "legacy", "payments"),
		cryptoFinding("Crypto.EndpointClassicalKeyExchange", "", "Service", "web", "prod"),
	}}
	out, err := FromCrypto(context.Background(), dyn, inv)
	if err != nil {
		t.Fatal(err)
	}
	if len(ActionablePlans(out)) != 2 {
		t.Fatalf("want cert-manager and STRICT plans: %+v", out)
	}
	codes := map[string]bool{}
	for _, s := range out {
		codes[s.Code] = true
		if hint := FormatPromptHint(s); hint != "" {
			t.Errorf("%s hints %q", s.Code, hint)
		}
	}
	for _, c := range []string{"Crypto.MeshMTLSPermissiveDefault", "Crypto.MeshMTLSDisabled", "Crypto.EdgeTLSPolicy"} {
		if !codes[c] {
			t.Errorf("missing guidance %s: %+v", c, out)
		}
	}
}
