package cryptoaudit

import (
	"context"
	"net"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/kprompt/kprompt/internal/cluster"
	"github.com/kprompt/kprompt/internal/incident"
)

// Istio Gateway endpoints for --probe. An Istio Gateway (networking.istio.io)
// has no address of its own: its spec.selector picks gateway proxy pods, and a
// LoadBalancer Service in front of those pods carries the address. A server's
// port.number is the Service port (Istio maps it to the target port), so a
// Service port matches when its port or its numeric targetPort equals it.
// Each concrete host becomes one endpoint with that host as SNI; a server with
// only wildcard hosts is dialed without SNI. MUTUAL servers are skipped: they
// need a client certificate, which the probe never sends.

// istioGatewayEndpoints lists the probe endpoints of the Istio Gateways in scope.
// Pods and Services are read cluster-wide, because the gateway proxies usually run
// in another namespace than the Gateway resource; when they are not readable the
// Gateway is skipped.
func (s *scan) istioGatewayEndpoints(ctx context.Context) []Endpoint {
	if s.a.Dynamic == nil {
		return nil
	}
	gvr := IstioGatewayGVR
	list, err := s.a.Dynamic.Resource(gvr).Namespace(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	if apierrors.IsNotFound(err) {
		gvr = istioGatewayBetaGVR
		list, err = s.a.Dynamic.Resource(gvr).Namespace(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	}
	if err != nil || len(list.Items) == 0 {
		return nil
	}
	var lbs []corev1.Service
	loaded := false
	var out []Endpoint
	for i := range list.Items {
		g := &list.Items[i]
		servers := probeableIstioServers(g)
		if len(servers) == 0 {
			continue
		}
		pods := s.istioGatewayPods(ctx, g)
		if len(pods) == 0 {
			continue
		}
		if !loaded {
			lbs, loaded = s.loadBalancers(ctx), true
		}
		r := &incident.ResourceRef{APIVersion: gvr.GroupVersion().String(), Kind: "Gateway", Name: g.GetName(), Namespace: g.GetNamespace()}
		for _, svc := range servingLoadBalancers(lbs, pods) {
			addr := lbAddress(svc.Status.LoadBalancer.Ingress)
			for _, srv := range servers {
				port := servicePortFor(svc, srv.Port)
				if port == 0 {
					continue
				}
				dial := net.JoinHostPort(addr, strconv.Itoa(int(port)))
				for _, sni := range istioServerSNI(g, srv.Index, addr) {
					out = append(out, Endpoint{Address: dial, ServerName: sni, Source: r})
				}
			}
		}
	}
	return out
}

// probeableIstioServers are the TLS-terminating servers the probe can complete
// a handshake with (MUTUAL needs a client certificate).
func probeableIstioServers(g *unstructured.Unstructured) []IstioServer {
	var out []IstioServer
	for _, srv := range TerminatingServers(g) {
		if strings.EqualFold(srv.Mode, "MUTUAL") || srv.Port == 0 {
			continue
		}
		out = append(out, srv)
	}
	return out
}

// istioGatewayPods returns the gateway proxy pods the Gateway's selector picks.
// An empty selector is skipped: kprompt does not guess which proxies serve it.
func (s *scan) istioGatewayPods(ctx context.Context, g *unstructured.Unstructured) []corev1.Pod {
	sel, _, _ := unstructured.NestedStringMap(g.Object, "spec", "selector")
	if len(sel) == 0 {
		return nil
	}
	pods, err := s.a.Client.CoreV1().Pods("").List(ctx, metav1.ListOptions{LabelSelector: labels.SelectorFromSet(sel).String(), Limit: 20})
	if err != nil {
		return nil
	}
	return pods.Items
}

// loadBalancers lists LoadBalancer Services with an address, cluster-wide.
func (s *scan) loadBalancers(ctx context.Context) []corev1.Service {
	svcs, err := s.a.Client.CoreV1().Services("").List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	if err != nil {
		return nil
	}
	var out []corev1.Service
	for _, svc := range svcs.Items {
		if svc.Spec.Type == corev1.ServiceTypeLoadBalancer && lbAddress(svc.Status.LoadBalancer.Ingress) != "" {
			out = append(out, svc)
		}
	}
	return out
}

// servingLoadBalancers returns the Services whose selector picks one of the pods
// (same namespace, non-empty selector).
func servingLoadBalancers(lbs []corev1.Service, pods []corev1.Pod) []corev1.Service {
	var out []corev1.Service
	for _, svc := range lbs {
		if len(svc.Spec.Selector) == 0 {
			continue
		}
		sel := labels.SelectorFromSet(svc.Spec.Selector)
		for _, p := range pods {
			if p.Namespace == svc.Namespace && sel.Matches(labels.Set(p.Labels)) {
				out = append(out, svc)
				break
			}
		}
	}
	return out
}

// servicePortFor maps an Istio server port to the Service port to dial: the
// Service port itself, else a port whose numeric targetPort equals it. 0 when none.
func servicePortFor(svc corev1.Service, port int64) int32 {
	for _, p := range svc.Spec.Ports {
		if int64(p.Port) == port && (p.Protocol == "" || p.Protocol == corev1.ProtocolTCP) {
			return p.Port
		}
	}
	for _, p := range svc.Spec.Ports {
		if p.TargetPort.IntValue() > 0 && int64(p.TargetPort.IntValue()) == port && (p.Protocol == "" || p.Protocol == corev1.ProtocolTCP) {
			return p.Port
		}
	}
	return 0
}

// istioServerSNI returns the concrete hosts of one server ("ns/host" and
// "./host" forms are reduced to the host). With only wildcards it returns one
// name: the load balancer hostname, or "" for an IP address.
func istioServerSNI(g *unstructured.Unstructured, index int, addr string) []string {
	servers, _, _ := unstructured.NestedSlice(g.Object, "spec", "servers")
	var hosts []string
	if index < len(servers) {
		if m, ok := servers[index].(map[string]any); ok {
			raw, _, _ := unstructured.NestedStringSlice(m, "hosts")
			for _, h := range raw {
				if i := strings.LastIndex(h, "/"); i >= 0 {
					h = h[i+1:]
				}
				if h != "" && !strings.Contains(h, "*") {
					hosts = append(hosts, h)
				}
			}
		}
	}
	if len(hosts) > 0 {
		return hosts
	}
	if net.ParseIP(addr) == nil {
		return []string{addr}
	}
	return []string{""}
}
