package cryptoaudit

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kprompt/kprompt/internal/cluster"
	"github.com/kprompt/kprompt/internal/incident"
)

var (
	certificateGVR = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
	gatewayGVR     = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}
)

const (
	certManagerNameAnnotation = "cert-manager.io/certificate-name"
	ingressNginxController    = "k8s.io/ingress-nginx"
	defaultClassAnnotation    = "ingressclass.kubernetes.io/is-default-class"
	legacyClassAnnotation     = "kubernetes.io/ingress.class"
	maxNamesInMessage         = 5
)

// optionalListErr classifies an error from an optional (CRD-backed) list.
// It returns true when the scan should continue without findings for that area.
func (s *scan) optionalListErr(err error, area string) bool {
	switch {
	case err == nil:
		return false
	case apierrors.IsNotFound(err):
		return true // CRD not installed: nothing to report
	default:
		s.degrade(area) // forbidden or API error: report honestly, keep scanning
		return true
	}
}

// certManager checks cert-manager Certificate lifetimes and key rotation.
func (s *scan) certManager(ctx context.Context) error {
	if s.a.Dynamic == nil {
		s.degrade("cert-manager")
		return nil
	}
	list, err := s.a.Dynamic.Resource(certificateGVR).Namespace(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	if s.optionalListErr(err, "cert-manager") {
		return nil
	}
	if list.GetContinue() != "" {
		s.degrade(fmt.Sprintf("cert-manager (first %d Certificates only)", cluster.DefaultReadLimit))
	}
	for i := range list.Items {
		c := &list.Items[i]
		r := &incident.ResourceRef{APIVersion: "cert-manager.io/v1", Kind: "Certificate", Name: c.GetName(), Namespace: c.GetNamespace()}

		if d, ok, _ := unstructured.NestedString(c.Object, "spec", "duration"); ok && d != "" {
			if dur, err := time.ParseDuration(d); err == nil && dur > longCertDuration {
				s.add("Crypto.CertManagerLongDuration", incident.SeverityMedium,
					fmt.Sprintf("Certificate %s/%s is long-lived", c.GetNamespace(), c.GetName()),
					fmt.Sprintf("spec.duration is %d days; short, automated lifetimes make key and algorithm changes routine (cert-manager default is 90 days)", int(dur.Hours()/24)),
					r, "LongDuration")
			}
		}
		if p, ok, _ := unstructured.NestedString(c.Object, "spec", "privateKey", "rotationPolicy"); ok && p == "Never" {
			s.add("Crypto.CertManagerKeyReuse", incident.SeverityLow,
				fmt.Sprintf("Certificate %s/%s reuses its private key on renewal", c.GetNamespace(), c.GetName()),
				"spec.privateKey.rotationPolicy is Never; set Always so each renewal generates a new key",
				r, "KeyReuse")
		}
	}
	return nil
}

// tlsSecrets parses the public certificate (tls.crt) of kubernetes.io/tls Secrets.
// tls.key is never read or reported.
func (s *scan) tlsSecrets(ctx context.Context) error {
	list, err := s.a.Client.CoreV1().Secrets(s.ns).List(ctx, metav1.ListOptions{
		FieldSelector: "type=" + string(corev1.SecretTypeTLS),
		Limit:         cluster.DefaultReadLimit,
	})
	switch {
	case apierrors.IsForbidden(err):
		s.degrade("secrets")
		return nil
	case err != nil:
		return fmt.Errorf("list tls secrets: %w", err)
	}
	if list.Continue != "" {
		s.degrade(fmt.Sprintf("secrets (first %d TLS Secrets only)", cluster.DefaultReadLimit))
	}
	for i := range list.Items {
		sec := &list.Items[i]
		if sec.Type != corev1.SecretTypeTLS {
			continue
		}
		r := &incident.ResourceRef{APIVersion: "v1", Kind: "Secret", Name: sec.Name, Namespace: sec.Namespace}
		crt := sec.Data[corev1.TLSCertKey]
		if len(crt) == 0 {
			continue
		}
		cert, err := parseFirstCert(crt)
		if err != nil {
			s.add("Crypto.TLSSecretUnparseable", incident.SeverityLow,
				fmt.Sprintf("Secret %s/%s has an unreadable tls.crt", sec.Namespace, sec.Name),
				"tls.crt does not contain a parseable X.509 certificate",
				r, "Unparseable")
			continue
		}
		info := describeCert(cert)
		s.countKey(info.Label())

		if info.KeyAlgo == "RSA" && info.KeyBits > 0 && info.KeyBits < 2048 {
			s.add("Crypto.TLSSecretWeakKey", incident.SeverityHigh,
				fmt.Sprintf("Secret %s/%s uses a weak RSA key", sec.Namespace, sec.Name),
				fmt.Sprintf("certificate key is %s; 2048 bits is the minimum", info.Label()),
				r, "WeakKey")
		}
		s.certExpiry("Crypto.TLSSecret", fmt.Sprintf("Secret %s/%s certificate", sec.Namespace, sec.Name), info, r)

		if _, managed := sec.Annotations[certManagerNameAnnotation]; !managed {
			s.add("Crypto.TLSSecretManualRotation", incident.SeverityLow,
				fmt.Sprintf("Secret %s/%s is not issued by cert-manager", sec.Namespace, sec.Name),
				fmt.Sprintf("%s, valid until %s, rotated outside cert-manager: confirm another controller renews it, or algorithm changes will be manual", info.Label(), info.NotAfter.Format("2006-01-02")),
				r, "ManualRotation")
		}
	}
	return nil
}

// ingresses flags Ingresses without TLS and workloads on the retired ingress-nginx controller.
func (s *scan) ingresses(ctx context.Context) error {
	list, err := s.a.Client.NetworkingV1().Ingresses(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	switch {
	case apierrors.IsForbidden(err):
		s.degrade("ingresses")
		return nil
	case err != nil:
		return fmt.Errorf("list ingresses: %w", err)
	}

	nginxClasses, defaultClass := s.ingressClasses(ctx)
	var onNginx []string
	for i := range list.Items {
		ing := &list.Items[i]
		r := &incident.ResourceRef{APIVersion: "networking.k8s.io/v1", Kind: "Ingress", Name: ing.Name, Namespace: ing.Namespace}

		if len(ing.Spec.TLS) == 0 && hasHosts(ing) {
			s.add("Crypto.IngressWithoutTLS", incident.SeverityMedium,
				fmt.Sprintf("Ingress %s/%s serves hosts without TLS", ing.Namespace, ing.Name),
				"spec.tls is empty; traffic to these hosts is plaintext",
				r, "NoTLS")
		}
		class := ingressClassOf(ing, defaultClass)
		if nginxClasses[class] {
			onNginx = append(onNginx, ing.Namespace+"/"+ing.Name)
		}
	}

	if len(onNginx) > 0 {
		names := onNginx
		more := ""
		if len(names) > maxNamesInMessage {
			more = fmt.Sprintf(" and %d more", len(names)-maxNamesInMessage)
			names = names[:maxNamesInMessage]
		}
		s.add("Crypto.IngressNginxRetired", incident.SeverityHigh,
			fmt.Sprintf("%d Ingress(es) use the retired ingress-nginx controller", len(onNginx)),
			fmt.Sprintf("The Kubernetes project ended ingress-nginx maintenance in March 2026: no further releases or security fixes. Plan a move to Gateway API or another controller. Affected: %s%s", strings.Join(names, ", "), more),
			nil, "Retired")
	}
	if s.ns == "" {
		s.ingressNginxConfig(ctx)
	}
	return nil
}

// ingressClasses returns the class names backed by ingress-nginx and the default class name.
// Without permission to read IngressClasses it falls back to the conventional "nginx" name.
func (s *scan) ingressClasses(ctx context.Context) (map[string]bool, string) {
	nginx := map[string]bool{}
	list, err := s.a.Client.NetworkingV1().IngressClasses().List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	if err != nil {
		nginx["nginx"] = true
		return nginx, ""
	}
	def := ""
	for i := range list.Items {
		c := &list.Items[i]
		if c.Spec.Controller == ingressNginxController {
			nginx[c.Name] = true
		}
		if c.Annotations[defaultClassAnnotation] == "true" {
			def = c.Name
		}
	}
	return nginx, def
}

// ingressNginxConfig flags TLS 1.0/1.1 in the standard ingress-nginx controller ConfigMap.
// Best effort: a missing or unreadable ConfigMap is not reported.
func (s *scan) ingressNginxConfig(ctx context.Context) {
	cm, err := s.a.Client.CoreV1().ConfigMaps("ingress-nginx").Get(ctx, "ingress-nginx-controller", metav1.GetOptions{})
	if err != nil {
		return
	}
	protocols := strings.Fields(cm.Data["ssl-protocols"])
	var legacy []string
	for _, p := range protocols {
		if p == "TLSv1" || p == "TLSv1.1" || p == "SSLv3" {
			legacy = append(legacy, p)
		}
	}
	if len(legacy) == 0 {
		return
	}
	r := &incident.ResourceRef{APIVersion: "v1", Kind: "ConfigMap", Name: cm.Name, Namespace: cm.Namespace}
	s.add("Crypto.IngressNginxLegacyTLS", incident.SeverityHigh,
		"ingress-nginx allows legacy TLS versions",
		fmt.Sprintf("ssl-protocols enables %s; allow TLS 1.2 and 1.3 only", strings.Join(legacy, ", ")),
		r, "LegacyTLS")
}

// gateways flags Gateway API Gateways that expose no HTTPS or TLS listener.
// Implementation TLS policy (minimum version, key-exchange groups) is not inspected in this MVP.
func (s *scan) gateways(ctx context.Context) error {
	if s.a.Dynamic == nil {
		s.degrade("gateway-api")
		return nil
	}
	list, err := s.a.Dynamic.Resource(gatewayGVR).Namespace(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	if s.optionalListErr(err, "gateway-api") {
		return nil
	}
	classes := map[string]string{}
	for i := range list.Items {
		g := &list.Items[i]
		s.envoyGatewayTLS(ctx, g, classes)
		listeners, _, _ := unstructured.NestedSlice(g.Object, "spec", "listeners")
		hasTLS, hasPlain := false, false
		for _, l := range listeners {
			lm, ok := l.(map[string]any)
			if !ok {
				continue
			}
			switch strings.ToUpper(fmt.Sprint(lm["protocol"])) {
			case "HTTPS", "TLS":
				hasTLS = true
			case "HTTP", "TCP":
				hasPlain = true
			}
		}
		if hasPlain && !hasTLS {
			r := &incident.ResourceRef{APIVersion: "gateway.networking.k8s.io/v1", Kind: "Gateway", Name: g.GetName(), Namespace: g.GetNamespace()}
			s.add("Crypto.GatewayWithoutTLS", incident.SeverityMedium,
				fmt.Sprintf("Gateway %s/%s has no HTTPS or TLS listener", g.GetNamespace(), g.GetName()),
				"all listeners are plaintext (HTTP/TCP)",
				r, "NoTLS")
		}
	}
	return nil
}

func hasHosts(ing *networkingv1.Ingress) bool {
	for _, rule := range ing.Spec.Rules {
		if rule.Host != "" {
			return true
		}
	}
	return false
}

func ingressClassOf(ing *networkingv1.Ingress, defaultClass string) string {
	if ing.Spec.IngressClassName != nil && *ing.Spec.IngressClassName != "" {
		return *ing.Spec.IngressClassName
	}
	if c := ing.Annotations[legacyClassAnnotation]; c != "" {
		return c
	}
	return defaultClass
}
