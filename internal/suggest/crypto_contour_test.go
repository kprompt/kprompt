package suggest

import (
	"context"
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

func contourProxy(name string, tls map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "projectcontour.io/v1", "kind": "HTTPProxy",
		"metadata": map[string]any{"name": name, "namespace": "web"},
		"spec":     map[string]any{"virtualhost": map[string]any{"fqdn": name + ".example.com", "tls": tls}},
	}}
}

func contourDynamic(t *testing.T, objs ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cryptoaudit.ContourHTTPProxyGVR: "HTTPProxyList",
	})
	for _, o := range objs {
		if err := dyn.Tracker().Create(cryptoaudit.ContourHTTPProxyGVR, o, "web"); err != nil {
			t.Fatal(err)
		}
	}
	return dyn
}

func contourFindings(name string, codes ...string) incident.Investigation {
	var inv incident.Investigation
	for _, c := range codes {
		inv.Findings = append(inv.Findings, cryptoFinding(c, "projectcontour.io/v1", "HTTPProxy", name, "web"))
	}
	return inv
}

func TestContourPlan(t *testing.T) {
	dyn := contourDynamic(t, contourProxy("shop", map[string]any{"secretName": "shop-tls", "minimumProtocolVersion": "1.2"}))
	out, err := FromCrypto(context.Background(), dyn, contourFindings("shop", "Crypto.ContourTLS12"))
	if err != nil {
		t.Fatal(err)
	}
	plans := ActionablePlans(out)
	if len(plans) != 1 {
		t.Fatalf("want one TLS 1.3 plan, got %+v", out)
	}
	a := plans[0].Plan.Actions[0]
	if a.Manifest != `{"spec":{"virtualhost":{"tls":{"minimumProtocolVersion":"1.3"}}}}` {
		t.Fatalf("manifest: %s", a.Manifest)
	}
	for _, want := range []string{"1.2 → 1.3", "shop.example.com", "higher of this value", "-tls1_2 should fail"} {
		if !strings.Contains(a.Diff, want) {
			t.Fatalf("diff misses %q:\n%s", want, a.Diff)
		}
	}
	if !strings.Contains(plans[0].Summary, "Helm values or Git") || FormatPromptHint(plans[0]) != "" {
		t.Fatalf("summary / hint: %+v", plans[0])
	}
	if r := safety.EvaluatePlan(*plans[0].Plan); r.Denied || r.Risk != safety.RiskHigh {
		t.Fatalf("safety: %+v", r)
	}
}

func TestContourPlanSkipsAndGuidance(t *testing.T) {
	dyn := contourDynamic(t,
		contourProxy("done", map[string]any{"secretName": "t", "minimumProtocolVersion": "1.3"}),
		contourProxy("tcp", map[string]any{"passthrough": true}),
		contourProxy("capped", map[string]any{"secretName": "t", "maximumProtocolVersion": "1.2"}),
	)
	for _, name := range []string{"done", "tcp"} {
		if out, _ := FromCrypto(context.Background(), dyn, contourFindings(name, "Crypto.ContourTLS12")); len(out) != 0 {
			t.Fatalf("%s: want nothing, got %+v", name, out)
		}
	}
	out, _ := FromCrypto(context.Background(), dyn, contourFindings("capped", "Crypto.ContourTLS12"))
	if len(out) != 1 || out[0].Plan != nil || !strings.Contains(out[0].Summary, "reject the whole HTTPProxy") {
		t.Fatalf("max 1.2: a 1.3 minimum would invalidate the HTTPProxy; want guidance, got %+v", out)
	}
	out, _ = FromCrypto(context.Background(), dyn, contourFindings("gone", "Crypto.ContourTLS12"))
	if len(out) != 1 || out[0].Plan != nil || !strings.Contains(out[0].Summary, "not found") {
		t.Fatalf("deleted HTTPProxy: %+v", out)
	}
	inv := contourFindings("capped", "Crypto.ContourMaxTLS12")
	inv.Findings = append(inv.Findings, incident.Finding{Code: "Crypto.ContourKeyExchangeUpgrade"}, incident.Finding{Code: "Crypto.ContourKeyExchangeUnknown"})
	out, _ = FromCrypto(context.Background(), nil, inv)
	if len(out) != 3 || len(ActionablePlans(out)) != 0 {
		t.Fatalf("maxVersion/upgrade/unknown: guidance only, got %+v", out)
	}
}
