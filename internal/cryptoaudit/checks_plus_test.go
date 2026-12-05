package cryptoaudit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/kprompt/kprompt/internal/incident"
)

func apiServerPod(args ...string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "kube-apiserver-cp", Namespace: "kube-system", Labels: map[string]string{"component": "kube-apiserver"}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name:    "kube-apiserver",
			Command: append([]string{"kube-apiserver"}, args...),
		}}},
	}
}

func peerAuth(name, ns, mode string, selector bool, ports map[string]string) *unstructured.Unstructured {
	spec := map[string]any{}
	if mode != "" {
		spec["mtls"] = map[string]any{"mode": mode}
	}
	if selector {
		spec["selector"] = map[string]any{"matchLabels": map[string]any{"app": "legacy"}}
	}
	if len(ports) > 0 {
		pl := map[string]any{}
		for p, m := range ports {
			pl[p] = map[string]any{"mode": m}
		}
		spec["portLevelMtls"] = pl
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "security.istio.io/v1",
		"kind":       "PeerAuthentication",
		"metadata":   map[string]any{"name": name, "namespace": ns},
		"spec":       spec,
	}}
}

type vuln struct{ pkg, id, sev, fixed, title string }

func vulnReport(name, ns, kind, workload string, vulns ...vuln) *unstructured.Unstructured {
	list := make([]any, 0, len(vulns))
	for _, v := range vulns {
		list = append(list, map[string]any{
			"resource": v.pkg, "vulnerabilityID": v.id, "severity": v.sev,
			"fixedVersion": v.fixed, "title": v.title, "installedVersion": "1.0",
		})
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "aquasecurity.github.io/v1alpha1",
		"kind":       "VulnerabilityReport",
		"metadata": map[string]any{"name": name, "namespace": ns, "labels": map[string]any{
			"trivy-operator.resource.kind": kind, "trivy-operator.resource.name": workload, "trivy-operator.container.name": "app",
		}},
		"report": map[string]any{"vulnerabilities": list},
	}}
}

func runPlus(t *testing.T, req Request, client *fake.Clientset, objs ...*unstructured.Unstructured) incident.Investigation {
	t.Helper()
	a := &Analyzer{
		Client:         client,
		Dynamic:        newDynamic(objs...),
		ProbeAPIServer: probeReturning(TLSObservation{}, errors.New("skip")),
		Now:            func() time.Time { return testNow },
	}
	inv, err := a.Run(context.Background(), req)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := incident.ValidateInvestigation(inv); err != nil {
		t.Fatalf("invalid investigation: %v", err)
	}
	return inv
}

func findingsWithCode(inv incident.Investigation, code string) []incident.Finding {
	var out []incident.Finding
	for _, f := range inv.Findings {
		if f.Code == code {
			out = append(out, f)
		}
	}
	return out
}

func hasDegraded(inv incident.Investigation, area string) bool {
	for _, d := range inv.Degraded {
		if d == area {
			return true
		}
	}
	return false
}

func TestIstioMTLS(t *testing.T) {
	istioCM := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "istio", Namespace: istioRootNamespace}}
	t.Run("permissive, disabled and default", func(t *testing.T) {
		inv := runPlus(t, Request{}, fake.NewSimpleClientset(istioCM),
			peerAuth("default", "payments", "PERMISSIVE", false, nil),
			peerAuth("legacy", "shop", "DISABLE", true, nil),
			peerAuth("metrics", "shop", "STRICT", false, map[string]string{"9090": "DISABLE", "8080": "STRICT"}),
			peerAuth("inherit", "billing", "", false, nil),
		)
		got := codes(inv)
		if got["Crypto.MeshMTLSPermissive"] != 1 || got["Crypto.MeshMTLSDisabled"] != 2 || got["Crypto.MeshMTLSPermissiveDefault"] != 1 {
			t.Fatalf("istio findings: %v", got)
		}
		for _, f := range findingsWithCode(inv, "Crypto.MeshMTLSDisabled") {
			if strings.Contains(f.Message, "port") && !strings.Contains(f.Message, "9090") {
				t.Errorf("port-level finding should name port 9090: %s", f.Message)
			}
		}
	})
	t.Run("strict mesh default", func(t *testing.T) {
		inv := runPlus(t, Request{}, fake.NewSimpleClientset(istioCM),
			peerAuth("default", istioRootNamespace, "STRICT", false, nil))
		if got := codes(inv); got["Crypto.MeshMTLSPermissiveDefault"] != 0 || got["Crypto.MeshMTLSPermissive"] != 0 {
			t.Fatalf("strict mesh should not be flagged: %v", got)
		}
	})
	t.Run("CRD left over without istiod", func(t *testing.T) {
		inv := runPlus(t, Request{}, fake.NewSimpleClientset())
		if got := codes(inv); got["Crypto.MeshMTLSPermissiveDefault"] != 0 {
			t.Fatalf("no istio ConfigMap: mesh default must not be flagged: %v", got)
		}
	})
	t.Run("namespace scope skips mesh default", func(t *testing.T) {
		inv := runPlus(t, Request{Namespace: "payments"}, fake.NewSimpleClientset(istioCM),
			peerAuth("default", "payments", "PERMISSIVE", false, nil))
		if got := codes(inv); got["Crypto.MeshMTLSPermissive"] != 1 || got["Crypto.MeshMTLSPermissiveDefault"] != 0 {
			t.Fatalf("namespace scope: %v", got)
		}
	})
}

func TestIstioFallsBackToV1beta1(t *testing.T) {
	dyn := newDynamic()
	dyn.PrependReactor("list", "peerauthentications", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetResource().Version == "v1" {
			return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "peerauthentications"}, "")
		}
		return false, nil, nil
	})
	a := &Analyzer{Client: fake.NewSimpleClientset(), Dynamic: dyn, Now: func() time.Time { return testNow }}
	inv, err := a.Run(context.Background(), Request{Namespace: "default"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if hasDegraded(inv, "istio-mtls") {
		t.Fatalf("v1beta1 fallback should not degrade: %v", inv.Degraded)
	}
	var versions []string
	for _, act := range dyn.Actions() {
		if act.GetResource().Resource == "peerauthentications" {
			versions = append(versions, act.GetResource().Version)
		}
	}
	if fmt.Sprint(versions) != "[v1 v1beta1]" {
		t.Fatalf("list calls = %v, want v1 then v1beta1", versions)
	}
}

func TestLinkerdIdentity(t *testing.T) {
	issuer := genCert(t, "ecdsa", 0, testNow.AddDate(0, -11, 0), testNow.AddDate(0, 0, 5))
	anchor := genCert(t, "ecdsa", 0, testNow.AddDate(-1, 0, 0), testNow.AddDate(-0, 0, -1))
	client := fake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: linkerdIssuerSecret, Namespace: linkerdNamespace},
			Type: corev1.SecretTypeTLS, Data: map[string][]byte{corev1.TLSCertKey: issuer, corev1.TLSPrivateKeyKey: []byte("TOP-SECRET-KEY-MATERIAL")}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: linkerdTrustRootsCM, Namespace: linkerdNamespace},
			Data: map[string]string{"ca-bundle.crt": string(anchor)}},
	)
	for _, req := range []Request{{}, {Namespace: linkerdNamespace}} {
		inv := runPlus(t, req, client)
		got := codes(inv)
		if got["Crypto.LinkerdIssuerCert"] != 1 || got["Crypto.LinkerdIssuerCertExpiringSoon"] != 1 || got["Crypto.LinkerdTrustAnchorExpired"] != 1 {
			t.Fatalf("scope %q linkerd findings: %v", req.Namespace, got)
		}
	}
	if got := codes(runPlus(t, Request{Namespace: "payments"}, client)); got["Crypto.LinkerdIssuerCert"] != 0 {
		t.Fatalf("other namespace should skip linkerd: %v", got)
	}
}

func TestLinkerdForbiddenDegrades(t *testing.T) {
	client := fake.NewSimpleClientset()
	client.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, linkerdIssuerSecret, errors.New("rbac"))
	})
	if inv := runPlus(t, Request{}, client); !hasDegraded(inv, "linkerd-identity") {
		t.Fatalf("degraded = %v", inv.Degraded)
	}
}

func TestEncryptionAtRest(t *testing.T) {
	cases := []struct {
		name     string
		objs     []runtime.Object
		code     string
		degraded bool
	}{
		{"flag with equals", []runtime.Object{apiServerPod("--encryption-provider-config=/etc/kubernetes/enc.yaml")}, "Crypto.EncryptionAtRestConfigured", false},
		{"flag as separate arg", []runtime.Object{apiServerPod("--encryption-provider-config", "/etc/kubernetes/enc.yaml")}, "Crypto.EncryptionAtRestConfigured", false},
		{"no flag", []runtime.Object{apiServerPod("--secure-port=6443")}, "Crypto.SecretsNotEncryptedAtRest", false},
		{"managed control plane", nil, "Crypto.EncryptionAtRestUnknown", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv := runPlus(t, Request{}, fake.NewSimpleClientset(tc.objs...))
			if got := codes(inv); got[tc.code] != 1 {
				t.Fatalf("want %s: %v", tc.code, got)
			}
			if hasDegraded(inv, degradedEncryptionAtRest) != tc.degraded {
				t.Fatalf("degraded = %v, want encryption-at-rest degraded=%v", inv.Degraded, tc.degraded)
			}
			if f := findingsWithCode(inv, "Crypto.EncryptionAtRestConfigured"); len(f) == 1 && !strings.Contains(f[0].Message, "/etc/kubernetes/enc.yaml") {
				t.Errorf("message should name the config path: %s", f[0].Message)
			}
		})
	}
	inv := runPlus(t, Request{Namespace: "payments"}, fake.NewSimpleClientset())
	if hasDegraded(inv, degradedEncryptionAtRest) || codes(inv)["Crypto.EncryptionAtRestUnknown"] != 0 {
		t.Fatalf("namespace scope must skip encryption at rest: %v", inv.Degraded)
	}
}

func TestImageCryptoLibraries(t *testing.T) {
	many := []vuln{}
	for i := 0; i < 7; i++ {
		many = append(many, vuln{"libssl3", fmt.Sprintf("CVE-2026-%04d", i), "MEDIUM", "3.0.16", ""})
	}
	inv := runPlus(t, Request{Namespace: "payments"}, fake.NewSimpleClientset(),
		vulnReport("api", "payments", "ReplicaSet", "api-7d9",
			vuln{"openssl", "CVE-2026-0001", "HIGH", "3.0.15", ""},
			vuln{"curl", "CVE-2026-0002", "CRITICAL", "8.11", ""},
			vuln{"stdlib", "CVE-2026-0003", "LOW", "1.26.6", "crypto/x509: excessive CPU"},
			vuln{"stdlib", "CVE-2026-0004", "HIGH", "1.26.6", "net/http: request smuggling"},
		),
		vulnReport("worker", "payments", "ReplicaSet", "worker-1", many...),
		vulnReport("clean", "payments", "ReplicaSet", "clean-1", vuln{"zlib", "CVE-2026-0009", "HIGH", "", ""}),
	)
	hits := findingsWithCode(inv, "Crypto.ImageCryptoLibraryCVE")
	if len(hits) != 2 {
		t.Fatalf("want 2 workloads with crypto CVEs, got %d: %v", len(hits), codes(inv))
	}
	byName := map[string]incident.Finding{}
	for _, f := range hits {
		byName[f.Evidence[0].Resource.Name] = f
	}
	api := byName["api-7d9"]
	if api.Severity != incident.SeverityHigh || !strings.Contains(api.Message, "2 crypto-library CVE(s)") ||
		strings.Contains(api.Message, "curl") || strings.Contains(api.Message, "CVE-2026-0004") || !strings.Contains(api.Message, "fixed in 3.0.15") {
		t.Errorf("api finding: %+v", api)
	}
	worker := byName["worker-1"]
	if worker.Severity != incident.SeverityMedium || !strings.Contains(worker.Message, "and 2 more") {
		t.Errorf("worker finding: %+v", worker)
	}
	if hasDegraded(inv, degradedImageCrypto) {
		t.Errorf("reports present: should not degrade: %v", inv.Degraded)
	}
}

func TestImageCryptoLibrariesWithoutScanner(t *testing.T) {
	dyn := newDynamic()
	dyn.PrependReactor("list", "vulnerabilityreports", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "vulnerabilityreports"}, "")
	})
	a := &Analyzer{Client: fake.NewSimpleClientset(), Dynamic: dyn, Now: func() time.Time { return testNow }}
	inv, err := a.Run(context.Background(), Request{Namespace: "default"})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !hasDegraded(inv, degradedImageCrypto) {
		t.Fatalf("no scanner reports must be listed as degraded: %v", inv.Degraded)
	}
}

func TestIsCryptoLibrary(t *testing.T) {
	for pkg, want := range map[string]bool{
		"openssl": true, "libssl3": true, "libcrypto3": true, "golang.org/x/crypto": true,
		"org.bouncycastle:bcprov-jdk18on": true, "cryptography": true, "curl": false, "zlib": false, "stdlib": false,
	} {
		if got := isCryptoLibrary(pkg, ""); got != want {
			t.Errorf("isCryptoLibrary(%q) = %v, want %v", pkg, got, want)
		}
	}
	if !isCryptoLibrary("stdlib", "crypto/tls: handshake panic") {
		t.Error("Go stdlib crypto/ CVE should match")
	}
}
