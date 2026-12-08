package pipeline

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/kprompt/kprompt/internal/config"
	"github.com/kprompt/kprompt/internal/llm"
)

var testCertGVR = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}

func cryptoDynamic(t *testing.T) *dynamicfake.FakeDynamicClient {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		testCertGVR: "CertificateList",
		{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}:                "GatewayList",
		{Group: "security.istio.io", Version: "v1", Resource: "peerauthentications"}:             "PeerAuthenticationList",
		{Group: "security.istio.io", Version: "v1beta1", Resource: "peerauthentications"}:        "PeerAuthenticationList",
		{Group: "aquasecurity.github.io", Version: "v1alpha1", Resource: "vulnerabilityreports"}: "VulnerabilityReportList",
		{Group: "networking.istio.io", Version: "v1", Resource: "gateways"}:                      "GatewayList",
		{Group: "traefik.io", Version: "v1alpha1", Resource: "tlsoptions"}:                       "TLSOptionList",
		{Group: "projectcontour.io", Version: "v1", Resource: "httpproxies"}:                     "HTTPProxyList",
	})
	cert := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
		"metadata": map[string]any{"name": "api", "namespace": "payments"},
		"spec":     map[string]any{"secretName": "api-tls", "duration": "8760h", "privateKey": map[string]any{"rotationPolicy": "Never"}},
	}}
	if err := dyn.Tracker().Create(testCertGVR, cert, "payments"); err != nil {
		t.Fatal(err)
	}
	return dyn
}

func certSpec(t *testing.T, dyn *dynamicfake.FakeDynamicClient) (string, string) {
	t.Helper()
	got, err := dyn.Resource(testCertGVR).Namespace("payments").Get(context.Background(), "api", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d, _, _ := unstructured.NestedString(got.Object, "spec", "duration")
	r, _, _ := unstructured.NestedString(got.Object, "spec", "privateKey", "rotationPolicy")
	return d, r
}

// A crypto inventory offers the cert-manager migration as its own approve-gated
// plan; nothing changes until the user approves, and the result is read back.
func TestPipelineCryptoMigrationApproveGated(t *testing.T) {
	for _, approve := range []bool{false, true} {
		dyn := cryptoDynamic(t)
		var out bytes.Buffer
		err := RunWith(context.Background(), config.Resolved{
			Namespace: "default",
			Prompt:    "crypto audit payments namespace",
		}, &out, Deps{
			Provider: llm.AuditStub("payments", false),
			Client:   fake.NewSimpleClientset(),
			Dynamic:  dyn,
			Confirm:  func(io.Writer) (bool, error) { return approve, nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if !strings.Contains(got, "Suggested migration (requires approval)") || !strings.Contains(got, "spec.duration: 8760h → 2160h0m0s") {
			t.Fatalf("approve=%v: migration plan not offered:\n%s", approve, got)
		}
		d, r := certSpec(t, dyn)
		if !approve {
			if d != "8760h" || r != "Never" {
				t.Fatalf("declined plan changed the Certificate: %s %s", d, r)
			}
			continue
		}
		if d != "2160h0m0s" || r != "Always" {
			t.Fatalf("approved plan not applied: %s %s\n%s", d, r, got)
		}
		if !strings.Contains(got, "✓ verified Certificate payments/api") {
			t.Fatalf("missing read-back verify:\n%s", got)
		}
	}
}

// JSON / MCP mode stays read-only: no plan is offered or applied.
func TestPipelineCryptoMigrationJSONReadOnly(t *testing.T) {
	dyn := cryptoDynamic(t)
	var out bytes.Buffer
	err := RunWith(context.Background(), config.Resolved{
		Namespace: "default",
		Prompt:    "crypto audit payments namespace",
		Output:    "json",
		Approve:   true,
	}, &out, Deps{
		Provider: llm.AuditStub("payments", false),
		Client:   fake.NewSimpleClientset(),
		Dynamic:  dyn,
	})
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := certSpec(t, dyn); d != "8760h" {
		t.Fatalf("json mode must not patch, duration is %s", d)
	}
	for _, a := range dyn.Actions() {
		if v := a.GetVerb(); v != "list" && v != "get" {
			t.Fatalf("json mode must be read-only, saw %s", v)
		}
	}
}
