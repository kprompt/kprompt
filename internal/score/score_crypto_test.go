package score

import (
	"context"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/kprompt/kprompt/internal/incident"
	"github.com/kprompt/kprompt/internal/optimize"
)

func scaffoldNoProm(ns string) optimize.Report {
	opt := optimize.BuildScaffold(optimize.Request{Namespace: ns})
	optimize.ApplyIdle(&opt, optimize.IdleResult{Skipped: true, SkipReason: "Prometheus not configured"})
	return opt
}

func cryptoFinding(code, sev, kind, name string) incident.Finding {
	return incident.Finding{
		Code: code, Severity: sev, Title: code, Namespace: "shop",
		Evidence: []incident.EvidenceRef{{Resource: &incident.ResourceRef{Kind: kind, Name: name, Namespace: "shop"}}},
	}
}

func TestSecurityIncludesCryptoFindings(t *testing.T) {
	aud := incident.NewInvestigation("score", "shop")
	aud.Findings = []incident.Finding{cryptoFinding("Audit.Privileged", incident.SeverityHigh, "Deployment", "bad")}

	crypto := incident.NewInvestigation("score", "shop")
	crypto.Findings = []incident.Finding{
		cryptoFinding("Crypto.CertExpiringSoon", incident.SeverityHigh, "Secret", "edge-tls"),
		cryptoFinding("Crypto.ContourTLS12", incident.SeverityLow, "HTTPProxy", "shop"),
		cryptoFinding("Crypto.Inventory", incident.SeverityInfo, "Cluster", "cluster"),
		cryptoFinding("Audit.NotCrypto", incident.SeverityCritical, "Pod", "x"), // wrong prefix: ignored
	}
	crypto.Degraded = []string{"cert-manager"}

	got := FromAllSignals(scaffoldNoProm("shop"), aud, &crypto, "shop")
	sec := dim(got, DimSecurity)
	if sec.Score == nil || *sec.Score != 100-12-6-1 {
		t.Fatalf("security=%v evidence=%+v", sec.Score, sec.Evidence)
	}
	if len(sec.Evidence) != 3 {
		t.Fatalf("want audit + 2 crypto evidence, got %+v", sec.Evidence)
	}
	var sources []string
	for _, e := range sec.Evidence {
		sources = append(sources, e.Source+":"+e.Code+":"+e.Resource)
	}
	want := "audit:Audit.Privileged:Deployment/bad,crypto:Crypto.CertExpiringSoon:Secret/edge-tls,crypto:Crypto.ContourTLS12:HTTPProxy/shop"
	if strings.Join(sources, ",") != want {
		t.Fatalf("evidence order = %v", sources)
	}
	if !strings.Contains(sec.Message, "2 crypto finding(s), -7") {
		t.Fatalf("message=%q", sec.Message)
	}
	found := false
	for _, d := range got.Degraded {
		if d == "crypto:cert-manager" {
			found = true
		}
	}
	if !found {
		t.Fatalf("crypto degraded not propagated: %v", got.Degraded)
	}
}

func TestCryptoDeductionIsCapped(t *testing.T) {
	crypto := incident.NewInvestigation("score", "shop")
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		crypto.Findings = append(crypto.Findings, cryptoFinding("Crypto.TLS12", incident.SeverityHigh, "Ingress", n))
	}
	crypto.Findings = append(crypto.Findings, cryptoFinding("Crypto.Weak", incident.SeverityLow, "Ingress", "f"))

	got := FromAllSignals(scaffoldNoProm("shop"), incident.NewInvestigation("score", "shop"), &crypto, "shop")
	sec := dim(got, DimSecurity)
	if sec.Score == nil || *sec.Score != 100-CryptoImpactCap {
		t.Fatalf("security=%v", sec.Score)
	}
	total := 0
	for _, e := range sec.Evidence {
		total += e.Impact
	}
	if total != CryptoImpactCap || len(sec.Evidence) != 6 {
		t.Fatalf("evidence total=%d n=%d: %+v", total, len(sec.Evidence), sec.Evidence)
	}
	if !strings.Contains(sec.Message, "6 crypto finding(s), -25 (capped at 25)") {
		t.Fatalf("message=%q", sec.Message)
	}
}

func TestSecurityWithoutCryptoUnchanged(t *testing.T) {
	aud := incident.NewInvestigation("score", "shop")
	aud.Findings = []incident.Finding{cryptoFinding("Audit.Privileged", incident.SeverityCritical, "Deployment", "bad")}
	got := FromSignals(scaffoldNoProm("shop"), aud, "shop")
	sec := dim(got, DimSecurity)
	if sec.Score == nil || *sec.Score != 75 {
		t.Fatalf("security=%v", sec.Score)
	}
	if !strings.HasSuffix(sec.Message, "crypto inventory not included") {
		t.Fatalf("message=%q", sec.Message)
	}

	empty := incident.NewInvestigation("score", "shop")
	got = FromAllSignals(scaffoldNoProm("shop"), aud, &empty, "shop")
	if sec := dim(got, DimSecurity); *sec.Score != 75 || !strings.HasSuffix(sec.Message, "no crypto findings") {
		t.Fatalf("empty crypto: %v %q", *sec.Score, sec.Message)
	}
}

func TestAnalyzerRunIncludesCrypto(t *testing.T) {
	got, err := (&Analyzer{Client: fake.NewSimpleClientset()}).Run(context.Background(), Request{
		Namespace: "shop",
		Prompt:    "score shop",
	})
	if err != nil {
		t.Fatal(err)
	}
	sec := dim(got, DimSecurity)
	if strings.Contains(sec.Message, "not included") {
		t.Fatalf("crypto inventory should run by default: %q", sec.Message)
	}
	crypto := false
	for _, d := range got.Degraded {
		if strings.HasPrefix(d, "crypto:") {
			crypto = true
		}
	}
	if !crypto {
		t.Fatalf("no dynamic client: expected crypto degraded entries, got %v", got.Degraded)
	}
}
