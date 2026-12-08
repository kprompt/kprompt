package safety

import (
	"strings"
	"testing"
)

func httpProxyPlan(patch string) Result {
	return EvaluatePlan(mergePatchPlan("projectcontour.io/v1", "HTTPProxy", "shop", "web", patch))
}

func TestContourHTTPProxyAllowed(t *testing.T) {
	r := httpProxyPlan(`{"spec":{"virtualhost":{"tls":{"minimumProtocolVersion":"1.3"}}}}`)
	if r.Denied || r.Risk != RiskHigh || !strings.Contains(r.Message, "TLS 1.2") {
		t.Fatalf("minimumProtocolVersion patch: %+v", r)
	}
}

func TestContourHTTPProxyDenied(t *testing.T) {
	cases := map[string]string{
		"tls 1.2 minimum":   `{"spec":{"virtualhost":{"tls":{"minimumProtocolVersion":"1.2"}}}}`,
		"go spelling":       `{"spec":{"virtualhost":{"tls":{"minimumProtocolVersion":"VersionTLS13"}}}}`,
		"maximum":           `{"spec":{"virtualhost":{"tls":{"maximumProtocolVersion":"1.3"}}}}`,
		"secret":            `{"spec":{"virtualhost":{"tls":{"secretName":"other"}}}}`,
		"passthrough":       `{"spec":{"virtualhost":{"tls":{"passthrough":true}}}}`,
		"client validation": `{"spec":{"virtualhost":{"tls":{"clientValidation":null}}}}`,
		"remove minimum":    `{"spec":{"virtualhost":{"tls":{"minimumProtocolVersion":null}}}}`,
		"remove tls":        `{"spec":{"virtualhost":{"tls":null}}}`,
		"fqdn":              `{"spec":{"virtualhost":{"fqdn":"evil.example.com"}}}`,
		"routes":            `{"spec":{"routes":[]}}`,
		"number":            `{"spec":{"virtualhost":{"tls":{"minimumProtocolVersion":1.3}}}}`,
	}
	for name, patch := range cases {
		if r := httpProxyPlan(patch); !r.Denied {
			t.Errorf("%s: want denied, got %+v", name, r)
		}
	}
	if r := EvaluatePlan(mergePatchPlan("projectcontour.io/v1", "HTTPProxy", "shop", "", `{"spec":{"virtualhost":{"tls":{"minimumProtocolVersion":"1.3"}}}}`)); !r.Denied {
		t.Errorf("no namespace: %+v", r)
	}
	if r := EvaluatePlan(withCreate(mergePatchPlan("projectcontour.io/v1", "HTTPProxy", "shop", "web", `{"spec":{"virtualhost":{"tls":{"minimumProtocolVersion":"1.3"}}}}`),
		`{"apiVersion":"projectcontour.io/v1","kind":"HTTPProxy","metadata":{"name":"shop","namespace":"web"},"spec":{}}`)); !r.Denied {
		t.Errorf("an HTTPProxy may not be created: %+v", r)
	}
}
