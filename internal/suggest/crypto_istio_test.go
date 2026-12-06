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
	"github.com/kprompt/kprompt/internal/planner"
	"github.com/kprompt/kprompt/internal/safety"
)

var testConfigMapGVR = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

func istioGW(servers ...any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "networking.istio.io/v1", "kind": "Gateway",
		"metadata": map[string]any{"name": "edge", "namespace": "istio-ingress"},
		"spec":     map[string]any{"selector": map[string]any{"istio": "ingressgateway"}, "servers": servers},
	}}
}

func istioSrv(port int64, name string, tls map[string]any) map[string]any {
	srv := map[string]any{"port": map[string]any{"number": port, "name": name}, "hosts": []any{"*"}}
	if tls != nil {
		srv["tls"] = tls
	}
	return srv
}

func istioDynamic(t *testing.T, gw *unstructured.Unstructured, mesh string) *dynamicfake.FakeDynamicClient {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	if gw != nil {
		if err := dyn.Tracker().Create(cryptoaudit.IstioGatewayGVR, gw, "istio-ingress"); err != nil {
			t.Fatal(err)
		}
	}
	if mesh != "" {
		cm := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"name": "istio", "namespace": "istio-system"},
			"data":     map[string]any{"mesh": mesh},
		}}
		if err := dyn.Tracker().Create(testConfigMapGVR, cm, "istio-system"); err != nil {
			t.Fatal(err)
		}
	}
	return dyn
}

func istioFindings(codes ...string) incident.Investigation {
	var inv incident.Investigation
	for _, c := range codes {
		inv.Findings = append(inv.Findings, cryptoFinding(c, "networking.istio.io/v1", "Gateway", "edge", "istio-ingress"))
	}
	return inv
}

func jsonOps(t *testing.T, a planner.Action) []map[string]any {
	t.Helper()
	var ops []map[string]any
	if err := json.Unmarshal([]byte(a.Manifest), &ops); err != nil {
		t.Fatal(err)
	}
	return ops
}

func TestIstioGatewayPlans(t *testing.T) {
	gw := istioGW(
		istioSrv(80, "http", nil),
		istioSrv(443, "https", map[string]any{"mode": "SIMPLE", "credentialName": "edge-tls"}),
		istioSrv(8443, "", map[string]any{"mode": "MUTUAL", "minProtocolVersion": "TLSV1_3", "ecdhCurves": []any{"P-256"}}),
	)
	out, err := FromCrypto(context.Background(), istioDynamic(t, gw, ""), istioFindings("Crypto.IstioGatewayTLS12", "Crypto.IstioGatewayClassicalKeyExchange"))
	if err != nil {
		t.Fatal(err)
	}
	plans := ActionablePlans(out)
	if len(plans) != 2 {
		t.Fatalf("want two plans, got %+v", out)
	}
	minPlan, kexPlan := *plans[0].Plan, *plans[1].Plan
	ops := jsonOps(t, minPlan.Actions[0])
	if len(ops) != 3 || ops[0]["path"] != "/spec/servers/1/port/number" || ops[0]["value"] != float64(443) ||
		ops[1]["value"] != "SIMPLE" || ops[2]["path"] != "/spec/servers/1/tls/minProtocolVersion" || ops[2]["value"] != "TLSV1_3" {
		t.Fatalf("TLS 1.3 ops (only the 443 server needs it): %v", ops)
	}
	if !strings.Contains(minPlan.Actions[0].Diff, "(default TLSV1_2) → TLSV1_3") {
		t.Errorf("diff: %s", minPlan.Actions[0].Diff)
	}
	kex := jsonOps(t, kexPlan.Actions[0])
	if len(kex) != 6 || kex[2]["path"] != "/spec/servers/1/tls/ecdhCurves" || kex[5]["path"] != "/spec/servers/2/tls/ecdhCurves" {
		t.Fatalf("curve ops: %v", kex)
	}
	if got := kex[5]["value"].([]any); len(got) != 2 || got[0] != cryptoaudit.HybridGroup || got[1] != "P-256" {
		t.Errorf("existing curves must stay as fallbacks: %v", got)
	}
	if !strings.Contains(kexPlan.Actions[0].Diff, "(proxy default) → X25519MLKEM768,X25519,P-256") {
		t.Errorf("diff: %s", kexPlan.Actions[0].Diff)
	}
	for _, p := range plans {
		if r := safety.EvaluatePlan(*p.Plan); r.Denied {
			t.Errorf("%s denied by safety: %s", p.Title, r.Message)
		}
	}
}

func TestIstioGatewayPlanMeshDefaults(t *testing.T) {
	gw := istioGW(istioSrv(443, "https", map[string]any{"mode": "SIMPLE"}))
	dyn := istioDynamic(t, gw, "tlsDefaults:\n  minProtocolVersion: TLSV1_2\n  ecdhCurves: [X25519]\n")
	out, _ := FromCrypto(context.Background(), dyn, istioFindings("Crypto.IstioGatewayLegacyTLS", "Crypto.IstioGatewayClassicalKeyExchange"))
	plans := ActionablePlans(out)
	if len(plans) != 2 {
		t.Fatalf("want two plans, got %+v", out)
	}
	if d := plans[0].Plan.Actions[0].Diff; !strings.Contains(d, "(mesh default TLSV1_2) → TLSV1_3") {
		t.Errorf("min diff: %s", d)
	}
	if d := plans[1].Plan.Actions[0].Diff; !strings.Contains(d, "(mesh default X25519) → X25519MLKEM768,X25519") {
		t.Errorf("curves diff: %s", d)
	}
}

func TestIstioGatewayPlanGuidance(t *testing.T) {
	done := istioGW(istioSrv(443, "https", map[string]any{"mode": "SIMPLE", "minProtocolVersion": "TLSV1_3", "ecdhCurves": []any{"X25519MLKEM768", "X25519"}}))
	out, _ := FromCrypto(context.Background(), istioDynamic(t, done, ""), istioFindings("Crypto.IstioGatewayTLS12", "Crypto.IstioGatewayClassicalKeyExchange"))
	if len(ActionablePlans(out)) != 0 {
		t.Errorf("already fixed since the scan: want no plan, got %+v", out)
	}

	unpinned := istioGW(map[string]any{"hosts": []any{"*"}, "tls": map[string]any{"mode": "SIMPLE"}})
	out, _ = FromCrypto(context.Background(), istioDynamic(t, unpinned, ""), istioFindings("Crypto.IstioGatewayTLS12"))
	if len(ActionablePlans(out)) != 0 {
		t.Errorf("a server without a port cannot be pinned: %+v", out)
	}

	out, _ = FromCrypto(context.Background(), istioDynamic(t, nil, ""), istioFindings("Crypto.IstioGatewayTLS12"))
	if len(out) != 1 || out[0].Plan != nil || !strings.Contains(out[0].Summary, "Could not read Istio Gateway") {
		t.Errorf("missing Gateway: %+v", out)
	}
	out, _ = FromCrypto(context.Background(), nil, istioFindings("Crypto.IstioGatewayTLS12"))
	if len(out) != 1 || out[0].Plan != nil {
		t.Errorf("no dynamic client: %+v", out)
	}
	beta := istioFindings("Crypto.IstioGatewayTLS12")
	beta.Findings[0].Evidence[0].Resource.APIVersion = "networking.istio.io"
	out, _ = FromCrypto(context.Background(), istioDynamic(t, nil, ""), beta)
	if len(out) != 1 || out[0].Plan != nil {
		t.Errorf("unparseable apiVersion: %+v", out)
	}
	dyn := istioDynamic(t, istioGW(istioSrv(443, "https", map[string]any{"mode": "SIMPLE"})), "tlsDefaults: [not, a, map]")
	out, _ = FromCrypto(context.Background(), dyn, istioFindings("Crypto.IstioGatewayTLS12"))
	if len(out) != 1 || out[0].Plan != nil {
		t.Errorf("bad mesh config: %+v", out)
	}

	out, _ = FromCrypto(context.Background(), nil, istioFindings("Crypto.IstioGatewayKeyExchangeMeshOnly", "Crypto.IstioGatewayKeyExchangeUnknown"))
	if len(out) != 2 || !strings.Contains(out[0].Summary, "meshConfig.tlsDefaults.ecdhCurves") || !strings.Contains(out[1].Summary, "1.32") {
		t.Errorf("guidance: %+v", out)
	}
}
