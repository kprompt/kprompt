package cryptoaudit

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kprompt/kprompt/internal/cluster"
	"github.com/kprompt/kprompt/internal/incident"
)

// Traefik edge TLS (CR-010). Traefik terminates TLS with Go's crypto/tls, and a
// TLSOption (traefik.io/v1alpha1) sets minVersion, maxVersion and curvePreferences
// for the routers that reference it; the one named "default" applies to every
// router that names no other. Without curvePreferences, Go's defaults apply.
// Facts from traefik/traefik tags (go.mod and pkg/tls/certificate.go):
//   - Go offers X25519MLKEM768 by default when the main module says go 1.24+:
//     Traefik v3.4.2 is the first release whose go.mod does (v3.4.0/1 say 1.23);
//   - curvePreferences accepts the name X25519MLKEM768 from v3.5.0; on older
//     versions an unknown name makes Traefik reject the whole TLS option;
//   - minVersion defaults to TLS 1.2; Go ignores the order of curvePreferences.

var (
	// TraefikTLSOptionGVR is Traefik's TLSOption custom resource.
	TraefikTLSOptionGVR = schema.GroupVersionResource{Group: "traefik.io", Version: "v1alpha1", Resource: "tlsoptions"}

	traefikImageVersion = regexp.MustCompile(`^v?(\d+)\.(\d+)(?:\.(\d+))?(?:[-+]|$)`)
)

const traefikPodSelector = "app.kubernetes.io/name=traefik"

// TraefikVersion is a Traefik release read from an image tag. Patch is -1 when
// the tag names only major.minor (traefik:3.4).
type TraefikVersion struct {
	Major, Minor, Patch int
}

func (v TraefikVersion) String() string {
	if v.Patch < 0 {
		return fmt.Sprintf("v%d.%d", v.Major, v.Minor)
	}
	return fmt.Sprintf("v%d.%d.%d", v.Major, v.Minor, v.Patch)
}

func (v TraefikVersion) less(o TraefikVersion) bool {
	if v.Major != o.Major {
		return v.Major < o.Major
	}
	if v.Minor != o.Minor {
		return v.Minor < o.Minor
	}
	return v.Patch < o.Patch
}

// ParseTraefikImage reads the Traefik version of an image (traefik:v3.5.2,
// rancher/mirrored-library-traefik:3.3.6). ok is false when the tag does not say.
func ParseTraefikImage(image string) (TraefikVersion, bool) {
	slash := strings.LastIndex(image, "/")
	colon := strings.LastIndex(image, ":")
	if colon <= slash {
		return TraefikVersion{}, false
	}
	m := traefikImageVersion.FindStringSubmatch(image[colon+1:])
	if m == nil {
		return TraefikVersion{}, false
	}
	v := TraefikVersion{Patch: -1}
	v.Major, _ = strconv.Atoi(m[1])
	v.Minor, _ = strconv.Atoi(m[2])
	if m[3] != "" {
		v.Patch, _ = strconv.Atoi(m[3])
	}
	return v, true
}

// Support is a yes / no / unknown answer about one Traefik capability.
type Support int

const (
	SupportUnknown Support = iota
	SupportNo
	SupportYes
)

// DefaultHybrid says whether this Traefik offers X25519MLKEM768 without
// curvePreferences (v3.4.2+). Traefik v2 and a v3.4 tag without a patch number
// are unknown: kprompt does not guess which build they are.
func (v TraefikVersion) DefaultHybrid() Support {
	switch {
	case v.Major >= 4 || (v.Major == 3 && v.Minor >= 5):
		return SupportYes
	case v.Major == 3 && v.Minor == 4 && v.Patch >= 2:
		return SupportYes
	case v.Major == 3 && v.Minor == 4 && v.Patch < 0:
		return SupportUnknown
	case v.Major == 3:
		return SupportNo
	}
	return SupportUnknown
}

// HybridCurveName says whether curvePreferences accepts X25519MLKEM768 (v3.5.0+).
func (v TraefikVersion) HybridCurveName() Support {
	switch {
	case v.Major >= 4 || (v.Major == 3 && v.Minor >= 5):
		return SupportYes
	case v.Major == 3:
		return SupportNo
	}
	return SupportUnknown
}

// traefikPQGroups are the post-quantum names Traefik accepts in curvePreferences.
var traefikPQGroups = []string{
	"X25519MLKEM768", "x25519mlkem768", "SecP256r1MLKEM768", "secp256r1mlkem768",
	"SecP384r1MLKEM1024", "secp384r1mlkem1024", "MLKEM1024", "mlkem1024",
}

// HasPostQuantumCurve reports whether a curvePreferences list names a
// post-quantum group.
func HasPostQuantumCurve(curves []string) bool {
	for _, c := range curves {
		if slices.Contains(traefikPQGroups, c) {
			return true
		}
	}
	return false
}

// traefik checks Traefik TLSOptions and, cluster-wide, the implicit default
// option. Silent when neither the CRD nor Traefik pods exist.
func (s *scan) traefik(ctx context.Context) {
	if s.a.Dynamic == nil {
		return // already degraded by the cert-manager check
	}
	version, image, running := s.traefikVersion(ctx)
	list, err := s.a.Dynamic.Resource(TraefikTLSOptionGVR).Namespace(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	if s.optionalListErr(err, "traefik-tls") {
		list = nil
	}
	hasDefault := false
	if list != nil {
		for i := range list.Items {
			o := &list.Items[i]
			hasDefault = hasDefault || o.GetName() == "default"
			s.traefikTLSOption(o, version, image)
		}
	}
	if s.ns == "" && running && !hasDefault {
		s.traefikImplicitDefault(version, image)
	}
}

func (s *scan) traefikTLSOption(o *unstructured.Unstructured, version *TraefikVersion, image string) {
	id := o.GetNamespace() + "/" + o.GetName()
	r := &incident.ResourceRef{APIVersion: "traefik.io/v1alpha1", Kind: "TLSOption", Name: o.GetName(), Namespace: o.GetNamespace()}
	scope := ""
	if o.GetName() == "default" {
		scope = "; it is the default TLS option for every router that names no other"
	}
	minV, _, _ := unstructured.NestedString(o.Object, "spec", "minVersion")
	switch minV {
	case "VersionTLS10", "VersionTLS11":
		s.add("Crypto.TraefikLegacyTLS", incident.SeverityHigh,
			fmt.Sprintf("Traefik TLSOption %s allows %s", id, minV),
			"minVersion "+minV+" accepts deprecated TLS versions (RFC 8996)"+scope, r, "LegacyTLS")
	case "VersionTLS13":
	default:
		s.add("Crypto.TraefikTLS12", incident.SeverityLow,
			fmt.Sprintf("Traefik TLSOption %s accepts TLS 1.2", id),
			"Traefik's default minimum is TLS 1.2 and hybrid key exchange needs TLS 1.3"+scope, r, "TLS12")
	}
	if maxV, _, _ := unstructured.NestedString(o.Object, "spec", "maxVersion"); maxV != "" && maxV != "VersionTLS13" {
		s.add("Crypto.TraefikMaxTLS12", incident.SeverityLow,
			fmt.Sprintf("Traefik TLSOption %s caps TLS at %s", id, maxV),
			"maxVersion "+maxV+" rules out TLS 1.3, so no client can use hybrid key exchange"+scope, r, "MaxVersion")
		return
	}
	curves, _, _ := unstructured.NestedStringSlice(o.Object, "spec", "curvePreferences")
	s.traefikKeyExchange("TLSOption "+id, curves, version, image, r)
}

// traefikImplicitDefault covers a Traefik with no TLSOption named default: every
// router without a TLS option gets Go's defaults (TLS 1.2 minimum). There is no
// object to patch, so these findings get guidance only.
func (s *scan) traefikImplicitDefault(version *TraefikVersion, image string) {
	s.add("Crypto.TraefikDefaultTLS12", incident.SeverityLow,
		"Traefik's default TLS option accepts TLS 1.2",
		"no TLSOption named default: routers without a TLS option use Traefik's defaults (minimum TLS 1.2); hybrid key exchange needs TLS 1.3", nil, "NoDefault")
	s.traefikKeyExchange("default TLS option", nil, version, image, nil)
}

func (s *scan) traefikKeyExchange(what string, curves []string, version *TraefikVersion, image string, r *incident.ResourceRef) {
	if HasPostQuantumCurve(curves) {
		return
	}
	explicit := len(curves) > 0
	need := SupportUnknown
	if version != nil {
		need = version.DefaultHybrid()
		if explicit {
			need = version.HybridCurveName()
		}
	}
	title := "Traefik " + what + " uses classical key exchange"
	switch {
	case need == SupportYes && explicit && r != nil:
		s.add("Crypto.TraefikClassicalKeyExchange", incident.SeverityLow, title,
			fmt.Sprintf("curvePreferences is %s, without a post-quantum group; Traefik %s accepts %s", strings.Join(curves, ","), version, HybridGroup), r, "Override")
	case need == SupportYes:
		// Without curvePreferences, Traefik v3.4.2+ offers the hybrid group by default.
	case need == SupportNo && explicit:
		s.add("Crypto.TraefikKeyExchangeUpgrade", incident.SeverityLow, title,
			fmt.Sprintf("curvePreferences is %s; Traefik %s (%s) does not accept %s there (v3.5.0+ does)", strings.Join(curves, ","), version, image, HybridGroup), r, "Unsupported")
	case need == SupportNo:
		s.add("Crypto.TraefikKeyExchangeUpgrade", incident.SeverityLow, title,
			fmt.Sprintf("Traefik %s (%s) predates Go's hybrid default; v3.4.2+ offers %s without any setting", version, image, HybridGroup), r, "Unsupported")
	default:
		s.add("Crypto.TraefikKeyExchangeUnknown", incident.SeverityInfo,
			"Traefik "+what+": Traefik version not visible",
			fmt.Sprintf("kprompt could not read a Traefik image tag (pods %s) to tell whether %s is offered; v3.4.2+ offers it by default, v3.5.0+ accepts it in curvePreferences", traefikPodSelector, HybridGroup), r, "Unknown")
	}
}

// traefikVersion reads the lowest Traefik version among Traefik pods,
// cluster-wide. running is true when any Traefik pod was seen; version is nil
// when no pod is visible or any image tag is unreadable.
func (s *scan) traefikVersion(ctx context.Context) (version *TraefikVersion, image string, running bool) {
	pods, err := s.a.Client.CoreV1().Pods("").List(ctx, metav1.ListOptions{LabelSelector: traefikPodSelector, Limit: 20})
	if err != nil {
		return nil, "", false
	}
	for _, p := range pods.Items {
		for _, c := range p.Spec.Containers {
			if !strings.Contains(c.Image, "traefik") {
				continue
			}
			running = true
			v, ok := ParseTraefikImage(c.Image)
			if !ok {
				return nil, "", true // one unreadable image makes the answer unknown
			}
			if version == nil || v.less(*version) {
				version, image = &v, c.Image
			}
		}
	}
	return version, image, running
}
