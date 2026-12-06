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

func ctp(name string, targets []any, tls map[string]any) *unstructured.Unstructured {
	spec := map[string]any{"targetRefs": targets}
	if tls != nil {
		spec["tls"] = tls
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "gateway.envoyproxy.io/v1alpha1", "kind": "ClientTrafficPolicy",
		"metadata": map[string]any{"name": name, "namespace": "prod"}, "spec": spec,
	}}
}

func gwTarget(name, section string) map[string]any {
	r := map[string]any{"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": name}
	if section != "" {
		r["sectionName"] = section
	}
	return r
}

func ctpDynamic(t *testing.T, objs ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cryptoaudit.ClientTrafficGVR: "ClientTrafficPolicyList",
	})
	for _, o := range objs {
		if err := dyn.Tracker().Create(cryptoaudit.ClientTrafficGVR, o, "prod"); err != nil {
			t.Fatal(err)
		}
	}
	return dyn
}

func gatewayFindings(codes ...string) incident.Investigation {
	var inv incident.Investigation
	for _, c := range codes {
		inv.Findings = append(inv.Findings, cryptoFinding(c, "gateway.networking.k8s.io/v1", "Gateway", "web", "prod"))
	}
	return inv
}

func TestGatewayPlansCreatePolicy(t *testing.T) {
	out, err := FromCrypto(context.Background(), ctpDynamic(t), gatewayFindings("Crypto.GatewayTLS12", "Crypto.GatewayClassicalKeyExchange"))
	if err != nil {
		t.Fatal(err)
	}
	plans := ActionablePlans(out)
	if len(plans) != 2 {
		t.Fatalf("want TLS 1.3 and hybrid plans, got %+v", out)
	}
	minA, kexA := plans[0].Plan.Actions[0], plans[1].Plan.Actions[0]
	if minA.Object.Name != "kprompt-tls-web" || minA.Create == "" || !strings.Contains(minA.Diff, "created if missing") {
		t.Fatalf("TLS plan should create kprompt-tls-web: %+v", minA)
	}
	if !strings.Contains(minA.Diff, "(default 1.2) → 1.3") {
		t.Fatalf("diff: %s", minA.Diff)
	}
	var patch map[string]any
	_ = json.Unmarshal([]byte(kexA.Manifest), &patch)
	curves := patch["spec"].(map[string]any)["tls"].(map[string]any)["ecdhCurves"]
	if b, _ := json.Marshal(curves); string(b) != `["X25519MLKEM768","X25519","P-256"]` {
		t.Fatalf("curves: %s", b)
	}
	for _, p := range plans {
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

func TestGatewayPlansPatchExisting(t *testing.T) {
	dyn := ctpDynamic(t, ctp("edge", []any{gwTarget("web", ""), gwTarget("api", "")}, map[string]any{"minVersion": "1.2", "ecdhCurves": []any{"P-256", "X25519"}}))
	out, err := FromCrypto(context.Background(), dyn, gatewayFindings("Crypto.GatewayTLS12", "Crypto.GatewayClassicalKeyExchange"))
	if err != nil {
		t.Fatal(err)
	}
	plans := ActionablePlans(out)
	if len(plans) != 2 {
		t.Fatalf("plans: %+v", out)
	}
	for _, p := range plans {
		a := p.Plan.Actions[0]
		if a.Object.Name != "edge" || a.Create != "" {
			t.Fatalf("should patch existing policy without create: %+v", a)
		}
		if !strings.Contains(a.Diff, "also applies to Gateway(s) api") {
			t.Fatalf("shared policy must be called out:\n%s", a.Diff)
		}
	}
	if !strings.Contains(plans[1].Plan.Actions[0].Diff, "P-256,X25519 → X25519MLKEM768,P-256,X25519") {
		t.Fatalf("existing order kept after hybrid: %s", plans[1].Plan.Actions[0].Diff)
	}
}

func TestGatewayPlansGuidanceOnly(t *testing.T) {
	cases := map[string]*unstructured.Unstructured{
		"listener policy": ctp("https-only", []any{gwTarget("web", "https")}, nil),
		"name taken":      ctp("kprompt-tls-web", []any{gwTarget("api", "")}, nil),
	}
	for name, obj := range cases {
		out, err := FromCrypto(context.Background(), ctpDynamic(t, obj), gatewayFindings("Crypto.GatewayTLS12"))
		if err != nil {
			t.Fatal(err)
		}
		if len(ActionablePlans(out)) != 0 || len(out) != 1 || out[0].Code != "Crypto.GatewayTLSPolicy" {
			t.Errorf("%s: want guidance only, got %+v", name, out)
		}
	}
	out, _ := FromCrypto(context.Background(), nil, gatewayFindings("Crypto.GatewayKeyExchangeUnsupported", "Crypto.GatewayKeyExchangeUnknown"))
	if len(out) != 2 || len(ActionablePlans(out)) != 0 {
		t.Fatalf("unsupported/unknown Envoy: guidance only, got %+v", out)
	}
}
