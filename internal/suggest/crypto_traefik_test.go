package suggest

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/kprompt/kprompt/internal/cryptoaudit"
	"github.com/kprompt/kprompt/internal/incident"
	"github.com/kprompt/kprompt/internal/safety"
)

func traefikOption(name string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "traefik.io/v1alpha1", "kind": "TLSOption",
		"metadata": map[string]any{"name": name, "namespace": "traefik"}, "spec": spec,
	}}
}

func traefikDynamic(t *testing.T, objs ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cryptoaudit.TraefikTLSOptionGVR: "TLSOptionList",
	})
	for _, o := range objs {
		if err := dyn.Tracker().Create(cryptoaudit.TraefikTLSOptionGVR, o, "traefik"); err != nil {
			t.Fatal(err)
		}
	}
	return dyn
}

func traefikFindings(name string, codes ...string) incident.Investigation {
	var inv incident.Investigation
	for _, c := range codes {
		inv.Findings = append(inv.Findings, cryptoFinding(c, "traefik.io/v1alpha1", "TLSOption", name, "traefik"))
	}
	return inv
}

func TestTraefikPlans(t *testing.T) {
	dyn := traefikDynamic(t, traefikOption("default", map[string]any{"curvePreferences": []any{"CurveP256", "X25519"}, "sniStrict": true}))
	out, err := FromCrypto(context.Background(), dyn, traefikFindings("default", "Crypto.TraefikTLS12", "Crypto.TraefikClassicalKeyExchange"))
	if err != nil {
		t.Fatal(err)
	}
	plans := ActionablePlans(out)
	if len(plans) != 2 {
		t.Fatalf("want TLS 1.3 and hybrid plans, got %+v", out)
	}
	minA, kexA := plans[0].Plan.Actions[0], plans[1].Plan.Actions[0]
	if minA.Manifest != `{"spec":{"minVersion":"VersionTLS13"}}` || !strings.Contains(minA.Diff, "(default VersionTLS12) → VersionTLS13") {
		t.Fatalf("minVersion plan: %s\n%s", minA.Manifest, minA.Diff)
	}
	var patch map[string]any
	_ = json.Unmarshal([]byte(kexA.Manifest), &patch)
	if b, _ := json.Marshal(patch["spec"].(map[string]any)["curvePreferences"]); string(b) != `["X25519MLKEM768","CurveP256","X25519"]` {
		t.Fatalf("curves: %s", b)
	}
	for _, p := range plans {
		a := p.Plan.Actions[0]
		if !strings.Contains(a.Diff, "applies to every router") || !strings.Contains(a.Diff, "openssl s_client") {
			t.Fatalf("default option and verify hint must be called out:\n%s", a.Diff)
		}
		if !strings.Contains(p.Summary, "Helm values or Git") {
			t.Fatalf("summary: %s", p.Summary)
		}
		if r := safety.EvaluatePlan(*p.Plan); r.Denied {
			t.Fatalf("generated plan denied by safety: %s", r.Message)
		}
		if FormatPromptHint(p) != "" {
			t.Fatal("plan suggestions must not hint --approve")
		}
	}
	if r := safety.EvaluatePlan(*plans[0].Plan); r.Risk != safety.RiskHigh {
		t.Fatalf("TLS 1.3 minimum risk: %s", r.Risk)
	}
}

func TestTraefikPlansSkipWhenFixed(t *testing.T) {
	dyn := traefikDynamic(t, traefikOption("strict", map[string]any{"minVersion": "VersionTLS13", "curvePreferences": []any{"X25519MLKEM768", "X25519"}}))
	out, err := FromCrypto(context.Background(), dyn, traefikFindings("strict", "Crypto.TraefikTLS12", "Crypto.TraefikClassicalKeyExchange"))
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 0 {
		t.Fatalf("already fixed since the scan: want nothing, got %+v", out)
	}
	out, _ = FromCrypto(context.Background(), dyn, traefikFindings("strict", "Crypto.TraefikLegacyTLS"))
	if len(out) != 0 {
		t.Fatalf("minVersion already TLS 1.3: %+v", out)
	}
}

func TestTraefikPlansGuidance(t *testing.T) {
	out, _ := FromCrypto(context.Background(), traefikDynamic(t), traefikFindings("gone", "Crypto.TraefikTLS12"))
	if len(out) != 1 || out[0].Plan != nil || out[0].Code != "Crypto.TraefikTLSOption" || !strings.Contains(out[0].Summary, "not found") {
		t.Fatalf("deleted TLSOption: want fresh-read guidance, got %+v", out)
	}
	inv := traefikFindings("x", "Crypto.TraefikKeyExchangeUpgrade", "Crypto.TraefikKeyExchangeUnknown", "Crypto.TraefikMaxTLS12")
	inv.Findings = append(inv.Findings, incident.Finding{Code: "Crypto.TraefikDefaultTLS12"})
	out, _ = FromCrypto(context.Background(), nil, inv)
	if len(out) != 4 || len(ActionablePlans(out)) != 0 {
		t.Fatalf("upgrade/unknown/maxVersion/no default: guidance only, got %+v", out)
	}
}
