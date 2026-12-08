//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/kprompt/kprompt/internal/config"
	"github.com/kprompt/kprompt/internal/llm"
	"github.com/kprompt/kprompt/internal/pipeline"
)

// CR-007: crypto inventory and an approve-gated migration plan on a real API
// server. The fixture installs minimal cert-manager, Gateway API and Istio CRDs
// (schemaless specs, no controllers or webhooks), so the test needs no network
// access beyond kind itself. It checks what kprompt reads and patches, not what
// cert-manager or istiod do with the result.

const cryptoNS = "kprompt-crypto-e2e"

var (
	crdGVR      = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
	e2eCertGVR  = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
	e2eGwGVR    = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}
	e2ePeerGVR  = schema.GroupVersionResource{Group: "security.istio.io", Version: "v1", Resource: "peerauthentications"}
	e2eClassGVR = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gatewayclasses"}
	e2eCTPGVR   = schema.GroupVersionResource{Group: "gateway.envoyproxy.io", Version: "v1alpha1", Resource: "clienttrafficpolicies"}
	e2eIstioGW  = schema.GroupVersionResource{Group: "networking.istio.io", Version: "v1", Resource: "gateways"}
	e2eTLSOpt   = schema.GroupVersionResource{Group: "traefik.io", Version: "v1alpha1", Resource: "tlsoptions"}
	e2eProxy    = schema.GroupVersionResource{Group: "projectcontour.io", Version: "v1", Resource: "httpproxies"}
	cryptoCRDs  = []schema.GroupVersionResource{e2eCertGVR, e2eGwGVR, e2ePeerGVR, e2eClassGVR, e2eCTPGVR, e2eIstioGW, e2eTLSOpt, e2eProxy}
	cryptoKinds = map[schema.GroupVersionResource]string{
		e2eCertGVR: "Certificate", e2eGwGVR: "Gateway", e2ePeerGVR: "PeerAuthentication",
		e2eClassGVR: "GatewayClass", e2eCTPGVR: "ClientTrafficPolicy", e2eIstioGW: "Gateway",
		e2eTLSOpt: "TLSOption", e2eProxy: "HTTPProxy",
	}
)

func TestCryptoAuditOnKind(t *testing.T) {
	requireKind(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	ensureKindCluster(t, ctx)
	kubeconfig := exportKubeconfig(t, ctx)
	t.Setenv("KUBECONFIG", kubeconfig)
	deps := pipelineKubeDeps(t, kubeconfig)
	client := deps.Client.(*kubernetes.Clientset)
	dyn := deps.Dynamic

	installCryptoFixture(t, ctx, client, dyn)
	cryptoJSONReadOnly(t, ctx, deps)
	cryptoApproveOnePlan(t, ctx, deps)
}

// cryptoJSONReadOnly: the JSON inventory has the expected findings and patches nothing.
func cryptoJSONReadOnly(t *testing.T, ctx context.Context, deps pipeline.Deps) {
	t.Helper()
	dyn := deps.Dynamic
	var js bytes.Buffer
	err := pipeline.RunWith(ctx, config.Resolved{
		Provider:  "stub",
		Namespace: "default",
		Output:    "json",
		Approve:   true,
		Prompt:    "crypto audit " + cryptoNS + " namespace",
	}, &js, withProvider(deps, llm.AuditStub(cryptoNS, false)))
	if err != nil {
		t.Fatalf("crypto audit json: %v\n%s", err, js.String())
	}
	for _, code := range []string{
		"Crypto.CertManagerLongDuration",
		"Crypto.CertManagerKeyReuse",
		"Crypto.TLSSecretExpiringSoon",
		"Crypto.GatewayWithoutTLS",
		"Crypto.MeshMTLSPermissive",
		"Crypto.GatewayTLS12",
		"Crypto.GatewayKeyExchangeUnknown",
		"Crypto.IstioGatewayTLS12",
		"Crypto.IstioGatewayKeyExchangeUnknown",
		"Crypto.TraefikTLS12",
		"Crypto.TraefikClassicalKeyExchange",
		"Crypto.ContourTLS12",
		"Crypto.ContourKeyExchangeUpgrade",
	} {
		if !strings.Contains(js.String(), code) {
			t.Errorf("missing %s in Investigation JSON:\n%s", code, js.String())
		}
	}
	if strings.Contains(js.String(), "PRIVATE KEY") {
		t.Fatal("private key material in output")
	}
	if d := nestedString(t, ctx, dyn, e2eCertGVR, "api", "spec", "duration"); d != "8760h" {
		t.Fatalf("JSON mode must not patch; duration is %s", d)
	}

}

// cryptoApproveOnePlan: a terminal run approves the cert-manager plan, declines
// STRICT, and approves the Envoy Gateway TLS 1.3 minimum (which creates a
// ClientTrafficPolicy), the Istio Gateway TLS 1.3 minimum (a pinned JSON
// patch), both Traefik TLSOption plans and the Contour HTTPProxy TLS 1.3 minimum;
// only approved plans change the cluster.
func cryptoApproveOnePlan(t *testing.T, ctx context.Context, deps pipeline.Deps) {
	t.Helper()
	dyn := deps.Dynamic
	var out bytes.Buffer
	asked, seen, declined := 0, 0, 0
	d := withProvider(deps, llm.AuditStub(cryptoNS, false))
	d.Confirm = func(io.Writer) (bool, error) {
		asked++
		if asked > 7 {
			t.Fatalf("unexpected extra approval prompt %d", asked)
		}
		plan := out.String()[seen:]
		seen = out.Len()
		if strings.Contains(plan, "PERMISSIVE → STRICT") {
			declined++
			return false, nil
		}
		return true, nil
	}
	err := pipeline.RunWith(ctx, config.Resolved{
		Provider:  "stub",
		Namespace: "default",
		Prompt:    "crypto audit " + cryptoNS + " namespace",
	}, &out, d)
	if err != nil {
		t.Fatalf("crypto audit: %v\n%s", err, out.String())
	}
	t.Log(out.String())
	if strings.Contains(out.String(), "PRIVATE KEY") {
		t.Fatal("private key material in terminal output")
	}
	if strings.Contains(out.String(), "--approve\"") || strings.Contains(out.String(), `" --approve`) {
		t.Fatalf("plan suggestions must not hint at --approve:\n%s", out.String())
	}
	if asked != 7 || declined != 1 {
		t.Fatalf("want 7 approval prompts (cert-manager, STRICT declined, Envoy Gateway and Istio Gateway TLS 1.3, Traefik TLS 1.3 and hybrid, Contour TLS 1.3), got %d (%d declined)\n%s", asked, declined, out.String())
	}
	if !strings.Contains(out.String(), "✓ verified Certificate "+cryptoNS+"/api") {
		t.Fatalf("missing read-back verify:\n%s", out.String())
	}

	if got := nestedString(t, ctx, dyn, e2eCertGVR, "api", "spec", "duration"); got != "2160h0m0s" {
		t.Errorf("approved plan: duration is %s, want 2160h0m0s", got)
	}
	if got := nestedString(t, ctx, dyn, e2eCertGVR, "api", "spec", "privateKey", "rotationPolicy"); got != "Always" {
		t.Errorf("approved plan: rotationPolicy is %s, want Always", got)
	}
	if got := nestedString(t, ctx, dyn, e2eCertGVR, "api", "spec", "secretName"); got != "api-tls" {
		t.Errorf("merge patch dropped an unrelated field: secretName is %q", got)
	}
	if got := nestedString(t, ctx, dyn, e2eCTPGVR, "kprompt-tls-edge", "spec", "tls", "minVersion"); got != "1.3" {
		t.Errorf("approved Gateway plan: ClientTrafficPolicy minVersion is %q, want 1.3", got)
	}
	istioServer := istioHTTPSServer(t, ctx, dyn)
	if v, _, _ := unstructured.NestedString(istioServer, "tls", "minProtocolVersion"); v != "TLSV1_3" {
		t.Errorf("approved Istio Gateway plan: minProtocolVersion is %q, want TLSV1_3", v)
	}
	if c, _, _ := unstructured.NestedString(istioServer, "tls", "credentialName"); c != "edge-tls" {
		t.Errorf("json patch dropped an unrelated field: credentialName is %q", c)
	}
	traefikOptionPatched(t, ctx, dyn)
	if got := nestedString(t, ctx, dyn, e2eProxy, "shop", "spec", "virtualhost", "tls", "minimumProtocolVersion"); got != "1.3" {
		t.Errorf("approved Contour plan: minimumProtocolVersion is %q, want 1.3", got)
	}
	if got := nestedString(t, ctx, dyn, e2eProxy, "shop", "spec", "virtualhost", "tls", "secretName"); got != "edge-tls" {
		t.Errorf("merge patch dropped an unrelated field: HTTPProxy secretName is %q", got)
	}
	if got := nestedString(t, ctx, dyn, e2ePeerGVR, "default", "spec", "mtls", "mode"); got != "PERMISSIVE" {
		t.Errorf("declined plan changed PeerAuthentication: mode is %s", got)
	}
}

func nestedString(t *testing.T, ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, name string, path ...string) string {
	t.Helper()
	obj, err := dyn.Resource(gvr).Namespace(cryptoNS).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s, _, _ := unstructured.NestedString(obj.Object, path...)
	return s
}

// installCryptoFixture creates the CRDs and one object per check, and removes
// them when the test ends so other e2e tests see a plain cluster.
// istioHTTPSServer returns the 443 server of the Istio Gateway fixture.
func istioHTTPSServer(t *testing.T, ctx context.Context, dyn dynamic.Interface) map[string]any {
	t.Helper()
	gw, err := dyn.Resource(e2eIstioGW).Namespace(cryptoNS).Get(ctx, "istio-edge", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	servers, _, _ := unstructured.NestedSlice(gw.Object, "spec", "servers")
	if len(servers) != 2 {
		t.Fatalf("Istio Gateway servers changed: %v", servers)
	}
	return servers[1].(map[string]any)
}

// traefikOptionPatched checks both approved Traefik plans landed on TLSOption
// default and kept the fields they do not name.
func traefikOptionPatched(t *testing.T, ctx context.Context, dyn dynamic.Interface) {
	t.Helper()
	opt, err := dyn.Resource(e2eTLSOpt).Namespace(cryptoNS).Get(ctx, "default", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if v, _, _ := unstructured.NestedString(opt.Object, "spec", "minVersion"); v != "VersionTLS13" {
		t.Errorf("approved Traefik plan: minVersion is %q, want VersionTLS13", v)
	}
	if c, _, _ := unstructured.NestedStringSlice(opt.Object, "spec", "curvePreferences"); strings.Join(c, ",") != "X25519MLKEM768,CurveP256,X25519" {
		t.Errorf("approved Traefik plan: curvePreferences is %v", c)
	}
	if sni, _, _ := unstructured.NestedBool(opt.Object, "spec", "sniStrict"); !sni {
		t.Error("merge patch dropped sniStrict")
	}
}

func installCryptoFixture(t *testing.T, ctx context.Context, client kubernetes.Interface, dyn dynamic.Interface) {
	t.Helper()
	for _, gvr := range cryptoCRDs {
		ensureSchemalessCRD(t, ctx, dyn, gvr, cryptoKinds[gvr], gvr != e2eClassGVR)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_ = client.CoreV1().Namespaces().Delete(bg, cryptoNS, metav1.DeleteOptions{})
		for _, gvr := range cryptoCRDs {
			_ = dyn.Resource(crdGVR).Delete(bg, gvr.Resource+"."+gvr.Group, metav1.DeleteOptions{})
		}
	})

	if _, err := client.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: cryptoNS}}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "manual-tls", Namespace: cryptoNS},
		Type:       corev1.SecretTypeTLS,
		Data:       soonExpiringTLS(t),
	}
	if _, err := client.CoreV1().Secrets(cryptoNS).Create(ctx, secret, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}

	objs := map[schema.GroupVersionResource]map[string]any{
		e2eCertGVR: {
			"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
			"metadata": map[string]any{"name": "api", "namespace": cryptoNS},
			"spec": map[string]any{
				"secretName": "api-tls", "duration": "8760h", "dnsNames": []any{"api.example.test"},
				"issuerRef":  map[string]any{"name": "selfsigned", "kind": "Issuer"},
				"privateKey": map[string]any{"rotationPolicy": "Never"},
			},
		},
		e2eGwGVR: {
			"apiVersion": "gateway.networking.k8s.io/v1", "kind": "Gateway",
			"metadata": map[string]any{"name": "web", "namespace": cryptoNS},
			"spec": map[string]any{
				"gatewayClassName": "example",
				"listeners":        []any{map[string]any{"name": "http", "port": int64(80), "protocol": "HTTP"}},
			},
		},
		e2ePeerGVR: {
			"apiVersion": "security.istio.io/v1", "kind": "PeerAuthentication",
			"metadata": map[string]any{"name": "default", "namespace": cryptoNS},
			"spec":     map[string]any{"mtls": map[string]any{"mode": "PERMISSIVE"}},
		},
	}
	for gvr, o := range objs {
		createFixture(t, ctx, dyn.Resource(gvr).Namespace(cryptoNS), o)
	}
	// An Envoy Gateway-run Gateway with an HTTPS listener and no ClientTrafficPolicy.
	// No proxy pods exist, so the Envoy version is unknown (no key-exchange plan).
	createFixture(t, ctx, dyn.Resource(e2eClassGVR), map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "GatewayClass",
		"metadata": map[string]any{"name": "kprompt-e2e-eg"},
		"spec":     map[string]any{"controllerName": "gateway.envoyproxy.io/gatewayclass-controller"},
	})
	createFixture(t, ctx, dyn.Resource(e2eGwGVR).Namespace(cryptoNS), map[string]any{
		"apiVersion": "gateway.networking.k8s.io/v1", "kind": "Gateway",
		"metadata": map[string]any{"name": "edge", "namespace": cryptoNS},
		"spec": map[string]any{
			"gatewayClassName": "kprompt-e2e-eg",
			"listeners":        []any{map[string]any{"name": "https", "port": int64(443), "protocol": "HTTPS"}},
		},
	})
	// An Istio Gateway with a plain server first and a TLS-terminating server second,
	// so the plan must address and pin server index 1. No istiod pods exist, so the
	// Istio version is unknown (no key-exchange plan).
	createFixture(t, ctx, dyn.Resource(e2eIstioGW).Namespace(cryptoNS), map[string]any{
		"apiVersion": "networking.istio.io/v1", "kind": "Gateway",
		"metadata": map[string]any{"name": "istio-edge", "namespace": cryptoNS},
		"spec": map[string]any{
			"selector": map[string]any{"istio": "ingressgateway"},
			"servers": []any{
				map[string]any{"port": map[string]any{"number": int64(80), "name": "http", "protocol": "HTTP"}, "hosts": []any{"*"}},
				map[string]any{"port": map[string]any{"number": int64(443), "name": "https", "protocol": "HTTPS"}, "hosts": []any{"*"},
					"tls": map[string]any{"mode": "SIMPLE", "credentialName": "edge-tls"}},
			},
		},
	})
	traefikFixture(t, ctx, client, dyn)
	contourFixture(t, ctx, client, dyn)
}

// contourFixture adds a TLS HTTPProxy with Contour's default minimum and an
// Envoy pod as Contour's example manifests run it (Envoy 1.38.9 with a Contour
// shutdown-manager), which predates the hybrid default. Like the Traefik pod, it
// is never scheduled.
func contourFixture(t *testing.T, ctx context.Context, client kubernetes.Interface, dyn dynamic.Interface) {
	t.Helper()
	createFixture(t, ctx, dyn.Resource(e2eProxy).Namespace(cryptoNS), map[string]any{
		"apiVersion": "projectcontour.io/v1", "kind": "HTTPProxy",
		"metadata": map[string]any{"name": "shop", "namespace": cryptoNS},
		"spec": map[string]any{
			"virtualhost": map[string]any{"fqdn": "shop.example.com", "tls": map[string]any{"secretName": "edge-tls"}},
			"routes":      []any{map[string]any{"services": []any{map[string]any{"name": "shop", "port": int64(80)}}}},
		},
	})
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "envoy", Namespace: cryptoNS, Labels: map[string]string{"app": "envoy"}},
		Spec: corev1.PodSpec{
			NodeSelector: map[string]string{"kprompt-e2e/never": "true"},
			Containers: []corev1.Container{
				{Name: "shutdown-manager", Image: "ghcr.io/projectcontour/contour:v1.33.8"},
				{Name: "envoy", Image: "docker.io/envoyproxy/envoy:distroless-v1.38.9"},
			},
		},
	}
	if _, err := client.CoreV1().Pods(cryptoNS).Create(ctx, pod, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

// traefikFixture adds a Traefik TLSOption default with a classical curve list and
// a Traefik v3.5.0 pod. The pod's nodeSelector matches no node: kprompt only
// reads its image tag, so nothing is scheduled or pulled.
func traefikFixture(t *testing.T, ctx context.Context, client kubernetes.Interface, dyn dynamic.Interface) {
	t.Helper()
	createFixture(t, ctx, dyn.Resource(e2eTLSOpt).Namespace(cryptoNS), map[string]any{
		"apiVersion": "traefik.io/v1alpha1", "kind": "TLSOption",
		"metadata": map[string]any{"name": "default", "namespace": cryptoNS},
		"spec":     map[string]any{"curvePreferences": []any{"CurveP256", "X25519"}, "sniStrict": true},
	})
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "traefik", Namespace: cryptoNS, Labels: map[string]string{"app.kubernetes.io/name": "traefik"}},
		Spec: corev1.PodSpec{
			NodeSelector: map[string]string{"kprompt-e2e/never": "true"},
			Containers:   []corev1.Container{{Name: "traefik", Image: "traefik:v3.5.0"}},
		},
	}
	if _, err := client.CoreV1().Pods(cryptoNS).Create(ctx, pod, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

func createFixture(t *testing.T, ctx context.Context, res dynamic.ResourceInterface, o map[string]any) {
	t.Helper()
	u := &unstructured.Unstructured{Object: o}
	if _, err := res.Create(ctx, u, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("create %s: %v", u.GetKind(), err)
	}
}

// ensureSchemalessCRD installs a CRD whose spec accepts any fields, standing in
// for the real cert-manager / Gateway API / Istio / Envoy Gateway CRDs.
func ensureSchemalessCRD(t *testing.T, ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, kind string, namespaced bool) {
	t.Helper()
	name := gvr.Resource + "." + gvr.Group
	scope := "Cluster"
	if namespaced {
		scope = "Namespaced"
	}
	meta := map[string]any{"name": name}
	if strings.HasSuffix(gvr.Group, ".k8s.io") {
		// Protected groups need the approval annotation the real Gateway API CRDs carry.
		meta["annotations"] = map[string]any{"api-approved.kubernetes.io": "https://github.com/kubernetes-sigs/gateway-api/pull/891"}
	}
	crd := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1",
		"kind":       "CustomResourceDefinition",
		"metadata":   meta,
		"spec": map[string]any{
			"group": gvr.Group,
			"names": map[string]any{
				"plural": gvr.Resource, "singular": strings.ToLower(kind), "kind": kind, "listKind": kind + "List",
			},
			"scope": scope,
			"versions": []any{map[string]any{
				"name": gvr.Version, "served": true, "storage": true,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"spec":   map[string]any{"type": "object", "x-kubernetes-preserve-unknown-fields": true},
						"status": map[string]any{"type": "object", "x-kubernetes-preserve-unknown-fields": true},
					},
				}},
			}},
		},
	}}
	if _, err := dyn.Resource(crdGVR).Create(ctx, crd, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("create CRD %s: %v", name, err)
	}
	err := wait.PollUntilContextTimeout(ctx, time.Second, 60*time.Second, true, func(ctx context.Context) (bool, error) {
		got, err := dyn.Resource(crdGVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, nil
		}
		conds, _, _ := unstructured.NestedSlice(got.Object, "status", "conditions")
		for _, c := range conds {
			if m, ok := c.(map[string]any); ok && m["type"] == "Established" && m["status"] == "True" {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("CRD %s not established: %v", name, err)
	}
	// The API server needs a moment after Established before the resource is served.
	_ = wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		_, err := dyn.Resource(gvr).Namespace(cryptoNS).List(ctx, metav1.ListOptions{Limit: 1})
		return err == nil, nil
	})
}

// soonExpiringTLS returns a throwaway self-signed key pair whose certificate
// expires in 5 days. The key is real PEM so the test can prove it never reaches
// kprompt's output.
func soonExpiringTLS(t *testing.T) map[string][]byte {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(42),
		Subject:      pkix.Name{CommonName: "manual.example.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(5 * 24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return map[string][]byte{
		corev1.TLSCertKey:       pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		corev1.TLSPrivateKeyKey: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
	}
}
