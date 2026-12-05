package pipeline

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kprompt/kprompt/internal/config"
	"github.com/kprompt/kprompt/internal/llm"
)

func expiredCertPEM(t *testing.T) []byte {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(7),
		Subject:      pkix.Name{CommonName: "old.example"},
		NotBefore:    time.Now().AddDate(-1, 0, 0),
		NotAfter:     time.Now().AddDate(0, 0, -2),
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// The model may label "crypto audit" as a workload audit; normalization must route
// it to the read-only crypto inventory, scoped to the named namespace.
func TestPipelineCryptoAuditReadOnly(t *testing.T) {
	ns := "payments"
	client := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "old-tls", Namespace: ns},
		Type:       corev1.SecretTypeTLS,
		Data: map[string][]byte{
			corev1.TLSCertKey:       expiredCertPEM(t),
			corev1.TLSPrivateKeyKey: []byte("-----BEGIN PRIVATE KEY-----\nSHOULD-NEVER-APPEAR\n-----END PRIVATE KEY-----\n"),
		},
	})
	var out bytes.Buffer
	err := RunWith(context.Background(), config.Resolved{
		Namespace: "default",
		Prompt:    "crypto audit payments namespace",
		Output:    "json",
	}, &out, Deps{
		Provider: llm.AuditStub(ns, false),
		Client:   client,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, `"intent":"crypto"`) {
		t.Fatalf("expected crypto intent in PlanResult:\n%s", got)
	}
	if !strings.Contains(got, "Crypto.TLSSecretExpired") {
		t.Fatalf("expected expired TLS secret finding:\n%s", got)
	}
	if strings.Contains(got, "SHOULD-NEVER-APPEAR") {
		t.Fatal("private key material leaked into output")
	}
	for _, a := range client.Actions() {
		if v := a.GetVerb(); v != "list" && v != "get" && v != "watch" {
			t.Fatalf("crypto audit must be read-only, saw %s %s", v, a.GetResource().Resource)
		}
		if a.GetNamespace() != "" && a.GetNamespace() != ns {
			t.Fatalf("scan left the requested namespace: %s %s in %q", a.GetVerb(), a.GetResource().Resource, a.GetNamespace())
		}
	}
}

// --probe flows from config to the analyzer. With no edge endpoints nothing is dialed
// and the scan says so instead of staying silent.
func TestPipelineCryptoProbeOptIn(t *testing.T) {
	for _, probe := range []bool{false, true} {
		var out bytes.Buffer
		err := RunWith(context.Background(), config.Resolved{
			Namespace: "default",
			Prompt:    "crypto audit payments namespace",
			Output:    "json",
			Probe:     probe,
		}, &out, Deps{
			Provider: llm.AuditStub("payments", false),
			Client:   fake.NewSimpleClientset(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), "Crypto.ProbeNoEndpoints"); got != probe {
			t.Fatalf("probe=%v: ProbeNoEndpoints present=%v\n%s", probe, got, out.String())
		}
	}
}
