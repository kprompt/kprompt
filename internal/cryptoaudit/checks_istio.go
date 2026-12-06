package cryptoaudit

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"

	"github.com/kprompt/kprompt/internal/cluster"
	"github.com/kprompt/kprompt/internal/incident"
)

// Istio Gateway (networking.istio.io) edge TLS. Each server that terminates TLS
// (SIMPLE, MUTUAL, OPTIONAL_MUTUAL) has its own tls.minProtocolVersion (default
// TLSV1_2) and, from Istio 1.32, tls.ecdhCurves. Without them, meshConfig.tlsDefaults
// applies to all non-ISTIO_MUTUAL TLS. Sources: istio/api networking/v1alpha3/
// gateway.proto (ecdh_curves = 18 first in release-1.32) and pilot listener.go.
//
// kprompt does not assume what the proxy's default curve list offers: without an
// explicit list naming X25519MLKEM768, the finding says "not configured".

var (
	// IstioGatewayGVR is the Istio Gateway resource (v1 since Istio 1.22).
	IstioGatewayGVR     = schema.GroupVersionResource{Group: "networking.istio.io", Version: "v1", Resource: "gateways"}
	istioGatewayBetaGVR = schema.GroupVersionResource{Group: "networking.istio.io", Version: "v1beta1", Resource: "gateways"}
	configMapGVR        = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

	istioImageVersion = regexp.MustCompile(`^v?1\.(\d+)(?:[.-]|$)`)
)

// IstioServerCurvesMinor is the first Istio minor with per-server tls.ecdhCurves.
const IstioServerCurvesMinor = 32

// IstioMeshTLS is meshConfig.tlsDefaults: the TLS settings for all traffic
// except ISTIO_MUTUAL, used when a Gateway server sets none.
type IstioMeshTLS struct {
	MinProtocolVersion string   `json:"minProtocolVersion"`
	EcdhCurves         []string `json:"ecdhCurves"`
}

// IstioServer is one TLS-terminating server of an Istio Gateway.
type IstioServer struct {
	Index      int
	Port       int64
	Name       string
	Mode       string   // tls.mode as written in the object
	MinVersion string   // server-level tls.minProtocolVersion, "" when unset
	Curves     []string // server-level tls.ecdhCurves
}

// Label names the server for messages and diffs.
func (s IstioServer) Label() string {
	if s.Name != "" {
		return fmt.Sprintf("port %d (%s)", s.Port, s.Name)
	}
	return fmt.Sprintf("port %d", s.Port)
}

// EffectiveMin is the server's TLS minimum after mesh defaults (TLSV1_2 default).
func (s IstioServer) EffectiveMin(mesh IstioMeshTLS) string {
	switch {
	case s.MinVersion != "":
		return s.MinVersion
	case mesh.MinProtocolVersion != "":
		return mesh.MinProtocolVersion
	}
	return "TLSV1_2"
}

// EffectiveCurves is the server's explicit curve list, else the mesh default
// (nil when neither is set: the proxy's built-in list applies).
func (s IstioServer) EffectiveCurves(mesh IstioMeshTLS) []string {
	if len(s.Curves) > 0 {
		return s.Curves
	}
	return mesh.EcdhCurves
}

// TerminatingServers lists the servers of an Istio Gateway that terminate TLS.
// PASSTHROUGH (the default mode), AUTO_PASSTHROUGH and ISTIO_MUTUAL are skipped.
func TerminatingServers(g *unstructured.Unstructured) []IstioServer {
	servers, _, _ := unstructured.NestedSlice(g.Object, "spec", "servers")
	var out []IstioServer
	for i, raw := range servers {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		mode, _, _ := unstructured.NestedString(m, "tls", "mode")
		if up := strings.ToUpper(mode); up != "SIMPLE" && up != "MUTUAL" && up != "OPTIONAL_MUTUAL" {
			continue
		}
		port, _, _ := unstructured.NestedFieldNoCopy(m, "port", "number")
		name, _, _ := unstructured.NestedString(m, "port", "name")
		minV, _, _ := unstructured.NestedString(m, "tls", "minProtocolVersion")
		curves, _, _ := unstructured.NestedStringSlice(m, "tls", "ecdhCurves")
		out = append(out, IstioServer{Index: i, Port: toInt64(port), Name: name, Mode: mode, MinVersion: minV, Curves: curves})
	}
	return out
}

func toInt64(v any) int64 {
	switch t := v.(type) {
	case int64:
		return t
	case int:
		return int64(t)
	case float64:
		return int64(t)
	}
	return 0
}

// ReadIstioMeshTLS reads meshConfig.tlsDefaults from the istio ConfigMap in
// istio-system. A missing ConfigMap means no defaults; any other failure is an
// error, because guessing "no defaults" could report the wrong TLS minimum.
func ReadIstioMeshTLS(ctx context.Context, dyn dynamic.Interface) (IstioMeshTLS, error) {
	cm, err := dyn.Resource(configMapGVR).Namespace(istioRootNamespace).Get(ctx, "istio", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return IstioMeshTLS{}, nil
	}
	if err != nil {
		return IstioMeshTLS{}, err
	}
	raw, _, _ := unstructured.NestedString(cm.Object, "data", "mesh")
	var mesh struct {
		TLSDefaults IstioMeshTLS `json:"tlsDefaults"`
	}
	if err := yaml.Unmarshal([]byte(raw), &mesh); err != nil {
		return IstioMeshTLS{}, fmt.Errorf("istio mesh config: %w", err)
	}
	return mesh.TLSDefaults, nil
}

// IstioMinor returns the Istio minor version (32 for 1.32.x) of a pilot or
// proxyv2 image, or 0 when the tag does not say.
func IstioMinor(image string) int {
	tag := image[strings.LastIndex(image, ":")+1:]
	m := istioImageVersion.FindStringSubmatch(tag)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// istioGateways checks TLS on Istio Gateway servers. Silent without the CRD.
func (s *scan) istioGateways(ctx context.Context) {
	if s.a.Dynamic == nil {
		return // already degraded by the cert-manager check
	}
	gvr := IstioGatewayGVR
	list, err := s.a.Dynamic.Resource(gvr).Namespace(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	if apierrors.IsNotFound(err) {
		gvr = istioGatewayBetaGVR
		list, err = s.a.Dynamic.Resource(gvr).Namespace(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	}
	if s.optionalListErr(err, "istio-gateway-tls") || len(list.Items) == 0 {
		return
	}
	mesh, err := ReadIstioMeshTLS(ctx, s.a.Dynamic)
	if err != nil {
		s.degrade("istio-mesh-config") // mesh tlsDefaults unknown: do not guess the effective TLS settings
		return
	}
	istiod := s.lowestIstioMinor(ctx, "app=istiod", "discovery")
	apiVersion := gvr.GroupVersion().String()
	for i := range list.Items {
		s.istioGatewayTLS(ctx, &list.Items[i], apiVersion, mesh, istiod)
	}
}

func (s *scan) istioGatewayTLS(ctx context.Context, g *unstructured.Unstructured, apiVersion string, mesh IstioMeshTLS, istiod int) {
	servers := TerminatingServers(g)
	if len(servers) == 0 {
		return
	}
	r := &incident.ResourceRef{APIVersion: apiVersion, Kind: "Gateway", Name: g.GetName(), Namespace: g.GetNamespace()}
	id := g.GetNamespace() + "/" + g.GetName()
	var legacy, tls12, classical []string
	explicit := false
	for _, srv := range servers {
		switch srv.EffectiveMin(mesh) {
		case "TLSV1_0", "TLSV1_1":
			legacy = append(legacy, srv.Label())
		case "TLSV1_3":
		default:
			tls12 = append(tls12, srv.Label())
		}
		if curves := srv.EffectiveCurves(mesh); !slices.Contains(curves, HybridGroup) {
			classical = append(classical, srv.Label())
			explicit = explicit || len(curves) > 0
		}
	}
	if len(legacy) > 0 {
		s.add("Crypto.IstioGatewayLegacyTLS", incident.SeverityHigh,
			fmt.Sprintf("Istio Gateway %s allows TLS 1.0/1.1", id),
			"tls.minProtocolVersion below TLSV1_2 on "+strings.Join(legacy, ", "), r, "LegacyTLS")
	}
	if len(tls12) > 0 {
		s.add("Crypto.IstioGatewayTLS12", incident.SeverityLow,
			fmt.Sprintf("Istio Gateway %s accepts TLS 1.2", id),
			"Istio's default minimum is TLSV1_2 and hybrid key exchange needs TLS 1.3; servers: "+strings.Join(tls12, ", "), r, "TLS12")
	}
	if len(classical) > 0 {
		s.istioGatewayKeyExchange(ctx, g, r, classical, explicit, istiod)
	}
}

func (s *scan) istioGatewayKeyExchange(ctx context.Context, g *unstructured.Unstructured, r *incident.ResourceRef, servers []string, explicit bool, istiod int) {
	id := g.GetNamespace() + "/" + g.GetName()
	minor := istiod
	if sel, ok, _ := unstructured.NestedStringMap(g.Object, "spec", "selector"); ok && len(sel) > 0 && minor > 0 {
		if proxy := s.lowestIstioMinor(ctx, labels.SelectorFromSet(sel).String(), "istio-proxy"); proxy == 0 || proxy < minor {
			minor = proxy
		}
	} else {
		minor = 0
	}
	on := strings.Join(servers, ", ")
	switch {
	case minor >= IstioServerCurvesMinor && explicit:
		s.add("Crypto.IstioGatewayClassicalKeyExchange", incident.SeverityLow,
			fmt.Sprintf("Istio Gateway %s uses classical key exchange", id),
			fmt.Sprintf("ecdhCurves (server or meshConfig.tlsDefaults) omit %s on %s", HybridGroup, on), r, "Override")
	case minor >= IstioServerCurvesMinor:
		s.add("Crypto.IstioGatewayClassicalKeyExchange", incident.SeverityLow,
			fmt.Sprintf("Istio Gateway %s does not configure hybrid key exchange", id),
			fmt.Sprintf("no ecdhCurves on %s or in meshConfig.tlsDefaults; kprompt does not assume the proxy default offers %s (check with --probe against the gateway)", on, HybridGroup), r, "NotConfigured")
	case minor > 0:
		s.add("Crypto.IstioGatewayKeyExchangeMeshOnly", incident.SeverityLow,
			fmt.Sprintf("Istio Gateway %s: hybrid key exchange is mesh-wide only on Istio 1.%d", id, minor),
			fmt.Sprintf("per-server tls.ecdhCurves needs Istio 1.%d+; on %s set meshConfig.tlsDefaults.ecdhCurves with %s first (applies to all non-ISTIO_MUTUAL TLS)", IstioServerCurvesMinor, on, HybridGroup), r, "MeshOnly")
	default:
		s.add("Crypto.IstioGatewayKeyExchangeUnknown", incident.SeverityInfo,
			fmt.Sprintf("Istio Gateway %s: Istio version not visible", id),
			fmt.Sprintf("kprompt could not read the istiod and gateway proxy images, so it cannot tell whether per-server ecdhCurves (Istio 1.%d+) is available for %s", IstioServerCurvesMinor, on), r, "Unknown")
	}
}

// lowestIstioMinor reads the lowest Istio minor version among the named
// container in pods matching selector, cluster-wide. 0 means unknown.
func (s *scan) lowestIstioMinor(ctx context.Context, selector, container string) int {
	pods, err := s.a.Client.CoreV1().Pods("").List(ctx, metav1.ListOptions{LabelSelector: selector, Limit: 20})
	if err != nil {
		return 0
	}
	lowest := 0
	for _, p := range pods.Items {
		for _, c := range p.Spec.Containers {
			if c.Name != container {
				continue
			}
			m := IstioMinor(c.Image)
			if m == 0 {
				return 0 // one unreadable image makes the answer unknown
			}
			if lowest == 0 || m < lowest {
				lowest = m
			}
		}
	}
	return lowest
}
