# Crypto inventory / post-quantum readiness

`crypto` is a read-only cryptography inventory for one cluster (CR-002 · CR-003).
It answers "which TLS versions, key exchanges and certificate keys are we running,
and what expires soon?" and emits an ADR-0014 `Investigation` with `Crypto.*`
findings. The scan itself never mutates, and it never reads or prints private
keys: only the public `tls.crt` of each Secret is parsed. In a terminal it can
then offer [migration plans](#migration-plans-approve-gated), each applied only
after you approve it.

```bash
kprompt "crypto audit"                         # cluster-wide (default)
kprompt "crypto audit payments namespace"      # one namespace
kprompt "post-quantum readiness" -o json
kprompt "which TLS versions are we using?"
kprompt "expiring certificates" -n payments
kprompt "crypto audit" --probe                 # also handshake with edge endpoints
```

It reads the API server and kubeconfig TLS, cert-manager, TLS Secrets,
Ingress / Gateway API, Istio and Linkerd mTLS, etcd encryption at rest, and
Trivy Operator reports.

Scope: cluster-wide unless `-n` is passed, the prompt names a namespace
("payments namespace", "namespace payments"), or the model extracted a namespace
other than your default. The API server, kubeconfig, encryption-at-rest and
mesh-wide default checks run only cluster-wide.

It does **not** claim "quantum-safe". The step you can take today is hybrid
ML-KEM key exchange in TLS 1.3 (`X25519MLKEM768`, default in Go 1.24+ and recent
OpenSSL); certificate signature migration (ML-DSA) is reported as inventory only.

## Checks

| Code | What it flags |
|------|----------------|
| `Crypto.APIServerTLS` | info: negotiated TLS version, key exchange, serving cert key |
| `Crypto.APIServerLegacyTLS` | API server negotiated TLS < 1.2 |
| `Crypto.APIServerTLS12` | API server negotiated TLS 1.2 (no hybrid PQ key exchange) |
| `Crypto.APIServerClassicalKeyExchange` | TLS 1.3 but a classical-only group (e.g. X25519) |
| `Crypto.APIServerCertExpired` / `…ExpiringSoon` | API server serving cert expired / < 30 days |
| `Crypto.KubeconfigClientCert` | info: kubeconfig client cert key and expiry |
| `Crypto.KubeconfigClientCertLongLived` | client cert valid for more than 366 days |
| `Crypto.KubeconfigClientCertExpired` / `…ExpiringSoon` | client cert expired / < 30 days |
| `Crypto.CertManagerLongDuration` | cert-manager `Certificate` duration over 90 days |
| `Crypto.CertManagerKeyReuse` | `privateKey.rotationPolicy: Never` |
| `Crypto.TLSSecretWeakKey` | RSA key under 2048 bits in a `kubernetes.io/tls` Secret |
| `Crypto.TLSSecretExpired` / `…ExpiringSoon` | TLS Secret cert expired / < 30 days |
| `Crypto.TLSSecretManualRotation` | TLS Secret not issued by cert-manager (confirm something else renews it) |
| `Crypto.TLSSecretUnparseable` | `tls.crt` is missing or not a certificate |
| `Crypto.IngressWithoutTLS` | Ingress with hosts but no `tls:` block |
| `Crypto.IngressNginxRetired` | ingress-nginx controller found (project retired March 2026) |
| `Crypto.IngressNginxLegacyTLS` | ingress-nginx `ssl-protocols` allows TLS 1.0/1.1 |
| `Crypto.GatewayWithoutTLS` | Gateway with HTTP/TCP listeners and no HTTPS/TLS listener |
| `Crypto.GatewayTLS12` | Envoy Gateway Gateway that terminates TLS and accepts TLS 1.2 (no ClientTrafficPolicy `tls.minVersion: "1.3"`) |
| `Crypto.GatewayLegacyTLS` | Envoy Gateway ClientTrafficPolicy with `tls.minVersion` 1.0 or 1.1 |
| `Crypto.GatewayClassicalKeyExchange` | Envoy Gateway proxy can negotiate `X25519MLKEM768` but does not offer it (Envoy 1.39, or `tls.ecdhCurves` set without it) |
| `Crypto.GatewayKeyExchangeUnsupported` | Envoy older than 1.39: no hybrid ML-KEM |
| `Crypto.GatewayKeyExchangeUnknown` | info: the Gateway's proxy pods are not visible, so the Envoy version is unknown |
| `Crypto.KeyInventory` | info: certificate key algorithms seen, with counts |
| `Crypto.MeshMTLSDisabled` | Istio `PeerAuthentication` with `DISABLE` (whole policy or a port) |
| `Crypto.MeshMTLSPermissive` | Istio `PeerAuthentication` with `PERMISSIVE` (plaintext still accepted) |
| `Crypto.MeshMTLSPermissiveDefault` | Istio installed but no selector-less `STRICT` policy in `istio-system` (cluster-wide only) |
| `Crypto.LinkerdIssuerCert` (`…Expired` / `…ExpiringSoon`) | Linkerd identity issuer cert: key, expiry |
| `Crypto.LinkerdTrustAnchor` (`…Expired` / `…ExpiringSoon`) | Linkerd trust anchor (`linkerd-identity-trust-roots`): key, expiry |
| `Crypto.SecretsNotEncryptedAtRest` | kube-apiserver runs without `--encryption-provider-config` |
| `Crypto.EncryptionAtRestConfigured` | info: the flag is set; check that the first provider is not `identity` |
| `Crypto.EncryptionAtRestUnknown` | info: API server pods not visible (managed control plane); how to check per provider |
| `Crypto.ImageCryptoLibraryCVE` | Trivy Operator `VulnerabilityReport` lists CVEs in TLS / crypto libraries (OpenSSL, GnuTLS, NSS, `golang.org/x/crypto`, Go `crypto/*`, Bouncy Castle, …) |

Missing permissions do not fail the scan: the area appears under `degraded` and
confidence drops from 0.85 to 0.7. A missing optional CRD (cert-manager, Gateway
API, Istio) just means there is nothing to check. Two areas are listed as
`degraded` when kprompt cannot see them, instead of being guessed:

- `encryption-at-rest`: the kube-apiserver pods are not visible, which is normal
  on EKS, GKE and AKS. Check the provider setting.
- `image-crypto-libraries`: no Trivy Operator `VulnerabilityReport`s. kprompt
  does not scan images itself.

## `--probe`: edge handshakes (opt-in)

With `--probe`, kprompt also completes one TLS handshake with each edge endpoint
and reports what was negotiated:

- Ingress TLS hosts: dialed at the Ingress load balancer address with the host as
  SNI, or through DNS when the Ingress has no address yet. Wildcard hosts are skipped.
- Gateway API listeners with protocol HTTPS or TLS, at the Gateway's status address.
- `LoadBalancer` Services on port 443 or 8443, or with a port named `https` / `tls`.

| Code | What it reports |
|------|-----------------|
| `Crypto.EndpointTLS` | info: TLS version, key exchange, certificate key per endpoint |
| `Crypto.EndpointLegacyTLS` | endpoint negotiated TLS < 1.2 |
| `Crypto.EndpointTLS12` | endpoint negotiated TLS 1.2 |
| `Crypto.EndpointClassicalKeyExchange` | TLS 1.3 with a classical-only group: no hybrid ML-KEM yet |
| `Crypto.EndpointCertExpired` / `…ExpiringSoon` | served certificate expired / < 30 days |
| `Crypto.ProbeUnreachable` | info: endpoints that did not complete a handshake from this machine |
| `Crypto.ProbeNoEndpoints` | info: nothing to probe |

What it does and does not do:

- Connections come from the machine running kprompt. Private load balancers and
  split DNS show up as unreachable, not as findings.
- One handshake per endpoint, 4 s timeout, at most 4 at a time and 25 in total
  (the rest is listed under `degraded`). No application data is sent.
- Certificates are verified against this machine's roots as usual. When
  verification fails (private CA, self-signed, wrong name, expired) the handshake
  is still reported, marked "not trusted here" with the reason.
- kprompt offers TLS 1.2 and 1.3 only. A server that cannot speak either is
  reported as `Crypto.EndpointLegacyTLS`. A server that prefers TLS 1.3 but still
  accepts TLS 1.0 is not detected; use a dedicated TLS scanner for that.
- In-cluster `ClusterIP` Services are not probed: reaching them would need
  port-forward (`create` on `pods/portforward`).

## Migration plans (approve-gated)

After the report, a terminal run lists follow-ups and offers each migration plan
on its own: safety check, diff, your approval, then a JSON merge patch and a
read-back of the patched fields (CR-006). Declining one plan moves on to the next.

| Finding | Plan | Risk |
|---------|------|------|
| `Crypto.CertManagerLongDuration` | Certificate `spec.duration` → 90 days; `spec.renewBefore` → 30 days when it was set longer | medium |
| `Crypto.CertManagerKeyReuse` | Certificate `spec.privateKey.rotationPolicy` → `Always` | medium |
| `Crypto.MeshMTLSPermissive` | PeerAuthentication `spec.mtls.mode` `PERMISSIVE` → `STRICT`, one plan per object | high: callers without a sidecar are refused |
| `Crypto.GatewayTLS12` / `Crypto.GatewayLegacyTLS` | Envoy Gateway ClientTrafficPolicy `spec.tls.minVersion` → `"1.3"` | high: clients that only speak TLS 1.2 are refused |
| `Crypto.GatewayClassicalKeyExchange` | Envoy Gateway ClientTrafficPolicy `spec.tls.ecdhCurves` → `X25519MLKEM768` first, then the existing groups (or `X25519`, `P-256`) | medium: clients without ML-KEM fall back to the classical groups |

All cert-manager changes are one plan; each PeerAuthentication is its own plan;
each Gateway gets up to two plans (TLS minimum, key exchange) so you can take one
without the other.

### Envoy Gateway TLS plans

Only Gateways whose GatewayClass `controllerName` is
`gateway.envoyproxy.io/gatewayclass-controller` and that terminate TLS (HTTPS, or
TLS not in `Passthrough` mode) are checked. kprompt patches the Gateway-wide
ClientTrafficPolicy (`targetRefs` or the deprecated `targetRef`, no
`sectionName`); when there is none, the plan creates `kprompt-tls-<gateway>` with
one `targetRefs` entry and only the TLS field it changes. The two plans can be
approved in either order.

The key-exchange plan has a precondition: kprompt reads the `envoy` container
image of the Gateway's proxy pods (labels `gateway.envoyproxy.io/owning-gateway-name`
and `…/owning-gateway-namespace`) and offers the plan only on Envoy 1.39, which can
negotiate `X25519MLKEM768` but does not offer it by default. Envoy 1.40+ (Envoy
Gateway v1.10) already offers it, so there is nothing to patch unless a policy's
`ecdhCurves` leaves it out. Older Envoy, or an image tag kprompt cannot read, gets
guidance instead of a plan. The proxy pods usually run in the Envoy Gateway
namespace, so a namespace-scoped scan may not see them.

No plan when the Gateway also has listener-level (`sectionName`) or
`targetSelectors` ClientTrafficPolicies, or a second Gateway-wide one: kprompt
cannot tell which one wins, so it says so and stops. A policy shared with other
Gateways is patched only after the diff names them.

After applying, `kprompt "crypto audit" --probe` shows the negotiated version and
group. It cannot show that TLS 1.2 is now refused, because kprompt itself offers
TLS 1.2 and 1.3.
Changing a Certificate's lifetime may make cert-manager renew it right away.

What kprompt will not patch:

- Certificates generated from an Ingress or Gateway (cert-manager shim): set the
  `cert-manager.io/duration`, `cert-manager.io/renew-before` and
  `cert-manager.io/private-key-rotation-policy` annotations there instead.
- The mesh-wide PeerAuthentication in `istio-system`, and `DISABLE` modes: go
  STRICT one namespace at a time, by hand for the mesh default.
- ingress-nginx: it is retired; the follow-up points to the read-only
  `migrate ingress to gateway api` recipe.
- Edge TLS policy outside Envoy Gateway (ingress-nginx, other Gateway
  implementations, LoadBalancer Services): guidance only.

The safety layer allows a merge patch only on these kinds and fields
(`spec.duration`, `spec.renewBefore`, `spec.privateKey.rotationPolicy`,
`spec.mtls.mode`, `spec.tls.minVersion`, `spec.tls.ecdhCurves`), only towards the
safer value (`Always`, `STRICT`, `"1.3"`, durations of at least 1h with
`renewBefore` shorter than `duration`, curve lists that start with
`X25519MLKEM768`, keep a classical fallback and name only known groups), on one
named object in a namespace, and never removes a field. Only a ClientTrafficPolicy
may be created, and only with its name, namespace, one Gateway target and those
TLS fields. Anything else is denied.

If a Certificate, PeerAuthentication or ClientTrafficPolicy is managed in Git or
Helm, change it there too, or your GitOps tool will revert the patch.

`-o json` and the MCP tool stay read-only: no plan is offered or applied.

The kind e2e test `TestCryptoAuditOnKind` (CR-007) runs the inventory and the
plans against a real API server (including a ClientTrafficPolicy created for an
Envoy Gateway Gateway), using minimal cert-manager, Gateway API, Envoy Gateway and
Istio CRDs without their controllers: it approves the cert-manager plan,
declines STRICT, and checks both outcomes. It does not cover what cert-manager or
istiod do after the patch.
`--approve` approves every offered plan, as with `audit`.

## MCP

Agents call `kprompt.crypto` (optional `namespace`, `context`, `probe`) and get the same
`PlanResult` JSON. Like the other reasoning tools it needs a configured LLM
provider. Migration plans (TLS minimums, certificate lifetimes) are future work
(CR-004+) and will be PlanResult-shaped and require human approval.
