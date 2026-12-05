package safety

import (
	"strings"
	"testing"

	"github.com/kprompt/kprompt/internal/intent"
	"github.com/kprompt/kprompt/internal/planner"
)

func mergePatchPlan(apiVersion, kind, name, ns, patch string) planner.ExecutionPlan {
	return planner.ExecutionPlan{
		Intent: intent.Intent{Kind: intent.KindPatch},
		Actions: []planner.Action{{
			Op: planner.OpMergePatch, Backend: "cryptoaudit", Manifest: patch,
			Object: planner.ObjectRef{APIVersion: apiVersion, Kind: kind, Name: name, Namespace: ns},
		}},
		RequiresApproval: true,
	}
}

func TestMergePatchAllowed(t *testing.T) {
	cert := EvaluatePlan(mergePatchPlan("cert-manager.io/v1", "Certificate", "api", "prod",
		`{"spec":{"duration":"2160h0m0s","renewBefore":"720h0m0s","privateKey":{"rotationPolicy":"Always"}}}`))
	if cert.Denied || cert.Risk != RiskMedium {
		t.Fatalf("certificate patch: %+v", cert)
	}
	pa := EvaluatePlan(mergePatchPlan("security.istio.io/v1", "PeerAuthentication", "default", "payments", `{"spec":{"mtls":{"mode":"STRICT"}}}`))
	if pa.Denied || pa.Risk != RiskHigh || !strings.Contains(pa.Message, "sidecar") {
		t.Fatalf("STRICT patch: %+v", pa)
	}
}

func TestMergePatchDenied(t *testing.T) {
	cases := map[string]planner.ExecutionPlan{
		"other field":        mergePatchPlan("cert-manager.io/v1", "Certificate", "api", "prod", `{"spec":{"issuerRef":{"name":"evil"}}}`),
		"removal":            mergePatchPlan("cert-manager.io/v1", "Certificate", "api", "prod", `{"spec":{"duration":null}}`),
		"permissive":         mergePatchPlan("security.istio.io/v1", "PeerAuthentication", "default", "payments", `{"spec":{"mtls":{"mode":"PERMISSIVE"}}}`),
		"rotation never":     mergePatchPlan("cert-manager.io/v1", "Certificate", "api", "prod", `{"spec":{"privateKey":{"rotationPolicy":"Never"}}}`),
		"tiny duration":      mergePatchPlan("cert-manager.io/v1", "Certificate", "api", "prod", `{"spec":{"duration":"5m"}}`),
		"renew past expiry":  mergePatchPlan("cert-manager.io/v1", "Certificate", "api", "prod", `{"spec":{"duration":"720h","renewBefore":"720h"}}`),
		"unknown kind":       mergePatchPlan("v1", "Secret", "tls", "prod", `{"data":{"tls.key":"eA=="}}`),
		"no namespace":       mergePatchPlan("cert-manager.io/v1", "Certificate", "api", "", `{"spec":{"duration":"2160h"}}`),
		"unscoped name":      mergePatchPlan("cert-manager.io/v1", "Certificate", "all", "prod", `{"spec":{"duration":"2160h"}}`),
		"not json":           mergePatchPlan("cert-manager.io/v1", "Certificate", "api", "prod", `duration: 2160h`),
		"metadata via patch": mergePatchPlan("cert-manager.io/v1", "Certificate", "api", "prod", `{"metadata":{"finalizers":"x"}}`),
	}
	for name, plan := range cases {
		if r := EvaluatePlan(plan); !r.Denied {
			t.Errorf("%s: want denied, got %+v", name, r)
		}
	}
}
