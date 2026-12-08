// Package cryptoaudit runs a read-only cryptography inventory for one cluster (CR-002).
//
// It reports which TLS versions, key exchanges, and certificate keys are in use
// (API server, kubeconfig, cert-manager, TLS Secrets, Ingress / Gateway API,
// Istio / Linkerd mTLS, etcd encryption at rest, Trivy Operator reports) as
// ADR-0014 Investigation findings. It never mutates and never prints key material:
// only public certificate data (tls.crt) is parsed.
//
// Scope is honest: it does not claim "quantum-safe". The actionable post-quantum
// step today is hybrid ML-KEM key exchange in TLS 1.3; certificate (signature)
// migration is reported as inventory only.
package cryptoaudit

import (
	"context"
	"crypto/tls"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/kprompt/kprompt/internal/incident"
)

// readFile is swappable in tests.
var readFile = os.ReadFile

const (
	// expirySoon is the window for "expiring soon" findings.
	expirySoon = 30 * 24 * time.Hour
	// longLivedClientCert flags kubeconfig client certs valid for more than a year.
	// 366 days leaves room for the kubeadm/kind one-year default plus clock-skew backdating.
	longLivedClientCert = 366 * 24 * time.Hour
	// longCertDuration flags cert-manager Certificates longer than the 90-day default.
	longCertDuration = 90 * 24 * time.Hour
)

// Request scopes a crypto scan to one namespace or the whole cluster.
type Request struct {
	Namespace string // empty = cluster-wide
	Prompt    string
	// Probe opts in to TLS handshakes against edge endpoints (Ingress TLS hosts,
	// Gateway HTTPS/TLS listeners, Istio Gateway TLS servers, LoadBalancer Services). Network side effects only.
	Probe bool
}

// Analyzer reads cluster objects and emits Investigation findings.
type Analyzer struct {
	Client  kubernetes.Interface
	Dynamic dynamic.Interface // optional: cert-manager and Gateway API checks degrade without it
	Config  *rest.Config      // optional: API server and kubeconfig checks degrade without it

	// ProbeAPIServer overrides the API server handshake (tests). Nil uses ProbeAPIServer(Config).
	ProbeAPIServer func(ctx context.Context) (TLSObservation, error)
	// ProbeEndpoint overrides edge handshakes (tests). Nil dials the endpoint.
	ProbeEndpoint func(ctx context.Context, ep Endpoint) (TLSObservation, error)
	// Now overrides the clock (tests).
	Now func() time.Time
}

// Run returns crypto findings for the cluster or one namespace.
// Cluster-level checks (API server, kubeconfig, encryption at rest, ingress-nginx config,
// mesh-wide mTLS default) run only cluster-wide.
func (a *Analyzer) Run(ctx context.Context, req Request) (incident.Investigation, error) {
	if a == nil || a.Client == nil {
		return incident.Investigation{}, fmt.Errorf("cryptoaudit: client required")
	}
	ns := strings.TrimSpace(req.Namespace)
	out := incident.NewInvestigation(req.Prompt, ns)
	if ns == "" {
		out.Namespace = "all"
		out.Target = &incident.ResourceRef{Kind: "Cluster", Name: "cluster"}
	} else {
		out.Target = &incident.ResourceRef{Kind: "Namespace", Name: ns, Namespace: ns}
	}

	s := &scan{a: a, out: &out, ns: ns, now: a.now(), keys: map[string]int{}}
	if ns == "" {
		s.apiServer(ctx)
		s.kubeconfig()
		s.encryptionAtRest(ctx)
	}
	for _, check := range []func(context.Context) error{s.certManager, s.tlsSecrets, s.ingresses, s.gateways} {
		if err := check(ctx); err != nil {
			return incident.Investigation{}, err
		}
	}
	s.istioMTLS(ctx)
	s.istioGateways(ctx)
	s.traefik(ctx)
	s.contour(ctx)
	s.linkerdIdentity(ctx)
	s.imageCryptoLibraries(ctx)
	if req.Probe {
		s.probeEdge(ctx)
	}
	s.inventory()
	summarize(&out, ns)

	sortInvestigation(&out)
	if err := incident.ValidateInvestigation(out); err != nil {
		return out, err
	}
	return out, nil
}

// summarize sets the summary, confidence and plan hint once all checks ran.
func summarize(out *incident.Investigation, ns string) {
	n := 0
	for _, f := range out.Findings {
		if f.Severity != incident.SeverityInfo {
			n++
		}
	}
	scope := "cluster-wide"
	if ns != "" {
		scope = "namespace " + ns
	}
	out.Summary = fmt.Sprintf("%d crypto finding(s) (%s)", n, scope)
	if n == 0 {
		out.Summary += "; no issues matched MVP rules"
	}
	out.Confidence = 0.85
	if len(out.Degraded) > 0 {
		out.Confidence = 0.7
	}
	out.SuggestedPlanHint = "Review findings first. The scan never applies changes. In a terminal, kprompt then offers each supported migration (cert-manager lifetimes and key rotation, Istio STRICT mTLS, TLS 1.3 minimum and hybrid key exchange on Envoy Gateway, Istio Gateway and Traefik TLSOption resources, TLS 1.3 minimum on Contour HTTPProxy hosts) as its own plan that needs your approval; other edge proxies get guidance only."
}

func (a *Analyzer) now() time.Time {
	if a.Now != nil {
		return a.Now().UTC()
	}
	return time.Now().UTC()
}

// scan carries per-run state.
type scan struct {
	a    *Analyzer
	out  *incident.Investigation
	ns   string
	now  time.Time
	keys map[string]int // key algorithm label → count (inventory)
}

func (s *scan) degrade(area string) {
	s.out.Degraded = appendUnique(s.out.Degraded, area)
}

func (s *scan) countKey(label string) {
	if label != "" {
		s.keys[label]++
	}
}

// apiServer checks the negotiated TLS version, key exchange, and serving cert.
func (s *scan) apiServer(ctx context.Context) {
	probe := s.a.ProbeAPIServer
	if probe == nil {
		if s.a.Config == nil {
			s.degrade("apiserver-tls")
			return
		}
		probe = func(ctx context.Context) (TLSObservation, error) {
			return ProbeAPIServer(ctx, s.a.Config, 5*time.Second)
		}
	}
	obs, err := probe(ctx)
	if err != nil {
		s.degrade("apiserver-tls")
		return
	}
	ref := ref("APIServer", obs.Endpoint, "")
	s.add("Crypto.APIServerTLS", incident.SeverityInfo,
		"API server TLS",
		fmt.Sprintf("%s · key exchange %s · serving cert %s", tlsVersionName(obs.Version), kexName(obs.KeyExchange), obs.Leaf.Label()),
		ref, "Inventory")
	s.countKey(obs.Leaf.Label())
	s.tlsPosture("Crypto.APIServer", "API server", obs, ref,
		"Common causes: an API server built with Go older than 1.24, or a load balancer/proxy terminating TLS in front of it")
	s.certExpiry("Crypto.APIServerCert", "API server serving certificate", obs.Leaf, ref)
}

func kexName(id tls.CurveID) string {
	if id == 0 {
		return "unknown"
	}
	return id.String()
}

// tlsPosture adds LegacyTLS / TLS12 / ClassicalKeyExchange findings for one handshake.
// Codes are codePrefix+suffix, for example Crypto.APIServerTLS12.
func (s *scan) tlsPosture(codePrefix, what string, obs TLSObservation, r *incident.ResourceRef, classicalHint string) {
	switch {
	case obs.NoModernTLS:
		s.add(codePrefix+"LegacyTLS", incident.SeverityHigh,
			what+" refused TLS 1.2 and 1.3",
			"the server answered with a protocol_version alert, so it only speaks TLS 1.1 or older (or rejects modern clients); TLS 1.2 is the minimum",
			r, "LegacyTLS")
	case obs.Version != 0 && obs.Version < tls.VersionTLS12:
		s.add(codePrefix+"LegacyTLS", incident.SeverityHigh,
			what+" negotiated a legacy TLS version",
			fmt.Sprintf("negotiated %s; TLS 1.2 is the minimum and TLS 1.3 is needed for hybrid post-quantum key exchange", tlsVersionName(obs.Version)),
			r, "LegacyTLS")
	case obs.Version == tls.VersionTLS12:
		s.add(codePrefix+"TLS12", incident.SeverityLow,
			what+" negotiated TLS 1.2",
			"TLS 1.2 cannot carry hybrid post-quantum key exchange; TLS 1.3 can",
			r, "TLS12")
	}
	if obs.Version >= tls.VersionTLS13 && obs.KeyExchange != 0 && !hybridPQ(obs.KeyExchange) {
		msg := fmt.Sprintf("negotiated %s, not a hybrid ML-KEM group. Recorded TLS traffic could be decrypted later by a cryptographically relevant quantum computer", kexName(obs.KeyExchange))
		if classicalHint != "" {
			msg += ". " + classicalHint
		}
		s.add(codePrefix+"ClassicalKeyExchange", incident.SeverityLow,
			what+" key exchange is classical only", msg, r, "ClassicalKeyExchange")
	}
}

// kubeconfig checks the current context's client certificate, if it uses one.
func (s *scan) kubeconfig() {
	if s.a.Config == nil {
		return
	}
	cert, err := clientCertFromConfig(s.a.Config)
	if err != nil {
		s.degrade("kubeconfig-client-cert")
		return
	}
	if cert == nil {
		return // token, exec plugin, or auth provider: no client certificate to inspect
	}
	info := describeCert(cert)
	r := ref("KubeconfigClientCertificate", info.Subject, "")
	s.countKey(info.Label())
	s.add("Crypto.KubeconfigClientCert", incident.SeverityInfo,
		"kubeconfig client certificate",
		fmt.Sprintf("%s · valid until %s", info.Label(), info.NotAfter.Format("2006-01-02")),
		r, "Inventory")
	if info.NotAfter.Sub(info.NotBefore) > longLivedClientCert {
		s.add("Crypto.KubeconfigClientCertLongLived", incident.SeverityMedium,
			"kubeconfig client certificate is long-lived",
			fmt.Sprintf("valid for %d days; client certificates cannot be revoked by Kubernetes, so prefer short-lived credentials (OIDC or exec plugins)", int(info.NotAfter.Sub(info.NotBefore).Hours()/24)),
			r, "LongLived")
	}
	s.certExpiry("Crypto.KubeconfigClientCert", "kubeconfig client certificate", info, r)
}

// certExpiry adds Expired / ExpiringSoon findings for one certificate.
func (s *scan) certExpiry(codePrefix, what string, info CertInfo, r *incident.ResourceRef) {
	if info.NotAfter.IsZero() {
		return
	}
	left := info.NotAfter.Sub(s.now)
	switch {
	case left <= 0:
		s.add(codePrefix+"Expired", incident.SeverityHigh,
			what+" has expired",
			"expired on "+info.NotAfter.Format("2006-01-02"),
			r, "Expired")
	case left < expirySoon:
		s.add(codePrefix+"ExpiringSoon", incident.SeverityMedium,
			what+" expires soon",
			fmt.Sprintf("expires on %s (%d days left)", info.NotAfter.Format("2006-01-02"), int(left.Hours()/24)),
			r, "ExpiringSoon")
	}
}

// inventory adds one info finding with key algorithm counts across everything seen.
func (s *scan) inventory() {
	if len(s.keys) == 0 {
		return
	}
	labels := make([]string, 0, len(s.keys))
	for k := range s.keys {
		labels = append(labels, k)
	}
	sort.Strings(labels)
	parts := make([]string, 0, len(labels))
	for _, k := range labels {
		parts = append(parts, fmt.Sprintf("%s ×%d", k, s.keys[k]))
	}
	msg := "certificate keys seen: " + strings.Join(parts, ", ")
	msg += ". No post-quantum (ML-DSA) certificates are expected yet; keep issuance automated so keys can be swapped when CAs support it"
	s.add("Crypto.KeyInventory", incident.SeverityInfo, "Certificate key inventory", msg, nil, "Inventory")
}

func (s *scan) add(code, severity, title, message string, r *incident.ResourceRef, reason string) {
	f := incident.Finding{Code: code, Severity: severity, Title: title, Message: message}
	if r != nil {
		f.Namespace = r.Namespace
		f.Evidence = []incident.EvidenceRef{{
			Type:     incident.EvidenceObject,
			Resource: r,
			Reason:   reason,
			Message:  message,
			Source:   "kubernetes",
		}}
	}
	s.out.Findings = append(s.out.Findings, f)
}

func ref(kind, name, ns string) *incident.ResourceRef {
	if name == "" {
		name = "(unknown)"
	}
	return &incident.ResourceRef{Kind: kind, Name: name, Namespace: ns}
}

func sortInvestigation(out *incident.Investigation) {
	sort.SliceStable(out.Findings, func(i, j int) bool {
		a, b := out.Findings[i], out.Findings[j]
		if a.Severity != b.Severity {
			return severityRank(a.Severity) > severityRank(b.Severity)
		}
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		return a.Title < b.Title
	})
}

func severityRank(s string) int {
	switch s {
	case incident.SeverityCritical:
		return 5
	case incident.SeverityHigh:
		return 4
	case incident.SeverityMedium:
		return 3
	case incident.SeverityLow:
		return 2
	default:
		return 1
	}
}

func appendUnique(list []string, item string) []string {
	for _, existing := range list {
		if existing == item {
			return list
		}
	}
	return append(list, item)
}
