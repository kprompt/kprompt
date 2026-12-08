package cryptoaudit

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kprompt/kprompt/internal/cluster"
	"github.com/kprompt/kprompt/internal/incident"
)

// Contour edge TLS (CR-011). A root HTTPProxy (projectcontour.io/v1) that
// terminates TLS sets spec.virtualhost.tls.minimumProtocolVersion and
// maximumProtocolVersion for its host. Facts from projectcontour/contour
// (internal/annotation TLSVersion, internal/dag, internal/xdscache/v3/listener.go):
//   - only "1.2" and "1.3" are valid; anything else means 1.2 (minimum) / 1.3 (maximum);
//   - Envoy gets the higher of the per-host minimum and the global minimum
//     (contour.yaml tls.minimum-protocol-version / ContourConfiguration);
//   - a minimum above the maximum makes Contour mark the HTTPProxy invalid.
//
// Key exchange is not set per host. Contour v1.33 and older pass no ecdh_curves to
// Envoy, so the groups are Envoy's defaults: Envoy 1.40+ offers X25519MLKEM768,
// older versions do not. The global ecdhCurves / ecdh-curves setting is on
// Contour's main branch (projectcontour/contour#7599, 2026-08) and in no release
// yet, so key exchange gets guidance only.

// ContourHTTPProxyGVR is Contour's HTTPProxy custom resource.
var ContourHTTPProxyGVR = schema.GroupVersionResource{Group: "projectcontour.io", Version: "v1", Resource: "httpproxies"}

// Label selectors for Contour's Envoy pods: the quickstart / example manifests
// (app=envoy), and the gateway provisioner and Helm charts (app.kubernetes.io/name=contour).
var contourEnvoySelectors = []string{"app=envoy", "app.kubernetes.io/name=contour"}

// envoyTagVersion also reads tags without a "v" (bitnami/envoy:1.38.2-debian-12-r0).
var envoyTagVersion = regexp.MustCompile(`(?:^|-)v?1\.(\d+)(?:\.\d+)?(?:[-+]|$)`)

// contour checks the TLS hosts of HTTPProxies and, once, the key exchange that
// Contour's Envoy offers. Silent when the CRD is missing or no HTTPProxy
// terminates TLS.
func (s *scan) contour(ctx context.Context) {
	if s.a.Dynamic == nil {
		return // already degraded by the cert-manager check
	}
	list, err := s.a.Dynamic.Resource(ContourHTTPProxyGVR).Namespace(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	if s.optionalListErr(err, "contour-tls") {
		return
	}
	hosts := 0
	for i := range list.Items {
		if s.contourHTTPProxy(&list.Items[i]) {
			hosts++
		}
	}
	if hosts > 0 {
		s.contourKeyExchange(ctx, hosts)
	}
}

// contourHTTPProxy reports one root HTTPProxy that terminates TLS. TLS
// passthrough hosts are skipped: Envoy does not terminate them.
func (s *scan) contourHTTPProxy(p *unstructured.Unstructured) bool {
	tls, ok, _ := unstructured.NestedMap(p.Object, "spec", "virtualhost", "tls")
	if !ok {
		return false
	}
	if pass, _ := tls["passthrough"].(bool); pass {
		return false
	}
	if secret, _ := tls["secretName"].(string); secret == "" {
		return false
	}
	id := p.GetNamespace() + "/" + p.GetName()
	fqdn, _, _ := unstructured.NestedString(p.Object, "spec", "virtualhost", "fqdn")
	r := &incident.ResourceRef{APIVersion: "projectcontour.io/v1", Kind: "HTTPProxy", Name: p.GetName(), Namespace: p.GetNamespace()}
	minV, _ := tls["minimumProtocolVersion"].(string)
	maxV, _ := tls["maximumProtocolVersion"].(string)
	if minV != "1.3" {
		why := "Contour's default minimum is TLS 1.2"
		if minV != "" && minV != "1.2" {
			why = fmt.Sprintf("minimumProtocolVersion %q is not a valid value, so Contour uses TLS 1.2", minV)
		}
		s.add("Crypto.ContourTLS12", incident.SeverityLow,
			fmt.Sprintf("HTTPProxy %s (%s) accepts TLS 1.2", id, fqdn),
			why+" unless the global Contour configuration sets 1.3; hybrid key exchange needs TLS 1.3", r, "TLS12")
	}
	if maxV == "1.2" {
		s.add("Crypto.ContourMaxTLS12", incident.SeverityLow,
			fmt.Sprintf("HTTPProxy %s (%s) caps TLS at 1.2", id, fqdn),
			"maximumProtocolVersion 1.2 rules out TLS 1.3, so no client can use hybrid key exchange on this host", r, "MaxVersion")
	}
	return true
}

// contourKeyExchange reports, once per scan, whether Contour's Envoy offers the
// hybrid group. There is no per-host object to patch, so findings carry no resource.
func (s *scan) contourKeyExchange(ctx context.Context, hosts int) {
	minor, image := s.contourEnvoyMinor(ctx)
	title := "Contour's Envoy uses classical key exchange"
	switch {
	case minor >= envoyHybridDefault:
		// Envoy 1.40+ offers X25519MLKEM768 by default, and Contour sets no curves.
	case minor > 0:
		s.add("Crypto.ContourKeyExchangeUpgrade", incident.SeverityLow, title,
			fmt.Sprintf("Envoy %s does not offer %s by default (Envoy 1.40+ does) and released Contour versions cannot set ecdhCurves; %d HTTPProxy TLS host(s) affected", image, HybridGroup, hosts), nil, "NotDefault")
	default:
		s.add("Crypto.ContourKeyExchangeUnknown", incident.SeverityInfo,
			"Contour: Envoy version not visible",
			fmt.Sprintf("kprompt could not read the image tag of Contour's Envoy pods (labels %s) to tell whether %s is offered; Envoy 1.40+ offers it by default", strings.Join(contourEnvoySelectors, " or "), HybridGroup), nil, "Unknown")
	}
}

// contourEnvoyMinor reads the lowest Envoy minor version among Contour's Envoy
// pods, cluster-wide. A pod counts when it runs an envoy container next to a
// Contour image (the envoy-initconfig init container or shutdown-manager).
// 0 means no pod is visible or one image tag is unreadable.
func (s *scan) contourEnvoyMinor(ctx context.Context) (int, string) {
	lowest, image := 0, ""
	seen := map[string]bool{}
	for _, sel := range contourEnvoySelectors {
		pods, err := s.a.Client.CoreV1().Pods("").List(ctx, metav1.ListOptions{LabelSelector: sel, Limit: 20})
		if err != nil {
			continue
		}
		for i := range pods.Items {
			p := &pods.Items[i]
			key := p.Namespace + "/" + p.Name
			envoy := contourEnvoyImage(p)
			if seen[key] || envoy == "" {
				continue
			}
			seen[key] = true
			m := EnvoyTagMinor(envoy)
			if m == 0 {
				return 0, "" // one unreadable image makes the answer unknown
			}
			if lowest == 0 || m < lowest {
				lowest, image = m, envoy
			}
		}
	}
	return lowest, image
}

// contourEnvoyImage returns the envoy container image of a Contour Envoy pod, or
// "" when the pod is not one.
func contourEnvoyImage(p *corev1.Pod) string {
	contour, envoy := false, ""
	all := append(append([]corev1.Container{}, p.Spec.InitContainers...), p.Spec.Containers...)
	for _, c := range all {
		switch {
		case strings.Contains(c.Image, "contour"):
			contour = true
		case c.Name == "envoy" || strings.Contains(c.Image, "envoy"):
			if envoy == "" {
				envoy = c.Image
			}
		}
	}
	if !contour {
		return ""
	}
	return envoy
}

// EnvoyTagMinor returns the Envoy minor version of an image (38 for
// envoyproxy/envoy:distroless-v1.38.9 or bitnami/envoy:1.38.2-debian-12-r0),
// or 0 when the tag does not say.
func EnvoyTagMinor(image string) int {
	slash := strings.LastIndex(image, "/")
	colon := strings.LastIndex(image, ":")
	if colon <= slash {
		return 0
	}
	m := envoyTagVersion.FindStringSubmatch(image[colon+1:])
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}
