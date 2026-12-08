package cryptoaudit

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kprompt/kprompt/internal/cluster"
	"github.com/kprompt/kprompt/internal/incident"
)

// --probe (CR-005): opt-in TLS handshakes against the cluster's edge endpoints.
// It opens TCP connections from the user's machine, completes one handshake,
// sends no application data and changes nothing on the cluster. In-cluster
// ClusterIP Services are out of scope: reaching them would need port-forward
// (create on pods/portforward).

const (
	maxProbeEndpoints = 25
	probeWorkers      = 4
	probeTimeout      = 4 * time.Second
	degradedProbe     = "tls-probe"
)

// Endpoint is one TLS endpoint to handshake with.
type Endpoint struct {
	Address    string // host:port to dial
	ServerName string // SNI; empty when only an address is known
	Source     *incident.ResourceRef
}

func (e Endpoint) key() string { return e.Address + "|" + e.ServerName }

// Label is a short human form such as "shop.example (203.0.113.7:443)".
func (e Endpoint) Label() string {
	if e.ServerName == "" || strings.HasPrefix(e.Address, e.ServerName+":") {
		return e.Address
	}
	return fmt.Sprintf("%s (%s)", e.ServerName, e.Address)
}

// DialEndpoint completes one TLS handshake and reports what was negotiated.
// Certificates are verified with the system roots as usual. A verification
// failure does not hide the endpoint: the negotiated version, key exchange and
// the unverified leaf are still reported, with the reason in VerifyError.
// A server that only speaks TLS 1.0/1.1 is reported through its offered version.
// No application data is sent.
func DialEndpoint(ctx context.Context, ep Endpoint, timeout time.Duration) (TLSObservation, error) {
	if timeout <= 0 {
		timeout = probeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	raw, err := (&net.Dialer{Timeout: timeout}).DialContext(ctx, "tcp", ep.Address)
	if err != nil {
		return TLSObservation{}, err
	}
	defer raw.Close()

	sni := ep.ServerName
	if sni == "" {
		sni, _, _ = net.SplitHostPort(ep.Address)
	}
	tc := tls.Client(raw, &tls.Config{ServerName: sni, MinVersion: tls.VersionTLS12})
	herr := tc.HandshakeContext(ctx)
	st := tc.ConnectionState()
	obs := TLSObservation{Endpoint: ep.Address, Version: st.Version, KeyExchange: st.CurveID}
	if herr == nil {
		obs.Verified = true
		if len(st.PeerCertificates) > 0 {
			obs.Leaf = describeCert(st.PeerCertificates[0])
		}
		return obs, nil
	}

	var verr *tls.CertificateVerificationError
	switch {
	case errors.As(herr, &verr) && len(verr.UnverifiedCertificates) > 0:
		obs.Leaf = describeCert(verr.UnverifiedCertificates[0])
		obs.VerifyError = verifyReason(verr.Err)
		return obs, nil
	case legacyVersion(herr) != 0:
		return TLSObservation{Endpoint: ep.Address, Version: legacyVersion(herr)}, nil
	case strings.Contains(herr.Error(), "protocol version not supported"):
		return TLSObservation{Endpoint: ep.Address, NoModernTLS: true}, nil
	default:
		return TLSObservation{}, herr
	}
}

var unsupportedVersionRE = regexp.MustCompile(`unsupported protocol version ([0-9a-fA-F]+)`)

// legacyVersion extracts the version a server offered when it is below TLS 1.2
// ("tls: server selected unsupported protocol version 301").
func legacyVersion(err error) uint16 {
	m := unsupportedVersionRE.FindStringSubmatch(err.Error())
	if m == nil {
		return 0
	}
	v, perr := strconv.ParseUint(m[1], 16, 16)
	if perr != nil || v >= tls.VersionTLS12 || v < tls.VersionSSL30 { //nolint:staticcheck // SSL 3.0 constant is only a lower bound
		return 0
	}
	return uint16(v)
}

func verifyReason(err error) string {
	var ua x509.UnknownAuthorityError
	var hn x509.HostnameError
	var ci x509.CertificateInvalidError
	switch {
	case errors.As(err, &ua):
		return "issuer not trusted by this machine"
	case errors.As(err, &hn):
		return "name does not match"
	case errors.As(err, &ci) && ci.Reason == x509.Expired:
		return "expired or not yet valid"
	case err != nil:
		return "verification failed"
	default:
		return ""
	}
}

// probeEdge discovers edge endpoints and records one handshake per endpoint.
func (s *scan) probeEdge(ctx context.Context) {
	eps := s.edgeEndpoints(ctx)
	if len(eps) == 0 {
		s.add("Crypto.ProbeNoEndpoints", incident.SeverityInfo,
			"No edge TLS endpoints to probe",
			"--probe found no Ingress TLS hosts with an address, Gateway HTTPS/TLS listeners with an address, Istio Gateway TLS servers behind a LoadBalancer Service, or LoadBalancer Services on a TLS port",
			nil, "Inventory")
		return
	}
	if len(eps) > maxProbeEndpoints {
		s.degrade(fmt.Sprintf("%s (first %d of %d endpoints only)", degradedProbe, maxProbeEndpoints, len(eps)))
		eps = eps[:maxProbeEndpoints]
	}

	probe := s.a.ProbeEndpoint
	if probe == nil {
		probe = func(ctx context.Context, ep Endpoint) (TLSObservation, error) {
			return DialEndpoint(ctx, ep, probeTimeout)
		}
	}
	type result struct {
		obs TLSObservation
		err error
	}
	results := make([]result, len(eps))
	var wg sync.WaitGroup
	sem := make(chan struct{}, probeWorkers)
	for i := range eps {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			obs, err := probe(ctx, eps[i])
			results[i] = result{obs, err}
		}(i)
	}
	wg.Wait()

	var unreachable []string
	for i, ep := range eps {
		if results[i].err != nil {
			unreachable = append(unreachable, ep.Label())
			continue
		}
		s.endpointFindings(ep, results[i].obs)
	}
	if len(unreachable) > 0 {
		shown, more := unreachable, ""
		if len(shown) > maxNamesInMessage {
			more = fmt.Sprintf(" and %d more", len(shown)-maxNamesInMessage)
			shown = shown[:maxNamesInMessage]
		}
		s.add("Crypto.ProbeUnreachable", incident.SeverityInfo,
			fmt.Sprintf("%d edge endpoint(s) did not complete a TLS handshake", len(unreachable)),
			fmt.Sprintf("Not reachable from this machine, or not serving TLS: %s%s. Private load balancers and split DNS are common causes", strings.Join(shown, ", "), more),
			nil, "Unreachable")
	}
}

func (s *scan) endpointFindings(ep Endpoint, obs TLSObservation) {
	what := "Endpoint " + ep.Label()
	r := ep.Source
	s.add("Crypto.EndpointTLS", incident.SeverityInfo,
		what+" TLS",
		endpointSummary(obs),
		r, "Inventory")
	s.countKey(obs.Leaf.Label())
	s.tlsPosture("Crypto.Endpoint", what, obs, r,
		"Hybrid groups need TLS 1.3 and a proxy whose TLS library supports ML-KEM (for example OpenSSL 3.5+, BoringSSL, Go 1.24+)")
	s.certExpiry("Crypto.EndpointCert", what+" certificate", obs.Leaf, r)
}

// edgeEndpoints lists Ingress TLS hosts, Gateway HTTPS/TLS listeners, Istio
// Gateway TLS servers (through their LoadBalancer Service) and LoadBalancer
// Services on TLS ports, deduplicated and sorted. When an Istio server and a
// plain Service give the same address and SNI, the Istio Gateway is the source.
func (s *scan) edgeEndpoints(ctx context.Context) []Endpoint {
	seen := map[string]bool{}
	var out []Endpoint
	add := func(ep Endpoint) {
		if ep.Address == "" || seen[ep.key()] {
			return
		}
		seen[ep.key()] = true
		out = append(out, ep)
	}

	if ings, err := s.a.Client.NetworkingV1().Ingresses(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit}); err == nil {
		for i := range ings.Items {
			ing := &ings.Items[i]
			r := &incident.ResourceRef{APIVersion: "networking.k8s.io/v1", Kind: "Ingress", Name: ing.Name, Namespace: ing.Namespace}
			addr := ingressAddress(ing.Status.LoadBalancer.Ingress)
			for _, t := range ing.Spec.TLS {
				for _, h := range t.Hosts {
					if h == "" || strings.Contains(h, "*") {
						continue // wildcard: no concrete name to send as SNI
					}
					host := addr
					if host == "" {
						host = h // fall back to DNS
					}
					add(Endpoint{Address: net.JoinHostPort(host, "443"), ServerName: h, Source: r})
				}
			}
		}
	}

	if s.a.Dynamic != nil {
		if gws, err := s.a.Dynamic.Resource(gatewayGVR).Namespace(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit}); err == nil {
			for i := range gws.Items {
				for _, ep := range gatewayEndpoints(&gws.Items[i]) {
					add(ep)
				}
			}
		}
	}
	for _, ep := range s.istioGatewayEndpoints(ctx) {
		add(ep)
	}

	if svcs, err := s.a.Client.CoreV1().Services(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit}); err == nil {
		for i := range svcs.Items {
			svc := &svcs.Items[i]
			if svc.Spec.Type != corev1.ServiceTypeLoadBalancer {
				continue
			}
			addr := lbAddress(svc.Status.LoadBalancer.Ingress)
			if addr == "" {
				continue
			}
			r := &incident.ResourceRef{APIVersion: "v1", Kind: "Service", Name: svc.Name, Namespace: svc.Namespace}
			sni := ""
			if net.ParseIP(addr) == nil {
				sni = addr
			}
			for _, p := range svc.Spec.Ports {
				if isTLSPort(p) {
					add(Endpoint{Address: net.JoinHostPort(addr, strconv.Itoa(int(p.Port))), ServerName: sni, Source: r})
				}
			}
		}
	}

	sort.SliceStable(out, func(i, j int) bool { return out[i].key() < out[j].key() })
	return out
}

func gatewayEndpoints(g *unstructured.Unstructured) []Endpoint {
	addrs, _, _ := unstructured.NestedSlice(g.Object, "status", "addresses")
	addr := ""
	for _, a := range addrs {
		if m, ok := a.(map[string]any); ok {
			if v, _ := m["value"].(string); v != "" {
				addr = v
				break
			}
		}
	}
	if addr == "" {
		return nil
	}
	r := &incident.ResourceRef{APIVersion: "gateway.networking.k8s.io/v1", Kind: "Gateway", Name: g.GetName(), Namespace: g.GetNamespace()}
	listeners, _, _ := unstructured.NestedSlice(g.Object, "spec", "listeners")
	var out []Endpoint
	for _, l := range listeners {
		lm, ok := l.(map[string]any)
		if !ok {
			continue
		}
		proto := strings.ToUpper(fmt.Sprint(lm["protocol"]))
		if proto != "HTTPS" && proto != "TLS" {
			continue
		}
		port, _, _ := unstructured.NestedInt64(lm, "port")
		if port == 0 {
			port = 443
		}
		sni, _ := lm["hostname"].(string)
		if strings.Contains(sni, "*") {
			sni = ""
		}
		out = append(out, Endpoint{Address: net.JoinHostPort(addr, strconv.FormatInt(port, 10)), ServerName: sni, Source: r})
	}
	return out
}

func lbAddress(ing []corev1.LoadBalancerIngress) string {
	for _, i := range ing {
		if i.IP != "" {
			return i.IP
		}
		if i.Hostname != "" {
			return i.Hostname
		}
	}
	return ""
}

func ingressAddress(ing []networkingv1.IngressLoadBalancerIngress) string {
	for _, i := range ing {
		if i.IP != "" {
			return i.IP
		}
		if i.Hostname != "" {
			return i.Hostname
		}
	}
	return ""
}

func isTLSPort(p corev1.ServicePort) bool {
	if p.Protocol != "" && p.Protocol != corev1.ProtocolTCP {
		return false
	}
	name := strings.ToLower(p.Name)
	return p.Port == 443 || p.Port == 8443 || strings.Contains(name, "https") || strings.Contains(name, "tls")
}

func endpointSummary(obs TLSObservation) string {
	msg := fmt.Sprintf("%s · key exchange %s · cert %s", tlsVersionName(obs.Version), kexName(obs.KeyExchange), obs.Leaf.Label())
	switch {
	case obs.Verified:
		msg += " · trusted"
	case obs.VerifyError != "":
		msg += " · not trusted here: " + obs.VerifyError
	}
	return msg
}
