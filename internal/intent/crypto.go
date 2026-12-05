package intent

import (
	"regexp"
	"strings"
)

var (
	cryptoPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bcrypto(?:graphy|graphic)?\s+(?:audit|inventory|scan|check|readiness|posture|report)\b`),
		regexp.MustCompile(`(?i)\b(?:audit|inventory|scan|check)\b.*\bcrypto(?:graphy|graphic)?\b`),
		regexp.MustCompile(`(?i)\bpost[-\s]?quantum\b`),
		regexp.MustCompile(`(?i)\bpqc\b`),
		regexp.MustCompile(`(?i)\bquantum[-\s]?(?:safe|ready|readiness|resistant)\b`),
		regexp.MustCompile(`(?i)\bml[-\s]?kem\b`),
		regexp.MustCompile(`(?i)\btls\s+(?:audit|inventory|scan|versions?|posture|report)\b`),
		regexp.MustCompile(`(?i)\b(?:which|what)\s+tls\b`),
		regexp.MustCompile(`(?i)\bcert(?:ificate)?s?\s+(?:audit|inventory|expiry|expiration)\b`),
		regexp.MustCompile(`(?i)\b(?:expiring|expired)\s+(?:tls\s+)?cert(?:ificate)?s\b`),
		regexp.MustCompile(`(?i)\bcrypto[-\s]?agility\b`),
	}
	clusterCryptoPattern = regexp.MustCompile(`(?i)\bcluster\b`)
	// cryptoNamespaceAfter catches "namespace payments"; cryptoNamespaceBefore catches "payments namespace".
	cryptoNamespaceAfter  = regexp.MustCompile(`(?i)\bnamespace\s+([a-z0-9][a-z0-9-]*)\b`)
	cryptoNamespaceBefore = regexp.MustCompile(`(?i)\b([a-z0-9][a-z0-9-]*)\s+namespace\b`)
	cryptoScopeFillers    = map[string]bool{"in": true, "the": true, "a": true, "each": true, "every": true, "this": true, "that": true, "my": true, "our": true, "for": true, "of": true, "per": true}
)

// cryptoNamespaceFromPrompt returns a namespace named as "namespace X" or "X namespace".
func cryptoNamespaceFromPrompt(prompt string) string {
	for _, re := range []*regexp.Regexp{cryptoNamespaceAfter, cryptoNamespaceBefore} {
		for _, m := range re.FindAllStringSubmatch(prompt, -1) {
			if ns := strings.ToLower(m[1]); !cryptoScopeFillers[ns] {
				return ns
			}
		}
	}
	return ""
}

// LooksLikeCryptoPrompt detects cryptography inventory asks (CR-003): TLS versions,
// key exchange, certificate keys and expiry, post-quantum readiness.
func LooksLikeCryptoPrompt(prompt string) bool {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return false
	}
	for _, re := range cryptoPatterns {
		if re.MatchString(prompt) {
			return true
		}
	}
	return false
}

// NormalizeCrypto maps crypto inventory prompts onto KindCrypto.
// It runs after NormalizeAudit / NormalizeScore so "crypto audit" wins over the
// generic workload hygiene audit.
func NormalizeCrypto(in Intent, prompt string) Intent {
	if !LooksLikeCryptoPrompt(prompt) {
		return in
	}
	switch in.Kind {
	case KindGet, KindExplain, KindDescribe, KindUnknown, KindOptimize, KindAudit, KindScore, KindSearch, KindCrypto:
		in.Kind = KindCrypto
	default:
		return in
	}
	in.Target.Name = ""
	if strings.TrimSpace(in.Target.Kind) == "" || in.Target.Kind == "Namespace" || in.Target.Kind == "Cluster" {
		in.Target.Kind = "Namespace"
	}
	if in.Params == nil {
		in.Params = map[string]any{}
	}
	if clusterCryptoPattern.MatchString(prompt) {
		in.Params["scope"] = "cluster"
	}
	return in
}

// ApplyCryptoScope picks the scan scope. Crypto inventory is cluster-wide by
// default (API server and kubeconfig checks only run cluster-wide). A namespace
// wins when the CLI forced -n, the prompt names one, or the model extracted a
// namespace other than the configured default.
func ApplyCryptoScope(in Intent, prompt string, prefs ScopePrefs) Intent {
	if in.Kind != KindCrypto {
		return in
	}
	if prefs.ForceNamespace {
		return in
	}
	ns, _ := ParseScopePhrases(prompt)
	if ns == "" {
		ns = cryptoNamespaceFromPrompt(prompt)
	}
	if ns == "" {
		if cur := strings.TrimSpace(in.Target.Namespace); cur != "" && cur != strings.TrimSpace(prefs.DefaultNamespace) {
			if s, _ := in.StringParam("scope"); s != "cluster" {
				ns = cur
			}
		}
	}
	if in.Params == nil {
		in.Params = map[string]any{}
	}
	if ns != "" {
		in.Target.Namespace = ns
		delete(in.Params, "scope")
		return in
	}
	in.Target.Namespace = ""
	in.Params["scope"] = "cluster"
	return in
}
