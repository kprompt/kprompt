package safety

import (
	"strings"
	"testing"
)

func tlsOptionPlan(name, patch string) Result {
	return EvaluatePlan(mergePatchPlan("traefik.io/v1alpha1", "TLSOption", name, "traefik", patch))
}

func TestTraefikTLSOptionAllowed(t *testing.T) {
	minV := tlsOptionPlan("default", `{"spec":{"minVersion":"VersionTLS13"}}`)
	if minV.Denied || minV.Risk != RiskHigh || !strings.Contains(minV.Message, "TLS 1.2") {
		t.Fatalf("minVersion patch: %+v", minV)
	}
	curves := tlsOptionPlan("default", `{"spec":{"curvePreferences":["X25519MLKEM768","CurveP256","secp384r1"]}}`)
	if curves.Denied || curves.Risk != RiskMedium || !strings.Contains(curves.Message, "classical") {
		t.Fatalf("curvePreferences patch: %+v", curves)
	}
}

func TestTraefikTLSOptionDenied(t *testing.T) {
	cases := map[string]string{
		"tls 1.2 minimum":        `{"spec":{"minVersion":"VersionTLS12"}}`,
		"envoy spelling":         `{"spec":{"minVersion":"1.3"}}`,
		"max version":            `{"spec":{"maxVersion":"VersionTLS12"}}`,
		"cipher suites":          `{"spec":{"cipherSuites":["TLS_RSA_WITH_RC4_128_SHA"]}}`,
		"client auth":            `{"spec":{"clientAuth":{"clientAuthType":"NoClientCert"}}}`,
		"sni strict":             `{"spec":{"sniStrict":false}}`,
		"remove min":             `{"spec":{"minVersion":null}}`,
		"remove curves":          `{"spec":{"curvePreferences":null}}`,
		"hybrid only":            `{"spec":{"curvePreferences":["X25519MLKEM768"]}}`,
		"pq only":                `{"spec":{"curvePreferences":["X25519MLKEM768","MLKEM1024"]}}`,
		"hybrid not first":       `{"spec":{"curvePreferences":["X25519","X25519MLKEM768"]}}`,
		"envoy curve name":       `{"spec":{"curvePreferences":["X25519MLKEM768","P-256"]}}`,
		"classical only":         `{"spec":{"curvePreferences":["X25519","CurveP256"]}}`,
		"not a list":             `{"spec":{"curvePreferences":"X25519MLKEM768,X25519"}}`,
		"envoy field on traefik": `{"spec":{"tls":{"minVersion":"1.3"}}}`,
	}
	for name, patch := range cases {
		if r := tlsOptionPlan("default", patch); !r.Denied {
			t.Errorf("%s: want denied, got %+v", name, r)
		}
	}
	if r := EvaluatePlan(mergePatchPlan("traefik.containo.us/v1alpha1", "TLSOption", "default", "traefik", `{"spec":{"minVersion":"VersionTLS13"}}`)); !r.Denied {
		t.Errorf("legacy traefik.containo.us group is not allowlisted: %+v", r)
	}
	if r := EvaluatePlan(mergePatchPlan("traefik.io/v1alpha1", "TLSOption", "default", "", `{"spec":{"minVersion":"VersionTLS13"}}`)); !r.Denied {
		t.Errorf("no namespace: %+v", r)
	}
	if r := EvaluatePlan(withCreate(mergePatchPlan("traefik.io/v1alpha1", "TLSOption", "default", "traefik", `{"spec":{"minVersion":"VersionTLS13"}}`),
		`{"apiVersion":"traefik.io/v1alpha1","kind":"TLSOption","metadata":{"name":"default","namespace":"traefik"},"spec":{"minVersion":"VersionTLS13"}}`)); !r.Denied {
		t.Errorf("a TLSOption may not be created: %+v", r)
	}
}
