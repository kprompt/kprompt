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
| `Crypto.IstioGatewayTLS12` | Istio Gateway (`networking.istio.io`) server that terminates TLS and accepts TLS 1.2 (no `tls.minProtocolVersion: TLSV1_3` on the server or in `meshConfig.tlsDefaults`) |
| `Crypto.IstioGatewayLegacyTLS` | Istio Gateway server with `minProtocolVersion` `TLSV1_0` or `TLSV1_1` |
| `Crypto.IstioGatewayClassicalKeyExchange` | Istio 1.32+ Gateway server whose curve list (server or mesh default) omits `X25519MLKEM768` (`Override`), or that sets none (`NotConfigured`: kprompt does not assume the proxy default offers it) |
| `Crypto.IstioGatewayKeyExchangeMeshOnly` | Istio before 1.32: no per-server `ecdhCurves`; hybrid key exchange is only settable mesh-wide |
| `Crypto.IstioGatewayKeyExchangeUnknown` | info: istiod or gateway proxy images are not visible, so the Istio version is unknown |
| `Crypto.TraefikTLS12` | Traefik `TLSOption` (`traefik.io/v1alpha1`) without `minVersion: VersionTLS13` (Traefik's default minimum is TLS 1.2) |
| `Crypto.TraefikLegacyTLS` | Traefik TLSOption with `minVersion` `VersionTLS10` or `VersionTLS11` |
| `Crypto.TraefikMaxTLS12` | Traefik TLSOption with `maxVersion` below `VersionTLS13`: no client can use hybrid key exchange |
| `Crypto.TraefikClassicalKeyExchange` | Traefik v3.5.0+ TLSOption whose `curvePreferences` names no post-quantum group |
| `Crypto.TraefikKeyExchangeUpgrade` | Traefik too old for hybrid key exchange: before v3.4.2 (not offered by default), or before v3.5.0 with an explicit `curvePreferences` (the name is rejected) |
| `Crypto.TraefikKeyExchangeUnknown` | info: no readable Traefik image tag (pods `app.kubernetes.io/name=traefik`), so the version is unknown |
| `Crypto.TraefikDefaultTLS12` | Traefik runs but no TLSOption is named `default`: routers without a TLS option accept TLS 1.2 (cluster-wide only) |
| `Crypto.ContourTLS12` | Contour `HTTPProxy` (`projectcontour.io/v1`) that terminates TLS without `minimumProtocolVersion: "1.3"` (Contour's default minimum is TLS 1.2; an invalid value also means 1.2) |
| `Crypto.ContourMaxTLS12` | Contour HTTPProxy with `maximumProtocolVersion: "1.2"`: no client can use hybrid key exchange on that host |
| `Crypto.ContourKeyExchangeUpgrade` | Contour's Envoy is older than 1.40, so `X25519MLKEM768` is not offered (released Contour versions set no key-exchange groups); once per scan |
| `Crypto.ContourKeyExchangeUnknown` | info: no readable Envoy image tag on Contour's Envoy pods, so the version is unknown |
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
- Istio `Gateway` (`networking.istio.io`) servers in `SIMPLE` or `OPTIONAL_MUTUAL`
  mode. An Istio Gateway has no address of its own, so kprompt follows its
  `selector` to the gateway proxy pods and dials the `LoadBalancer` Service that
  selects them (same namespace as the pods), on the Service port that equals the
  server's `port.number` or has it as `targetPort`. Each concrete host is one
  endpoint with that host as SNI (`ns/host` and `./host` are reduced to the host;
  wildcards are skipped); a server with only wildcard hosts is dialed once without
  SNI. `MUTUAL` servers are skipped because the probe sends no client certificate.
  Gateways with an empty selector, no matching pods or no `LoadBalancer` Service
  in front get no endpoint. Pods and Services are read cluster-wide.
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
read-back of the patched fields (CR-006, CR-010 for Traefik, CR-011 for Contour). Istio Gateway plans
use a JSON patch instead (see below). Declining one plan moves on to the next.

| Finding | Plan | Risk |
|---------|------|------|
| `Crypto.CertManagerLongDuration` | Certificate `spec.duration` → 90 days; `spec.renewBefore` → 30 days when it was set longer | medium |
| `Crypto.CertManagerKeyReuse` | Certificate `spec.privateKey.rotationPolicy` → `Always` | medium |
| `Crypto.MeshMTLSPermissive` | PeerAuthentication `spec.mtls.mode` `PERMISSIVE` → `STRICT`, one plan per object | high: callers without a sidecar are refused |
| `Crypto.GatewayTLS12` / `Crypto.GatewayLegacyTLS` | Envoy Gateway ClientTrafficPolicy `spec.tls.minVersion` → `"1.3"` | high: clients that only speak TLS 1.2 are refused |
| `Crypto.GatewayClassicalKeyExchange` | Envoy Gateway ClientTrafficPolicy `spec.tls.ecdhCurves` → `X25519MLKEM768` first, then the existing groups (or `X25519`, `P-256`) | medium: clients without ML-KEM fall back to the classical groups |
| `Crypto.IstioGatewayTLS12` / `Crypto.IstioGatewayLegacyTLS` | Istio Gateway `spec.servers[i].tls.minProtocolVersion` → `TLSV1_3` on each server below it | high: clients that only speak TLS 1.2 are refused |
| `Crypto.IstioGatewayClassicalKeyExchange` | Istio Gateway `spec.servers[i].tls.ecdhCurves` → `X25519MLKEM768` first, then the server's or mesh default groups (or `X25519`, `P-256`) | medium: clients without ML-KEM fall back to the classical groups |
| `Crypto.TraefikTLS12` / `Crypto.TraefikLegacyTLS` | Traefik TLSOption `spec.minVersion` → `VersionTLS13` | high: clients that only speak TLS 1.2 are refused |
| `Crypto.TraefikClassicalKeyExchange` | Traefik TLSOption `spec.curvePreferences` → `X25519MLKEM768` added, every existing group kept | medium: clients without ML-KEM keep the classical groups |
| `Crypto.ContourTLS12` | Contour HTTPProxy `spec.virtualhost.tls.minimumProtocolVersion` → `"1.3"`, one plan per host | high: clients that only speak TLS 1.2 are refused on that host |

All cert-manager changes are one plan; each PeerAuthentication is its own plan;
each Gateway (Envoy Gateway or Istio) and each Traefik TLSOption gets up to two
plans (TLS minimum, key exchange) so you can take one without the other.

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

### Istio Gateway TLS plans

Istio `Gateway` resources (`networking.istio.io/v1`, or `v1beta1` on older
installs) are checked server by server. Only servers that terminate TLS
(`tls.mode` `SIMPLE`, `MUTUAL` or `OPTIONAL_MUTUAL`) count; `PASSTHROUGH` (the
default), `AUTO_PASSTHROUGH` and `ISTIO_MUTUAL` are skipped. A server without its
own setting uses `meshConfig.tlsDefaults` from the `istio` ConfigMap in
`istio-system`; if that ConfigMap cannot be read, the Istio Gateway check is
listed as degraded (`istio-mesh-config`) instead of guessing.

Servers are list items, so the plan is an RFC 6902 JSON patch: for each changed
server it first tests `port/number` and `tls/mode`, then adds
`tls/minProtocolVersion` or `tls/ecdhCurves`. If the servers were reordered or
edited since the scan, a test fails and the API server rejects the whole patch.

The key-exchange plan needs Istio 1.32+: per-server `ecdhCurves` first appears in
Istio's Gateway API and listener code in release 1.32. kprompt reads the
`discovery` image of istiod pods (`app=istiod`) and the `istio-proxy` image of
the pods the Gateway's `selector` matches, and uses the lower version. On older
Istio the finding says to set `meshConfig.tlsDefaults.ecdhCurves` in your install
values (mesh-wide, all non-`ISTIO_MUTUAL` TLS); kprompt does not patch mesh config.
Gateway API Gateways run by Istio (`gatewayClassName: istio`) get no Istio TLS
plan.

To check the result, use a client that supports ML-KEM, for example
`openssl s_client -groups X25519MLKEM768 -connect <host>:443` with OpenSSL 3.5+,
or `kprompt "crypto audit" --probe`, which dials each TLS server host through the
gateway's `LoadBalancer` Service (see `--probe` above).

### Traefik TLS plans

Traefik terminates TLS with Go's `crypto/tls`. A `TLSOption` sets `minVersion`,
`maxVersion` and `curvePreferences` for the routers that reference it; the one
named `default` applies to every router that names no other, and the diff says so.
Without `curvePreferences`, Go's defaults apply. kprompt reads the Traefik image
tag of pods labelled `app.kubernetes.io/name=traefik` (cluster-wide, the oldest
wins) and uses facts from Traefik's own releases:

- Traefik v3.4.2+ offers `X25519MLKEM768` by default: it is the first release
  whose `go.mod` says `go 1.24`, which turns on Go's hybrid default (v3.4.0 and
  v3.4.1 say `go 1.23`). Nothing to patch there unless `curvePreferences` leaves
  it out.
- Traefik v3.5.0+ accepts the name `X25519MLKEM768` in `curvePreferences`. Older
  versions reject an unknown name and with it the whole TLS option, so the
  key-exchange plan is offered only on v3.5.0+. Older versions get upgrade
  guidance.
- Traefik v2, a tag without a patch number on v3.4 (`traefik:3.4`), or an
  unreadable tag is reported as unknown, not guessed.

The key-exchange plan adds `X25519MLKEM768` to an explicit classical list and keeps
every group already there (Go ignores the order; the name is listed first for
readers). `maxVersion` below TLS 1.3 gets guidance: kprompt does not remove fields.
A cluster with Traefik but no `default` TLSOption gets guidance to create one;
kprompt does not create TLSOptions. TLS options set in Traefik's file provider and
the legacy `traefik.containo.us` group are not read. To check the result, use
`openssl s_client -connect <host>:443 -servername <host> -groups X25519MLKEM768`
with OpenSSL 3.5+, or `--probe` (Traefik's LoadBalancer Service on 443 is probed).

### Contour TLS plans

A root `HTTPProxy` that terminates TLS (`spec.virtualhost.tls.secretName`, not
`passthrough`) sets `minimumProtocolVersion` and `maximumProtocolVersion` for its
host. Contour accepts only `"1.2"` and `"1.3"` and gives Envoy the higher of the
per-host minimum and the global minimum in its configuration (`contour.yaml`
`tls.minimum-protocol-version` or `ContourConfiguration`), so the plan changes one
host and never lowers anything. kprompt does not read the global setting: if it is
already `1.3`, `Crypto.ContourTLS12` is noise you can ignore.

The plan sets `minimumProtocolVersion: "1.3"` on one HTTPProxy. It is refused
when the host sets `maximumProtocolVersion: "1.2"`: a minimum above the maximum
makes Contour mark the whole HTTPProxy invalid, which would take the host down.
That case gets guidance to lift the cap by hand first. Contour sends the new
listener config to Envoy without a restart. To check the result,
`openssl s_client -connect <host>:443 -servername <host> -tls1_2` should fail.

Key exchange is not set per host. Released Contour versions (v1.33 and older) pass
no key-exchange groups to Envoy, so Envoy's defaults apply: Envoy 1.40+ offers
`X25519MLKEM768`, older Envoy does not. The global `ecdhCurves` setting is on
Contour's main branch for the next release, not in a release yet, so there is no
key-exchange plan. kprompt reads the Envoy image tag of Contour's Envoy pods
(labels `app=envoy` or `app.kubernetes.io/name=contour`, with a Contour image in the
same pod; cluster-wide, the oldest wins) and reports `Crypto.ContourKeyExchangeUpgrade`
below 1.40 or `Crypto.ContourKeyExchangeUnknown` when no tag is readable. Gateway
API Gateways run by Contour and the global Contour configuration get guidance only.

After applying an Envoy Gateway plan, `kprompt "crypto audit" --probe` shows the
negotiated version and group. It cannot show that TLS 1.2 is now refused, because kprompt itself offers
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
- Istio mesh config (`meshConfig.tlsDefaults`, `COMPLIANCE_POLICY`): guidance only.
- Traefik `maxVersion`, a missing `default` TLSOption, file-provider TLS options and
  Traefik before v3.5.0: guidance only.
- Contour `maximumProtocolVersion`, the global Contour TLS configuration, Contour key
  exchange and Gateway API Gateways run by Contour: guidance only.
- Edge TLS policy outside Envoy Gateway, Istio Gateway, Traefik TLSOption and Contour
  HTTPProxy resources (ingress-nginx, other Gateway implementations, LoadBalancer Services):
  guidance only.

The safety layer allows a merge patch only on these kinds and fields
(`spec.duration`, `spec.renewBefore`, `spec.privateKey.rotationPolicy`,
`spec.mtls.mode`, `spec.tls.minVersion`, `spec.tls.ecdhCurves`, and on a Traefik
TLSOption `spec.minVersion` and `spec.curvePreferences`, and on a Contour HTTPProxy
`spec.virtualhost.tls.minimumProtocolVersion`), only towards the
safer value (`Always`, `STRICT`, `"1.3"`, `VersionTLS13`, durations of at least 1h with
`renewBefore` shorter than `duration`, curve lists that start with
`X25519MLKEM768`, keep a classical fallback and name only groups the proxy knows), on one
named object in a namespace, and never removes a field. Only a ClientTrafficPolicy
may be created, and only with its name, namespace, one Gateway target and those
TLS fields. For Istio Gateways the safety layer allows a JSON patch only with
`test` operations on a server's `port/number` and `tls/mode`, and `add`/`replace`
of `tls/minProtocolVersion` (only `TLSV1_3`) or `tls/ecdhCurves` (same curve rules)
on a server pinned by both tests earlier in the patch. No `remove`, `move`, `copy`
or other paths. Anything else is denied.

If a Certificate, PeerAuthentication, ClientTrafficPolicy, Istio Gateway, Traefik TLSOption or Contour HTTPProxy is managed in Git or
Helm, change it there too, or your GitOps tool will revert the patch.

`-o json` and the MCP tool stay read-only: no plan is offered or applied.

The kind e2e test `TestCryptoAuditOnKind` (CR-007) runs the inventory and the
plans against a real API server (including a ClientTrafficPolicy created for an
Envoy Gateway Gateway, a pinned JSON patch on the second server of an Istio
Gateway, and both plans on a Traefik `default` TLSOption, with the version read from
a Traefik v3.5.0 pod that is never scheduled, and the TLS 1.3 minimum on a Contour
HTTPProxy next to a Contour Envoy 1.38 pod that is never scheduled), using minimal
cert-manager, Gateway API, Envoy Gateway, Istio, Traefik and Contour CRDs without their
controllers: it approves the cert-manager, both Gateway TLS 1.3, both Traefik and the
Contour plan, declines STRICT, and
checks every outcome. It does not cover what cert-manager or
istiod do after the patch.
`--approve` approves every offered plan, as with `audit`.

## In `score`

`kprompt score` runs the same inventory (without `--probe`) and adds the crypto
findings to its `security` dimension with lighter weights, at most 25 points in
total. See [score.md](./score.md).

## MCP

Agents call `kprompt.crypto` (optional `namespace`, `context`, `probe`) and get the same
`PlanResult` JSON. Like the other reasoning tools it needs a configured LLM
provider. Migration plans (TLS minimums, certificate lifetimes) are future work
(CR-004+) and will be PlanResult-shaped and require human approval.
