# Crypto inventory / post-quantum readiness

`crypto` is a read-only cryptography inventory for one cluster (CR-002 · CR-003).
It answers "which TLS versions, key exchanges and certificate keys are we running,
and what expires soon?" and emits an ADR-0014 `Investigation` with `Crypto.*`
findings. It never mutates, and it never reads or prints private keys: only the
public `tls.crt` of each Secret is parsed.

```bash
kprompt "crypto audit"                         # cluster-wide (default)
kprompt "crypto audit payments namespace"      # one namespace
kprompt "post-quantum readiness" -o json
kprompt "which TLS versions are we using?"
kprompt "expiring certificates" -n payments
```

Scope: cluster-wide unless `-n` is passed, the prompt names a namespace
("payments namespace", "namespace payments"), or the model extracted a namespace
other than your default. The API server and kubeconfig checks run only
cluster-wide.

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
| `Crypto.KeyInventory` | info: certificate key algorithms seen, with counts |

Missing permissions or CRDs (cert-manager, Gateway API) do not fail the scan;
they appear under `degraded` and lower confidence from 0.85 to 0.7.

## MCP

Agents call `kprompt.crypto` (optional `namespace`, `context`) and get the same
`PlanResult` JSON. Like the other reasoning tools it needs a configured LLM
provider. Migration plans (TLS minimums, certificate lifetimes) are future work
(CR-004+) and will be PlanResult-shaped and require human approval.
