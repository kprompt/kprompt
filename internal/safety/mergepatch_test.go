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

func ctpPlan(patch, create string) planner.ExecutionPlan {
	p := mergePatchPlan("gateway.envoyproxy.io/v1alpha1", "ClientTrafficPolicy", "kprompt-tls-web", "prod", patch)
	p.Actions[0].Create = create
	return p
}

const ctpCreateOK = `{"apiVersion":"gateway.envoyproxy.io/v1alpha1","kind":"ClientTrafficPolicy",
 "metadata":{"name":"kprompt-tls-web","namespace":"prod"},
 "spec":{"targetRefs":[{"group":"gateway.networking.k8s.io","kind":"Gateway","name":"web"}],"tls":{"minVersion":"1.3"}}}`

func TestClientTrafficPolicyAllowed(t *testing.T) {
	min := EvaluatePlan(ctpPlan(`{"spec":{"tls":{"minVersion":"1.3"}}}`, ctpCreateOK))
	if min.Denied || min.Risk != RiskHigh || !strings.Contains(min.Message, "TLS 1.2") {
		t.Fatalf("TLS 1.3 minimum: %+v", min)
	}
	kex := EvaluatePlan(ctpPlan(`{"spec":{"tls":{"ecdhCurves":["X25519MLKEM768","X25519","P-256"]}}}`, ""))
	if kex.Denied || kex.Risk != RiskMedium {
		t.Fatalf("hybrid curves: %+v", kex)
	}
}

func TestClientTrafficPolicyDenied(t *testing.T) {
	cases := map[string]planner.ExecutionPlan{
		"tls 1.2 minimum":     ctpPlan(`{"spec":{"tls":{"minVersion":"1.2"}}}`, ""),
		"hybrid not first":    ctpPlan(`{"spec":{"tls":{"ecdhCurves":["X25519","X25519MLKEM768"]}}}`, ""),
		"no classical":        ctpPlan(`{"spec":{"tls":{"ecdhCurves":["X25519MLKEM768"]}}}`, ""),
		"unknown group":       ctpPlan(`{"spec":{"tls":{"ecdhCurves":["X25519MLKEM768","P-224"]}}}`, ""),
		"curves not a list":   ctpPlan(`{"spec":{"tls":{"ecdhCurves":"X25519MLKEM768,X25519"}}}`, ""),
		"other tls field":     ctpPlan(`{"spec":{"tls":{"ciphers":["RC4"]}}}`, ""),
		"retarget via patch":  ctpPlan(`{"spec":{"targetRefs":[{"kind":"Gateway","name":"other"}]}}`, ""),
		"create other name":   ctpPlan(`{"spec":{"tls":{"minVersion":"1.3"}}}`, strings.Replace(ctpCreateOK, `"name":"kprompt-tls-web"`, `"name":"x"`, 1)),
		"create section":      ctpPlan(`{"spec":{"tls":{"minVersion":"1.3"}}}`, strings.Replace(ctpCreateOK, `"name":"web"}`, `"name":"web","sectionName":"https"}`, 1)),
		"create two targets":  ctpPlan(`{"spec":{"tls":{"minVersion":"1.3"}}}`, strings.Replace(ctpCreateOK, `"name":"web"}]`, `"name":"web"},{"group":"gateway.networking.k8s.io","kind":"Gateway","name":"api"}]`, 1)),
		"create extra spec":   ctpPlan(`{"spec":{"tls":{"minVersion":"1.3"}}}`, strings.Replace(ctpCreateOK, `"tls":{`, `"timeout":{"http":{"requestReceivedTimeout":"1s"}},"tls":{`, 1)),
		"create bad tls":      ctpPlan(`{"spec":{"tls":{"minVersion":"1.3"}}}`, strings.Replace(ctpCreateOK, `"minVersion":"1.3"`, `"minVersion":"1.0"`, 1)),
		"create labels":       ctpPlan(`{"spec":{"tls":{"minVersion":"1.3"}}}`, strings.Replace(ctpCreateOK, `"namespace":"prod"}`, `"namespace":"prod","labels":{"a":"b"}}`, 1)),
		"create on cert kind": withCreate(mergePatchPlan("cert-manager.io/v1", "Certificate", "api", "prod", `{"spec":{"duration":"2160h"}}`), ctpCreateOK),
	}
	for name, plan := range cases {
		if r := EvaluatePlan(plan); !r.Denied {
			t.Errorf("%s: want denied, got %+v", name, r)
		}
	}
}

func withCreate(p planner.ExecutionPlan, create string) planner.ExecutionPlan {
	p.Actions[0].Create = create
	return p
}
