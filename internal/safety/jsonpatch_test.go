package safety

import (
	"strings"
	"testing"

	"github.com/kprompt/kprompt/internal/intent"
	"github.com/kprompt/kprompt/internal/planner"
)

func istioGatewayPlan(patch string) planner.ExecutionPlan {
	return planner.ExecutionPlan{
		Intent: intent.Intent{Kind: intent.KindPatch},
		Actions: []planner.Action{{
			Op: planner.OpJSONPatch, Backend: "cryptoaudit", Manifest: patch,
			Object: planner.ObjectRef{APIVersion: "networking.istio.io/v1", Kind: "Gateway", Name: "edge", Namespace: "istio-ingress"},
		}},
		RequiresApproval: true,
	}
}

const pin0 = `{"op":"test","path":"/spec/servers/0/port/number","value":443},{"op":"test","path":"/spec/servers/0/tls/mode","value":"SIMPLE"}`

func TestIstioGatewayJSONPatchAllowed(t *testing.T) {
	min := EvaluatePlan(istioGatewayPlan(`[` + pin0 + `,{"op":"add","path":"/spec/servers/0/tls/minProtocolVersion","value":"TLSV1_3"}]`))
	if min.Denied || min.Risk != RiskHigh || !strings.Contains(min.Message, "TLS 1.2") {
		t.Fatalf("TLS 1.3 minimum: %+v", min)
	}
	kex := EvaluatePlan(istioGatewayPlan(`[` + pin0 + `,{"op":"replace","path":"/spec/servers/0/tls/ecdhCurves","value":["X25519MLKEM768","X25519"]}]`))
	if kex.Denied || kex.Risk != RiskMedium {
		t.Fatalf("hybrid curves: %+v", kex)
	}
}

func TestIstioGatewayJSONPatchDenied(t *testing.T) {
	add := func(path, value string) string {
		return `{"op":"add","path":"` + path + `","value":` + value + `}`
	}
	min3 := add("/spec/servers/0/tls/minProtocolVersion", `"TLSV1_3"`)
	cases := map[string]planner.ExecutionPlan{
		"not a list":         istioGatewayPlan(`{"spec":{}}`),
		"empty":              istioGatewayPlan(`[]`),
		"only tests":         istioGatewayPlan(`[` + pin0 + `]`),
		"unpinned":           istioGatewayPlan(`[` + min3 + `]`),
		"pinned by port":     istioGatewayPlan(`[{"op":"test","path":"/spec/servers/0/port/number","value":443},` + min3 + `]`),
		"pin after change":   istioGatewayPlan(`[` + min3 + `,` + pin0 + `]`),
		"pin other item":     istioGatewayPlan(`[` + pin0 + `,` + add("/spec/servers/1/tls/minProtocolVersion", `"TLSV1_3"`) + `]`),
		"tls 1.2":            istioGatewayPlan(`[` + pin0 + `,` + add("/spec/servers/0/tls/minProtocolVersion", `"TLSV1_2"`) + `]`),
		"curves no hybrid":   istioGatewayPlan(`[` + pin0 + `,` + add("/spec/servers/0/tls/ecdhCurves", `["X25519"]`) + `]`),
		"cipher suites":      istioGatewayPlan(`[` + pin0 + `,` + add("/spec/servers/0/tls/cipherSuites", `["RC4"]`) + `]`),
		"tls mode change":    istioGatewayPlan(`[` + pin0 + `,` + add("/spec/servers/0/tls/mode", `"PASSTHROUGH"`) + `]`),
		"remove":             istioGatewayPlan(`[` + pin0 + `,{"op":"remove","path":"/spec/servers/0/tls/minProtocolVersion"}]`),
		"move":               istioGatewayPlan(`[` + pin0 + `,{"op":"move","from":"/spec/servers/1","path":"/spec/servers/0"}]`),
		"whole server":       istioGatewayPlan(`[` + pin0 + `,` + add("/spec/servers/0", `{}`) + `]`),
		"append server":      istioGatewayPlan(`[` + pin0 + `,` + add("/spec/servers/-/tls/minProtocolVersion", `"TLSV1_3"`) + `]`),
		"selector":           istioGatewayPlan(`[` + pin0 + `,` + add("/spec/selector/istio", `"x"`) + `]`),
		"test other field":   istioGatewayPlan(`[{"op":"test","path":"/spec/servers/0/hosts","value":["*"]},` + min3 + `]`),
		"test without value": istioGatewayPlan(`[{"op":"test","path":"/spec/servers/0/port/number"},{"op":"test","path":"/spec/servers/0/tls/mode","value":"SIMPLE"},` + min3 + `]`),
	}
	other := istioGatewayPlan(`[` + pin0 + `,` + min3 + `]`)
	other.Actions[0].Object.APIVersion = "gateway.networking.k8s.io/v1"
	cases["gateway api kind"] = other
	unnamed := istioGatewayPlan(`[` + pin0 + `,` + min3 + `]`)
	unnamed.Actions[0].Object.Name = "*"
	cases["unscoped name"] = unnamed
	create := istioGatewayPlan(`[` + pin0 + `,` + min3 + `]`)
	create.Actions[0].Create = `{"apiVersion":"networking.istio.io/v1"}`
	cases["create"] = create
	for name, plan := range cases {
		if r := EvaluatePlan(plan); !r.Denied {
			t.Errorf("%s: want denied, got %+v", name, r)
		}
	}
}
