package cryptoaudit

import (
	"context"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kprompt/kprompt/internal/cluster"
	"github.com/kprompt/kprompt/internal/incident"
)

// Checks 6–8 of CRYPTO-AUDIT.md (CR-004): service mesh mTLS, etcd encryption at
// rest, and crypto-library CVEs from scanner reports. Every area that cannot be
// read is reported under degraded; nothing is guessed.

var (
	peerAuthGVR        = schema.GroupVersionResource{Group: "security.istio.io", Version: "v1", Resource: "peerauthentications"}
	peerAuthV1beta1GVR = schema.GroupVersionResource{Group: "security.istio.io", Version: "v1beta1", Resource: "peerauthentications"}
	vulnReportGVR      = schema.GroupVersionResource{Group: "aquasecurity.github.io", Version: "v1alpha1", Resource: "vulnerabilityreports"}
)

const (
	istioRootNamespace       = "istio-system"
	linkerdNamespace         = "linkerd"
	linkerdIssuerSecret      = "linkerd-identity-issuer"
	linkerdTrustRootsCM      = "linkerd-identity-trust-roots"
	encryptionProviderFlag   = "--encryption-provider-config"
	apiServerPodSelector     = "component=kube-apiserver"
	maxCVEsInMessage         = 5
	degradedEncryptionAtRest = "encryption-at-rest"
	degradedImageCrypto      = "image-crypto-libraries"
)

// istioMTLS flags PeerAuthentications that allow or disable plaintext, and a
// mesh-wide default that is not STRICT. It is silent when Istio is not installed.
func (s *scan) istioMTLS(ctx context.Context) {
	if s.a.Dynamic == nil {
		return // already degraded by the cert-manager check
	}
	list, err := s.a.Dynamic.Resource(peerAuthGVR).Namespace(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	if apierrors.IsNotFound(err) {
		list, err = s.a.Dynamic.Resource(peerAuthV1beta1GVR).Namespace(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	}
	if s.optionalListErr(err, "istio-mtls") {
		return
	}
	meshStrict := false
	for i := range list.Items {
		pa := &list.Items[i]
		mode, _, _ := unstructured.NestedString(pa.Object, "spec", "mtls", "mode")
		mode = strings.ToUpper(mode)
		_, hasSelector, _ := unstructured.NestedMap(pa.Object, "spec", "selector")
		if pa.GetNamespace() == istioRootNamespace && !hasSelector && mode == "STRICT" {
			meshStrict = true
		}
		r := &incident.ResourceRef{APIVersion: pa.GetAPIVersion(), Kind: "PeerAuthentication", Name: pa.GetName(), Namespace: pa.GetNamespace()}
		scope := "namespace " + pa.GetNamespace()
		if hasSelector {
			scope = "selected workloads in " + pa.GetNamespace()
		}
		switch mode {
		case "DISABLE":
			s.add("Crypto.MeshMTLSDisabled", incident.SeverityHigh,
				fmt.Sprintf("PeerAuthentication %s/%s disables mTLS", pa.GetNamespace(), pa.GetName()),
				fmt.Sprintf("mtls.mode is DISABLE for %s: sidecar traffic is plaintext", scope),
				r, "Disabled")
		case "PERMISSIVE":
			s.add("Crypto.MeshMTLSPermissive", incident.SeverityMedium,
				fmt.Sprintf("PeerAuthentication %s/%s accepts plaintext", pa.GetNamespace(), pa.GetName()),
				fmt.Sprintf("mtls.mode is PERMISSIVE for %s: plaintext connections are still accepted; use STRICT once all clients have sidecars", scope),
				r, "Permissive")
		}
		if ports := disabledPorts(pa); len(ports) > 0 {
			s.add("Crypto.MeshMTLSDisabled", incident.SeverityHigh,
				fmt.Sprintf("PeerAuthentication %s/%s disables mTLS on some ports", pa.GetNamespace(), pa.GetName()),
				"portLevelMtls is DISABLE for port(s) "+strings.Join(ports, ", "),
				r, "Disabled")
		}
	}
	if s.ns == "" && !meshStrict && list.GetContinue() == "" && s.istioInstalled(ctx) {
		s.add("Crypto.MeshMTLSPermissiveDefault", incident.SeverityMedium,
			"Istio mesh-wide mTLS is not STRICT",
			fmt.Sprintf("no selector-less STRICT PeerAuthentication in %s, so the mesh default is PERMISSIVE and plaintext is accepted", istioRootNamespace),
			ref("Namespace", istioRootNamespace, ""), "Permissive")
	}
}

// istioInstalled reports whether istiod's mesh ConfigMap exists. PeerAuthentication
// CRDs can outlive an uninstall, so the CRD alone is not enough.
func (s *scan) istioInstalled(ctx context.Context) bool {
	_, err := s.a.Client.CoreV1().ConfigMaps(istioRootNamespace).Get(ctx, "istio", metav1.GetOptions{})
	return err == nil
}

func disabledPorts(pa *unstructured.Unstructured) []string {
	ports, _, _ := unstructured.NestedMap(pa.Object, "spec", "portLevelMtls")
	var out []string
	for port, v := range ports {
		m, ok := v.(map[string]any)
		if ok && strings.EqualFold(fmt.Sprint(m["mode"]), "DISABLE") {
			out = append(out, port)
		}
	}
	sort.Strings(out)
	return out
}

// linkerdIdentity checks the Linkerd identity issuer certificate and trust anchor.
// Cluster-wide, or when the scan is scoped to the linkerd namespace.
func (s *scan) linkerdIdentity(ctx context.Context) {
	if s.ns != "" && s.ns != linkerdNamespace {
		return
	}
	sec, err := s.a.Client.CoreV1().Secrets(linkerdNamespace).Get(ctx, linkerdIssuerSecret, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		return // Linkerd not installed
	case err != nil:
		s.degrade("linkerd-identity")
		return
	}
	crt := sec.Data[corev1.TLSCertKey]
	if len(crt) == 0 {
		crt = sec.Data["crt.pem"] // older Linkerd releases
	}
	r := &incident.ResourceRef{APIVersion: "v1", Kind: "Secret", Name: sec.Name, Namespace: sec.Namespace}
	s.linkerdCert(crt, "Crypto.LinkerdIssuerCert", "Linkerd identity issuer certificate", r)

	cm, err := s.a.Client.CoreV1().ConfigMaps(linkerdNamespace).Get(ctx, linkerdTrustRootsCM, metav1.GetOptions{})
	if err != nil {
		return
	}
	cr := &incident.ResourceRef{APIVersion: "v1", Kind: "ConfigMap", Name: cm.Name, Namespace: cm.Namespace}
	s.linkerdCert([]byte(cm.Data["ca-bundle.crt"]), "Crypto.LinkerdTrustAnchor", "Linkerd trust anchor", cr)
}

func (s *scan) linkerdCert(pemData []byte, codePrefix, what string, r *incident.ResourceRef) {
	if len(pemData) == 0 {
		return
	}
	cert, err := parseFirstCert(pemData)
	if err != nil {
		s.degrade("linkerd-identity")
		return
	}
	info := describeCert(cert)
	s.countKey(info.Label())
	s.add(codePrefix, incident.SeverityInfo, what,
		fmt.Sprintf("%s · valid until %s", info.Label(), info.NotAfter.Format("2006-01-02")),
		r, "Inventory")
	s.certExpiry(codePrefix, what, info, r)
}

// encryptionAtRest reads the kube-apiserver static pod flags when the control
// plane is visible (kubeadm, kind, self-managed). Managed control planes do not
// expose it, so the area is reported as unknown rather than guessed.
func (s *scan) encryptionAtRest(ctx context.Context) {
	pods, err := s.a.Client.CoreV1().Pods(metav1.NamespaceSystem).List(ctx, metav1.ListOptions{LabelSelector: apiServerPodSelector, Limit: 10})
	if err != nil || len(pods.Items) == 0 {
		s.degrade(degradedEncryptionAtRest)
		s.add("Crypto.EncryptionAtRestUnknown", incident.SeverityInfo,
			"Secrets encryption at rest could not be checked",
			"The kube-apiserver pods are not visible (managed control plane or no permission). Check your provider's setting: EKS envelope encryption, GKE application-layer secrets encryption, AKS KMS etcd encryption, or --encryption-provider-config on self-managed control planes",
			nil, "Unknown")
		return
	}
	pod := &pods.Items[0]
	r := &incident.ResourceRef{APIVersion: "v1", Kind: "Pod", Name: pod.Name, Namespace: pod.Namespace}
	if path, ok := encryptionConfigPath(pod); ok {
		s.add("Crypto.EncryptionAtRestConfigured", incident.SeverityInfo,
			"Secrets encryption at rest is configured",
			fmt.Sprintf("kube-apiserver uses %s=%s. The providers in that file are not readable through the API: make sure the first one is kms (v2), aesgcm, aescbc or secretbox, not identity", encryptionProviderFlag, path),
			r, "Configured")
		return
	}
	s.add("Crypto.SecretsNotEncryptedAtRest", incident.SeverityMedium,
		"Secrets are not encrypted at rest",
		fmt.Sprintf("kube-apiserver runs without %s, so Secrets are stored in etcd unencrypted (base64 only). Anyone with etcd or backup access can read them", encryptionProviderFlag),
		r, "NotEncrypted")
}

func encryptionConfigPath(pod *corev1.Pod) (string, bool) {
	for _, c := range pod.Spec.Containers {
		args := append(append([]string{}, c.Command...), c.Args...)
		for i, a := range args {
			switch {
			case strings.HasPrefix(a, encryptionProviderFlag+"="):
				return strings.TrimPrefix(a, encryptionProviderFlag+"="), true
			case a == encryptionProviderFlag && i+1 < len(args):
				return args[i+1], true
			}
		}
	}
	return "", false
}

// cryptoLibraryPrefixes match scanner package names of TLS / crypto libraries.
var cryptoLibraryPrefixes = []string{
	"openssl", "libssl", "libcrypto", "gnutls", "libgnutls", "nss", "libnss3",
	"libgcrypt", "boringssl", "mbedtls", "libmbedtls", "wolfssl", "libsodium",
	"golang.org/x/crypto", "org.bouncycastle", "cryptography", "pycryptodome",
	"node-forge", "jsrsasign",
}

func isCryptoLibrary(pkg, title string) bool {
	p := strings.ToLower(pkg)
	if p == "stdlib" {
		// Go standard library CVEs cover many packages; keep only crypto ones.
		return strings.Contains(strings.ToLower(title), "crypto/")
	}
	for _, prefix := range cryptoLibraryPrefixes {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// imageCryptoLibraries reads Trivy Operator VulnerabilityReports and flags
// workloads with known CVEs in TLS / crypto libraries. kprompt does not scan
// images itself: without reports the area is degraded.
func (s *scan) imageCryptoLibraries(ctx context.Context) {
	if s.a.Dynamic == nil {
		s.degrade(degradedImageCrypto)
		return
	}
	list, err := s.a.Dynamic.Resource(vulnReportGVR).Namespace(s.ns).List(ctx, metav1.ListOptions{Limit: cluster.DefaultReadLimit})
	if err != nil {
		s.degrade(degradedImageCrypto) // CRD missing (no scanner) or forbidden
		return
	}
	if list.GetContinue() != "" {
		s.degrade(fmt.Sprintf("%s (first %d reports only)", degradedImageCrypto, cluster.DefaultReadLimit))
	}
	for i := range list.Items {
		s.vulnReport(&list.Items[i])
	}
}

func (s *scan) vulnReport(rep *unstructured.Unstructured) {
	vulns, _, _ := unstructured.NestedSlice(rep.Object, "report", "vulnerabilities")
	var hits []string
	worst := incident.SeverityLow
	for _, v := range vulns {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		pkg, title := fmt.Sprint(m["resource"]), fmt.Sprint(m["title"])
		if !isCryptoLibrary(pkg, title) {
			continue
		}
		sev := scannerSeverity(fmt.Sprint(m["severity"]))
		if severityRank(sev) > severityRank(worst) {
			worst = sev
		}
		hit := fmt.Sprintf("%s %s", pkg, m["vulnerabilityID"])
		if fixed, _ := m["fixedVersion"].(string); fixed != "" {
			hit += " (fixed in " + fixed + ")"
		}
		hits = append(hits, hit)
	}
	if len(hits) == 0 {
		return
	}
	labels := rep.GetLabels()
	kind, name := labels["trivy-operator.resource.kind"], labels["trivy-operator.resource.name"]
	if kind == "" || name == "" {
		kind, name = "VulnerabilityReport", rep.GetName()
	}
	container := labels["trivy-operator.container.name"]
	r := &incident.ResourceRef{Kind: kind, Name: name, Namespace: rep.GetNamespace()}
	shown, more := hits, ""
	if len(shown) > maxCVEsInMessage {
		more = fmt.Sprintf(" and %d more", len(shown)-maxCVEsInMessage)
		shown = shown[:maxCVEsInMessage]
	}
	where := fmt.Sprintf("%s %s/%s", kind, rep.GetNamespace(), name)
	if container != "" {
		where += " container " + container
	}
	s.add("Crypto.ImageCryptoLibraryCVE", worst,
		fmt.Sprintf("%s ships crypto libraries with known CVEs", where),
		fmt.Sprintf("%d crypto-library CVE(s) from Trivy Operator: %s%s. Rebuild the image on a patched base", len(hits), strings.Join(shown, ", "), more),
		r, "CryptoCVE")
}

func scannerSeverity(s string) string {
	switch strings.ToUpper(s) {
	case "CRITICAL", "HIGH":
		return incident.SeverityHigh
	case "MEDIUM":
		return incident.SeverityMedium
	default:
		return incident.SeverityLow
	}
}
