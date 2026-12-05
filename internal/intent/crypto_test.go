package intent

import "testing"

func TestLooksLikeCryptoPrompt(t *testing.T) {
	yes := []string{
		"crypto audit",
		"crypto audit payments namespace",
		"run a cryptography inventory of the cluster",
		"are we post-quantum ready?",
		"PQC readiness",
		"is the API server using ML-KEM",
		"which TLS versions do we use",
		"tls inventory for the cluster",
		"certificate expiry report",
		"show expiring certificates",
		"crypto agility check",
	}
	for _, p := range yes {
		if !LooksLikeCryptoPrompt(p) {
			t.Errorf("expected crypto prompt: %q", p)
		}
	}
	no := []string{
		"audit payments namespace",
		"security scan the cluster",
		"scale api to 3",
		"score my cluster",
		"list pods",
	}
	for _, p := range no {
		if LooksLikeCryptoPrompt(p) {
			t.Errorf("unexpected crypto prompt: %q", p)
		}
	}
}

func TestNormalizeCrypto(t *testing.T) {
	got := NormalizeCrypto(Intent{Kind: KindAudit, Target: Target{Name: "x"}}, "crypto audit")
	if got.Kind != KindCrypto || got.Target.Name != "" {
		t.Fatalf("audit seed should become crypto with no target name: %+v", got)
	}
	got = NormalizeCrypto(Intent{Kind: KindGet}, "post-quantum readiness of the cluster")
	if got.Kind != KindCrypto {
		t.Fatalf("got %s", got.Kind)
	}
	if s, _ := got.StringParam("scope"); s != "cluster" {
		t.Fatalf("cluster phrase should set scope: %+v", got.Params)
	}
	got = NormalizeCrypto(Intent{Kind: KindScale}, "crypto audit")
	if got.Kind != KindScale {
		t.Fatalf("mutating kinds must not be rewritten: %s", got.Kind)
	}
}

func TestNormalizeVerbPrefersCryptoOverAudit(t *testing.T) {
	if got := NormalizeVerb(Intent{Kind: KindUnknown}, "crypto audit payments namespace"); got.Kind != KindCrypto {
		t.Fatalf("crypto audit should normalize to crypto, got %s", got.Kind)
	}
	if got := NormalizeVerb(Intent{Kind: KindUnknown}, "audit payments namespace"); got.Kind != KindAudit {
		t.Fatalf("plain audit should stay audit, got %s", got.Kind)
	}
}

func TestApplyCryptoScope(t *testing.T) {
	in := Intent{Kind: KindCrypto, Target: Target{Namespace: "default"}}
	got := ApplyCryptoScope(in, "crypto audit", ScopePrefs{DefaultNamespace: "default"})
	if got.Target.Namespace != "" {
		t.Fatalf("default should be cluster-wide, got namespace %q", got.Target.Namespace)
	}
	if s, _ := got.StringParam("scope"); s != "cluster" {
		t.Fatalf("scope = %v", got.Params)
	}

	got = ApplyCryptoScope(Intent{Kind: KindCrypto, Target: Target{Namespace: "default"}}, "crypto audit payments namespace", ScopePrefs{})
	if got.Target.Namespace != "payments" {
		t.Fatalf("named namespace should win, got %q", got.Target.Namespace)
	}

	got = ApplyCryptoScope(Intent{Kind: KindCrypto, Target: Target{Namespace: "shop"}}, "crypto audit", ScopePrefs{ForceNamespace: true})
	if got.Target.Namespace != "shop" {
		t.Fatalf("-n should win, got %q", got.Target.Namespace)
	}

	got = ApplyCryptoScope(Intent{Kind: KindCrypto, Target: Target{Namespace: "shop"}}, "crypto audit", ScopePrefs{DefaultNamespace: "default"})
	if got.Target.Namespace != "shop" {
		t.Fatalf("model-extracted non-default namespace should win, got %q", got.Target.Namespace)
	}

	got = ApplyCryptoScope(Intent{Kind: KindCrypto}, "crypto audit in namespace billing", ScopePrefs{})
	if got.Target.Namespace != "billing" {
		t.Fatalf("'in namespace' phrase should win, got %q", got.Target.Namespace)
	}

	other := ApplyCryptoScope(Intent{Kind: KindAudit, Target: Target{Namespace: "x"}}, "crypto audit", ScopePrefs{})
	if other.Target.Namespace != "x" {
		t.Fatal("non-crypto intents must be untouched")
	}
}
