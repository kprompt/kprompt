# Changelog

All notable changes to kprompt are documented here. Versions follow [GitHub Releases](https://github.com/kprompt/kprompt/releases).

## [v1.7.0](https://github.com/kprompt/kprompt/releases/tag/v1.7.0) — 2026-12-10

Crypto in the scorecard. `kprompt score` now includes the read-only crypto inventory in its `security` dimension, so TLS versions, certificate lifetimes and key exchange show up next to audit hygiene.

**Upgrading from v1.6.0:** no config, flag or safety changes. The `security` score can drop by **up to 25 points** on clusters with crypto findings, and `overall` with it. Scripts that gate on `overall` or `security` thresholds may need a look. `score` still never mutates; the crypto inventory runs without `--probe` (no edge handshakes).

### New

- **Crypto input to `score` (CR-013)** — `score` runs the same checks as `kprompt "crypto audit"` and adds `Crypto.*` findings to `security` with lighter weights than audit (critical 10, high 6, medium 3, low 1, info 0). Together they deduct at most 25 points, applied from the most severe finding down; findings past the cap stay as evidence with `impact: 0`. Evidence has `source: crypto`, and the dimension message reports the count and deduction, e.g. `6 crypto finding(s), -25 (capped at 25)`. Crypto checks that cannot run (missing CRDs, RBAC) are listed under `degraded` as `crypto:…`; if the inventory fails, the scorecard still returns and `security` uses audit findings only. See [docs/score.md](./docs/score.md).

## [v1.6.0](https://github.com/kprompt/kprompt/releases/tag/v1.6.0) — 2026-12-08

Istio Gateway servers in `--probe`. `kprompt "crypto audit" --probe` now completes a TLS handshake with each Istio `Gateway` TLS server through the load balancer in front of it, so the Istio TLS 1.3 and hybrid key-exchange plans can be checked from kprompt instead of only with openssl.

**Upgrading from v1.5.0:** no config, flag or safety changes. `--probe` may dial more endpoints than before (Istio Gateway servers), still at most 25.

### New

- **`--probe` for Istio Gateway servers (CR-012)** — Istio `Gateway` (`networking.istio.io`) servers in `SIMPLE` or `OPTIONAL_MUTUAL` mode are now probe endpoints. An Istio Gateway has no address of its own, so kprompt follows `spec.selector` to the gateway proxy pods and dials the `LoadBalancer` Service that selects them, on the Service port equal to the server port or having it as `targetPort`. Each concrete host is one endpoint with that host as SNI (`ns/host` and `./host` reduced to the host, wildcards skipped); a wildcard-only server is dialed once without SNI. `MUTUAL` servers are skipped (the probe sends no client certificate), as are Gateways with an empty selector, no matching pods or no load balancer in front. Results use the existing `Crypto.Endpoint*` findings, attached to the Istio Gateway. Pods and Services are read cluster-wide.

## [v1.5.0](https://github.com/kprompt/kprompt/releases/tag/v1.5.0) — 2026-12-08

Contour TLS in the crypto audit. `kprompt "crypto audit"` now checks Contour `HTTPProxy` TLS hosts and, in a terminal, offers an approve-gated plan for a TLS 1.3 minimum per host. Hybrid ML-KEM key exchange under Contour is reported from the Envoy version, with guidance only.

**Upgrading from v1.4.0:** no config or flag changes. The `merge-patch` allowlist gains one kind (Contour `HTTPProxy`, one field, no create); nothing that was allowed before is now denied.

### New

- **Contour TLS plans (CR-011)** — `kprompt "crypto audit"` now checks root `HTTPProxy` resources (`projectcontour.io/v1`) that terminate TLS: `Crypto.ContourTLS12` (no `minimumProtocolVersion: "1.3"`; an invalid value also means TLS 1.2) and `Crypto.ContourMaxTLS12` (`maximumProtocolVersion: "1.2"`). In a terminal it offers an approve-gated plan per host: `spec.virtualhost.tls.minimumProtocolVersion: "1.3"` (risk high). Contour gives Envoy the higher of this and its global minimum, so the plan only raises one host. It is refused when the host caps TLS at 1.2, because Contour would then reject the whole HTTPProxy. Key exchange is not set per host: released Contour versions pass no key-exchange groups to Envoy, so kprompt reads the Envoy image of Contour's Envoy pods and reports `Crypto.ContourKeyExchangeUpgrade` below Envoy 1.40 (1.40+ offers `X25519MLKEM768` by default) or `Crypto.ContourKeyExchangeUnknown`. TLS passthrough hosts are skipped; the global Contour configuration and Contour-run Gateway API Gateways get guidance only.

### Safety

- **`merge-patch` allowlist gains Contour `HTTPProxy`** — only `spec.virtualhost.tls.minimumProtocolVersion`, and only the value `"1.3"`. No create; no other HTTPProxy field (secret, fqdn, routes, maximum version) may change.

## [v1.4.0](https://github.com/kprompt/kprompt/releases/tag/v1.4.0) — 2026-12-06

Traefik TLS in the crypto audit. `kprompt "crypto audit"` now checks Traefik `TLSOption` resources and, in a terminal, offers approve-gated plans for a TLS 1.3 minimum and hybrid ML-KEM key exchange, gated on the Traefik version read from the pod image.

**Upgrading from v1.3.0:** no config or flag changes. The `merge-patch` allowlist gains one kind (Traefik `TLSOption`, two fields, no create); nothing that was allowed before is now denied.

### New

- **Traefik TLS plans (CR-010)** — `kprompt "crypto audit"` now checks Traefik `TLSOption` resources (`traefik.io/v1alpha1`): `Crypto.TraefikTLS12` / `Crypto.TraefikLegacyTLS` (`minVersion`), `Crypto.TraefikMaxTLS12` (`maxVersion` rules out TLS 1.3) and `Crypto.TraefikClassicalKeyExchange` (an explicit `curvePreferences` without a post-quantum group), plus `Crypto.TraefikDefaultTLS12` when Traefik runs without a `default` TLSOption. In a terminal it offers approve-gated plans: `minVersion: VersionTLS13` (risk high) and `X25519MLKEM768` added to `curvePreferences` with every existing group kept (risk medium). Version gates come from Traefik's releases and are read from the Traefik pod image: v3.4.2+ offers the hybrid group by default, v3.5.0+ accepts its name in `curvePreferences` (older versions reject the whole option), so older or unreadable versions get guidance. TLSOptions are never created and no field is removed.

### Safety

- **`merge-patch` allowlist gains Traefik `TLSOption`** — only `spec.minVersion` (`VersionTLS13` only) and `spec.curvePreferences` (`X25519MLKEM768` first, a classical group kept, only names Traefik accepts). No create; the legacy `traefik.containo.us` group is not allowed.

## [v1.3.0](https://github.com/kprompt/kprompt/releases/tag/v1.3.0) — 2026-12-06

Istio Gateway TLS in the crypto audit. `kprompt "crypto audit"` now checks Istio `Gateway` servers and, in a terminal, offers approve-gated plans for a TLS 1.3 minimum and hybrid ML-KEM key exchange.

**Upgrading from v1.2.0:** no config or flag changes. The safety layer gains one allowlisted operation (`json-patch`, Istio Gateway server TLS only); nothing that was allowed before is now denied.

### New

- **Istio Gateway TLS plans** — `kprompt "crypto audit"` now checks Istio `Gateway` resources (`networking.istio.io`) server by server: `Crypto.IstioGatewayTLS12` / `Crypto.IstioGatewayLegacyTLS` (effective `tls.minProtocolVersion`, with `meshConfig.tlsDefaults`) and `Crypto.IstioGatewayClassicalKeyExchange` (no `X25519MLKEM768` in the curve list). In a terminal it offers approve-gated plans: `tls.minProtocolVersion: TLSV1_3` (risk high) and `tls.ecdhCurves` with `X25519MLKEM768` first, classical groups kept. The key-exchange plan needs Istio 1.32+ (per-server `ecdhCurves`), read from the istiod and gateway proxy images; older Istio gets mesh-wide guidance. Mesh config is never patched.

### Safety

- **New `json-patch` operation, allowlisted** — only Istio `Gateway` servers: `test` on `port/number` and `tls/mode`, then `add`/`replace` of `tls/minProtocolVersion` (`TLSV1_3` only) or `tls/ecdhCurves` (hybrid first, classical fallback kept) on a server pinned by both tests. A reordered server list makes the patch fail instead of changing the wrong server.

## [v1.2.0](https://github.com/kprompt/kprompt/releases/tag/v1.2.0) — 2026-12-06

Cryptography inventory and post-quantum readiness. `kprompt "crypto audit"` lists the TLS versions, key exchanges and certificates a cluster uses, read-only. In a terminal it then offers a few small migrations as plans a human approves. It does not claim "quantum-safe".

**Upgrading from v1.1.0:** no config or flag changes. The new `--probe` flag is opt-in. The safety layer gains one allowlisted operation (`merge-patch`); nothing that was allowed before is now denied.

### New

- **`crypto` — cryptography inventory and post-quantum readiness (CR-002 … CR-007)** — `kprompt "crypto audit"` (or "post-quantum readiness", "which TLS versions are we using?", "expiring certificates") returns a read-only `Investigation` with `Crypto.*` findings: API server TLS version and key exchange (hybrid ML-KEM `X25519MLKEM768` or classical), kubeconfig client cert, cert-manager Certificate lifetimes and key rotation, TLS Secrets (public `tls.crt` only, never the key), Ingress / Gateway API TLS (with Envoy Gateway's TLS minimum and key-exchange groups), ingress-nginx (retired) and its TLS settings, Istio and Linkerd mTLS, etcd encryption at rest, and Trivy Operator CVEs in crypto libraries. Areas it cannot read are listed as degraded, not guessed. It does not claim "quantum-safe". See [docs/crypto.md](./docs/crypto.md).
- **`--probe`** — opt-in TLS handshakes to edge endpoints (Ingress TLS hosts, Gateway HTTPS/TLS listeners, LoadBalancer Services on 443/8443 or a port named https/tls): negotiated version, key exchange, certificate. Certificate verification stays on; untrusted certs are reported, not skipped. At most 25 endpoints, 4 s each, no data sent.
- **Approve-gated crypto migration plans** — in a terminal, after the report, kprompt offers each supported change as its own plan (diff → safety → approval → merge patch → read-back): cert-manager Certificate `duration` 90 days / `renewBefore` 30 days and `rotationPolicy: Always`; Istio PeerAuthentication `PERMISSIVE` → `STRICT` (risk high); Envoy Gateway ClientTrafficPolicy `tls.minVersion: "1.3"` (risk high) and `tls.ecdhCurves` with `X25519MLKEM768` first (only when the Gateway's proxy runs Envoy 1.39, read from the pod image; 1.40+ already offers it). The policy is patched, or `kprompt-tls-<gateway>` is created when none exists. Shim-generated Certificates, the mesh-wide default, `DISABLE` modes, ingress-nginx, listener-level ClientTrafficPolicies and other edge proxies get guidance only.
- **MCP `kprompt.crypto`** — the same inventory for agents, read-only (optional `namespace`, `probe`). `-o json` and MCP never offer or apply a plan.

### Safety

- **New `merge-patch` operation, allowlisted** — only cert-manager `Certificate` (`spec.duration`, `spec.renewBefore`, `spec.privateKey.rotationPolicy`), Istio `PeerAuthentication` (`spec.mtls.mode`) and Envoy Gateway `ClientTrafficPolicy` (`spec.tls.minVersion`, `spec.tls.ecdhCurves`), only towards the safer value, one named object in a namespace, no field removals. Only a ClientTrafficPolicy may be created when missing, with one Gateway target and those TLS fields. Everything else is denied.

### Tests

- **kind e2e `TestCryptoAuditOnKind`** in the PR smoke set: minimal cert-manager / Gateway API / Istio CRDs, findings, one approved and one declined plan.

## [v1.1.0](https://github.com/kprompt/kprompt/releases/tag/v1.1.0) — 2026-12-04

Team is now self-hosted only ([ADR-0027](https://github.com/kprompt/kprompt-architecture/blob/main/decisions/ADR-0027-team-self-hosted-only.md)). The hosted Team API at `api.kprompt.ai` has been shut down, so its default URL had already stopped working; this release removes it and explains how to point the CLI at a self-hosted `kprompt-api` instead.

**Upgrading from v1.0.0:** nothing changes unless you used Team. If you did, pass `--api-url` to `kprompt login` or set `KPROMPT_API_URL` to your own `kprompt-api`. Free CLI behavior, flags and config are unchanged.

### Breaking (Team only)

- **Team is self-hosted only (ADR-0027)** — the CLI no longer defaults to `https://api.kprompt.ai` (that hosted API no longer exists). Team commands (`login`, `whoami`, `policy pull`, `secrets pull`, `run listen`, audit push) need `--api-url`, `$KPROMPT_API_URL`, or the `api_url` saved by `kprompt login`, and fail with a self-hosting hint otherwise. `kprompt login` saves the URL. Free CLI behavior is unchanged. See [docs/team-self-hosted.md](./docs/team-self-hosted.md).

### Improvements

- **`doctor` warns instead of failing** when a Team token is set but no Team API URL is configured, with a hint to set `KPROMPT_API_URL`.
- **Docs:** README, `runs`, `ci` and privacy notes no longer point at `api.kprompt.ai` / `app.kprompt.ai`; new [docs/team-self-hosted.md](./docs/team-self-hosted.md).

## [v1.0.0](https://github.com/kprompt/kprompt/releases/tag/v1.0.0) — 2026-12-04

First stable release. The v0.x line already shipped the full loop — natural language → typed `PlanResult` → safety → approve → apply → verify → Learn — plus the AI SRE commands (`investigate`, `why`, `timeline`, `impact`), the in-cluster Observe agent (propose-only), MCP for IDEs, and CI-native `--output json`. v1.0.0 adds no new surface; it fixes what broke while the project was quiet and hardens the first run.

**Upgrading from v0.12.x:** no config or flag changes. If you never set `model:`, check the provider default changes below.

### Improvements

- **Refresh stale provider default models (P-007)** — several defaults pointed at retired or retiring ids. Old → new:
  - `openai`, `openai-compatible`: `gpt-4o-mini` → `gpt-6-luna` (OpenAI shuts down `gpt-4o-mini-2024-07-18` on 2027-01-14; `gpt-6-luna` is the listed replacement)
  - `openrouter`: `openai/gpt-4o-mini` → `openai/gpt-6-luna`
  - `groq`: `llama-3.3-70b-versatile` → `openai/gpt-oss-120b` (retired by Groq 2026-08-16)
  - `together`: `meta-llama/Llama-3.3-70B-Instruct-Turbo` → `zai-org/GLM-5.3-Flash` (removed from serverless 2026-10-22)
  - `deepseek`: `deepseek-chat` → `deepseek-v4-flash` (legacy alias deprecated 2026-07-24)
  - `gemini`: `gemini-3.6-flash` → `gemini-3.8-flash` (current recommended Flash, GA 2026-09-02)
  - Unchanged: `anthropic` (`claude-sonnet-4-6`, still served), `azure` (deployment name), `xai`, `cerebras`, `mistral`, `moonshot`, `qwen`, `fireworks`, `hetzner`, `ollama`, `lmstudio`. Existing `model:` in your config is never overridden.
- **Install script verifies checksums** — `install.sh` downloads the release `checksums.txt` and refuses to install on a missing entry or sha256 mismatch.
- **`doctor` tolerates a Team API outage** — an unreachable Team API is now `WARN` (local prompts still work) instead of a required `FAIL`; a rejected token still fails.
- **Assurance deepen** — PlanResult jq gate covers SEC-001 expectDenied CLI corpus; `doctor-cold-gate.sh` locks cold `doctor --json`; `cold-install-smoke.sh` + CI installs a published release and re-runs deny jq ([docs/assurance.md](./docs/assurance.md))
- **CI cookbook example** — pin `KPROMPT_VERSION` to `v0.12.5` in [`examples/github-actions/planresult-gate.yml`](./examples/github-actions/planresult-gate.yml)

## [v0.12.5](https://github.com/kprompt/kprompt/releases/tag/v0.12.5) — 2026-11-08

Habit path + release assurance after v0.12.4 magic-moment reliability.

### Improvements

- **Release assurance board** — [docs/assurance.md](./docs/assurance.md) · `./scripts/assure.sh` · PlanResult hard-deny jq job · weekly full kind e2e cron · weekly learn-second-hit on magic-moment schedule
- **Magic-moment CI** — `.github/workflows/magic-moment.yml`: nightly + `workflow_dispatch` runs `MAGIC_MOMENT_APPROVE=1 make magic-moment` on kind; cold-coach + PlanResult jq jobs
- **First-run coach friction (IC-012)** — non-TTY bare `kprompt` names the real blocker (kube vs `init --ollama`); empty current-context no longer reads as “no kubeconfig”; ready coach tips `ollama serve` when dial `:11434` would fail
- **Laptop habit cues (IC-013)** — Quick start §5 surfaces `watch` / `remember` / `session` / `history` (ADR-0022)
- **MCP → PlanResult bridge (IC-014)** — IDE MCP for read/plan; apply stays CLI `--approve`
- **Daily driver week (IC-015)** — [docs/daily-driver.md](./docs/daily-driver.md)
- **Learn second-hit (IC-009)** — `make learn-second-hit` + docs Q&A (evidence-not-proof)
- **Demo safety cues (IC-010 / IC-011)** — agent-ops 30s RBAC one-pager; `kprompt demo` non-goals footer
- **CI PlanResult cookbook (IC-007)** — `examples/github-actions/planresult-gate.yml` + [docs/ci-cookbook.md](./docs/ci-cookbook.md)
- **Slack/Discord approve vocabulary (IC-006)** — Approve (CLI) / Approve (Slack ask) labels aligned with CLI risk words

### Notes

Experimental — prefer non-production clusters. Pre-release green board: [docs/assurance.md](./docs/assurance.md). Canonical `$0` demo: `kprompt demo` → `make magic-moment`.

## [v0.12.4](https://github.com/kprompt/kprompt/releases/tag/v0.12.4) — 2026-11-08

Magic-moment reliability for Autopilot propose on failed rollouts.

### Fixes

- **Autopilot detect** — prefer `rollbackFailedRollout` when ImagePull/CrashLoop coincides with revision / change-cause / ReplicaSet signals (before `ProgressDeadlineExceeded`), so restart is not chosen for a bad image tag (IC-001)

### Notes

Experimental — prefer non-production clusters. Autopilot remains propose-only by default. Canonical $0 demo: `kprompt demo` → `make magic-moment` in [kprompt-examples](https://github.com/kprompt/kprompt-examples).

## [v0.12.3](https://github.com/kprompt/kprompt/releases/tag/v0.12.3) — 2026-09-28

Local provider + config-path fixes since v0.12.2.

### Fixes

- **LM Studio structured intent** — `CompleteStructured` uses `response_format.type=json_schema` for the `lmstudio` preset (LM Studio rejects `json_object`)
- **XDG config home** — agent file backends (`memory`, `patterns`, `incidents`, `autopilot`, `proposals`, `coordinator`) honor `$XDG_CONFIG_HOME/kprompt/…` instead of hardcoding `~/.config`

### Docs

- **`kprompt demo`** — points at the canonical `make magic-moment` walkthrough (Observe → proposal → approve → apply → verify → Learn)

### Notes

Experimental — prefer non-production clusters. Autopilot remains propose-only by default. Claude Pro/Max subscription is not an Anthropic API key; use `anthropic` BYOK via `ANTHROPIC_API_KEY`. Amazon Bedrock preset (P-008) stays deferred (#59).

## [v0.12.2](https://github.com/kprompt/kprompt/releases/tag/v0.12.2) — 2026-08-29

Mesh honesty follow-ups for investigate / impact since v0.12.1.

### Features

- **investigate VirtualService mesh hop** — walk Istio VirtualServices whose destinations match workload Services; omit `mesh` from `degraded` when the API was queried (or CRD absent) (#188)
- **impact VirtualService routes** — reverse-deps include Istio VirtualServices targeting the Service (or Deployment-selected Services); shared host-match helpers in `tools/istio` (#189)

### Notes

Experimental — prefer non-production clusters. Autopilot remains propose-only by default. Amazon Bedrock preset (P-008) stays deferred (#59).

## [v0.12.1](https://github.com/kprompt/kprompt/releases/tag/v0.12.1) — 2026-08-29

Security hardening + RCA / GitOps honesty follow-ups since v0.12.0.

### Features

- **Flux per-resource drift inventory** — OutOfSync Kustomizations expand `status.inventory.entries` into `Drift.ResourceOutOfSync` (capped); missing inventory degrades honestly (#48 · #187)
- **Coordinator KubeProbe Deployments** — suspect-ns probe also lists Deployments; Helm probe Role includes `apps/deployments` (#45 · #186)
- **investigate Ingress + Prometheus** — walk matching Ingress backends; attach Prom metric evidence when configured; mesh stays degraded (#44 · #185)
- **Kind e2e in CI** — separate smoke job (SHA-pinned kubectl, checksum-verified kind); full suite via `workflow_dispatch` (#47 · #183)

### Security

- **SEC-007 follow-up** — operator endpoint hardening guide + doctor advisories for workload NetworkPolicy / `hostNetwork` and private-range endpoint URLs; Helm `values.schema.json` + coordinator/operator NetworkPolicy baselines (#118 · #184)

### Notes

Experimental — prefer non-production clusters. Autopilot remains propose-only by default. Amazon Bedrock preset (P-008) stays deferred (#59).

## [v0.12.0](https://github.com/kprompt/kprompt/releases/tag/v0.12.0) — 2026-08-29

Provider pack + GitOps/safety follow-ups since v0.11.0.

### Features

- **LLM presets** — Fireworks (P-003), LM Studio local `$0` (P-004), Qwen/DashScope (P-005), Hetzner Inference experimental/beta (P-009-style OpenAI-compat) (#166 · #172 · #173 · #181)
- **GitOps PR `patch`** — audit-harden / strategic patches commit via `--gitops` (`KindPatch`); docs + error copy aligned (#177 · #51)
- **Multi-context reads** — graph fan-out across `--contexts`; Istio + GitOps status in the read fan-out (#153 · #174)
- **Named delete** — StatefulSet and DaemonSet delete by name (#164)
- **Helm agent NetworkPolicy** — opt-in default-deny egress baseline (SEC-007 Decision A; off by default) (#170 · #118)
- **`kprompt tools`** — surface install hints when day-2 tools are missing

### Security

- **Argo workflows** — unknown `params.model` fail closed (no alpine/`echo` placeholder); custom image requires safe argv (#171 · #161)

### Docs / tests

- Brownfield adopt playbook (`docs/adopt.md`)
- MCP SRE tools e2e; GitOps TriggerSync unit coverage; intent gold corpus + PlanResult verify smoke

### Notes

Experimental — prefer non-production clusters. Autopilot remains propose-only by default. Hetzner Inference is free while in beta with no SLA.

## [v0.11.0](https://github.com/kprompt/kprompt/releases/tag/v0.11.0) — 2026-08-10

MCP editor interop + provider/wait follow-ups since v0.10.0.

### Features

- **`kprompt mcp serve`** — read/plan-only Model Context Protocol server over stdio for Cursor, Claude Desktop, and other IDE assistants; mutations return a `PlanResult` and never auto-apply ([ADR-0024](https://github.com/kprompt/kprompt-architecture/blob/main/decisions/ADR-0024-mcp-interop.md) · [docs/mcp.md](./docs/mcp.md))
- **Azure OpenAI** named preset (`--provider azure`) — OpenAI-compatible; requires resource `base_url`; `--model` is the deployment name (P-006)
- **`--wait` DaemonSet** — after apply, wait for DaemonSet rollout readiness alongside Deployment / StatefulSet (#148)

### Security

- **SEC-006** — Helm / generate exec injection boundary coverage: malicious release/chart/repo-looking args stay argv-only (no shell) (#121)

### Docs

- Cobra examples for team / utility commands (#139)
- Helm chart NOTES for Discord notify + Coordinator knowledge APIs (#147)
- README restructure + YouTube / Instagram footer links

### Notes

Experimental — prefer non-production clusters. Autopilot remains propose-only by default. MCP is IDE interop, not an in-cluster agent platform.

## [v0.10.0](https://github.com/kprompt/kprompt/releases/tag/v0.10.0) — 2026-08-08

**AI Runtime product closure** — the motto loop (Observe → Reason → Plan → Validate → Approve → Execute → **Learn**) is now real **in-cluster**, not only on a laptop. Closes all six closure pillars ([RUNTIME-TASKS RT-001…RT-024](https://github.com/kprompt/kprompt-architecture/blob/main/RUNTIME-TASKS.md) · AG-071…AG-076). Default stays Observe + propose-only Autopilot — never silent fleet heal; Secret **values** stay out of the Knowledge Graph.

### Pillar 1 — Closed Learn loop

- **RT-001 Learn writeback** — Autopilot apply + post-apply verify outcomes (`apply_success` / `apply_failed` / `apply_partial`) update the incident patterns store; Incident stamps `lastApplyOutcome` / `lastVerifyStatus` / `lastActionId` ([docs/learn.md](./docs/learn.md)); `agent autopilot apply-proposal --patterns` for CLI writeback
- **RT-002 proposal ranking bias** — multi-candidate Autopilot detect + Learn weight / `LastActionID` ranking; `learnNote` + `ActionConfidence` bias

### Pillar 2 — Policy-gated Autopilot apply

- **RT-005 Helm Autopilot path** — `charts/kprompt-agent` values `autopilotMode`, `autopilotAllow`, proposals ConfigMap + RemediationPolicy templates; RBAC for proposals store
- **RT-006 post-apply verify gate** — `ApplyProposal` sets `applied=true` only after T-070 verify ok (or skipped)
- **RT-007 durable proposals** — `agent proposals list|show|apply`; ConfigMap/file store; auto-enabled with `--autopilot-propose`
- **RT-008 Slack approve bridge** — `--slack-ask` `approve [proposal-id]` applies durable proposals under policyAuto (ADR-0015)

### Pillar 3 — Continuous Coordinator

- **RT-009…012** — opt-in `--tick-interval` proactive correlation; blast-radius `status=degraded` without `--mesh-otel`; `--max-hops` + audit; continuous ≠ silent heal ([docs/coordinator-knowledge.md](./docs/coordinator-knowledge.md))

### Pillar 4 — Topology Knowledge Graph

- **RT-013…016** — ExternalName/env `depends_on`, ready EndpointSlice routes, NetworkPolicy peer `allows`, Autopilot `expectedImpact` graph notes ([docs/graph.md](./docs/graph.md))

### Pillar 5 — Incident → PlanResult bridge

- **RT-017/018/019** — propose+store before notify; alerts carry `proposalId` + apply hint; laptop-optional apply via `agent proposals apply --approve` and Slack `approve`

### Pillar 6 — Durable cluster memory

- **RT-021 Coordinator outcome ring** — durable cross-ns outcomes (action/ns/result) beside Shared Knowledge with TTL + size cap; `POST /v1/outcome`, `GET /v1/outcomes`, `agent coordinator outcomes`; coexists in the knowledge ConfigMap/file; Kind `make coordinator-e2e` asserts restore-after-restart
- **RT-022 Fleet pattern read (evidence-not-proof)** — `agent run --coordinator-url` reads the Coordinator outcome summary and nudges Autopilot `ActionConfidence` only (bounded ±0.05, ≥3 samples, cached), applied ONLY when local Learn already matched — never gates apply, never invents candidates (AG-034)
- **RT-023 Export / backup Incident Memory** — `agent memory export -n <ns>` (restorable Snapshot) or `--fleet` (NamespaceMemoryExport bundle); `--out` writes a local file (0600), never uploaded to api.kprompt.ai

### Docs

- **RT-024** — new [docs/cluster-memory.md](./docs/cluster-memory.md) contrasts ADR-0022 laptop `remember` vs in-cluster Incident Memory (namespace facts + patterns + RT-021 outcome ring)
- Learn / Autopilot / Coordinator / Graph docs updated across the closure (`learn.md`, `agent.md`, `coordinator-knowledge.md`, `graph.md`, `investigation-graph.md`)

## [v0.9.0](https://github.com/kprompt/kprompt/releases/tag/v0.9.0) — 2026-08-04

Day-0 CLI onboarding pack + provider/agent follow-ups since v0.8.0.

### Features

- **Coach** — bare `kprompt` prints kube/LLM/cluster readiness and next steps (OB-001)
- **`kprompt init`** — configure Ollama ($0) or BYOK without silent OpenAI default (OB-002 · OB-003)
- **`kprompt demo`** — $0 Observe walkthrough checklist + `--check` (OB-004)
- **Help groups** — Day-0 vs Advanced; `kprompt advanced` (OB-005)
- **Approval vocabulary** — unified `Apply …? [y/N]` / `--approve`; history clear `--approve` (`--yes` alias) (OB-006)
- **Wipe deny remediation** — flavor punchlines + stable `Next:` named-target hint (OB-007)
- **Cerebras** provider preset (#95)
- **Discord** notify wiring for Observe agent Helm/CRD (#94)

### Docs

- `docs/init.md` · `docs/demo.md` · `docs/approval.md`
- Architecture [CLI-ONBOARDING-TASKS.md](https://github.com/kprompt/kprompt-architecture/blob/main/CLI-ONBOARDING-TASKS.md) (OB-001…007 Done)
- Gemini free-tier / Team run bridge honesty notes

### Notes

Experimental — prefer non-production clusters. Empty config no longer implies OpenAI; run `kprompt init` first. Autopilot remains propose-only by default.

## [v0.8.0](https://github.com/kprompt/kprompt/releases/tag/v0.8.0) — 2026-08-02

AI SRE intelligence pack + laptop AI Native surfaces.

### Features

- **`search`** — NL inventory query → `SearchReport` hits (S-010)
- **`score`** — reliability / security / cost scorecard; cost skipped without Prometheus (S-011)
- **`explain architecture`** — narrative from learn + graph + heuristic deps (S-012)
- **`watch`** — opt-in laptop proactive scan; suggests investigate; never mutates (S-014 · ADR-0022)
- **`remember` / `forget`** — local operator memory (`~/.kprompt/memory.json`); planning bias (S-015)
- **`session`** — today’s history day digest (S-016)
- Setup profiles / honesty (T-065 · T-066) and prior SRE MVPs already on `main`

### Docs

- `docs/search.md` · `docs/score.md` · `docs/architecture.md` · `docs/watch.md` · `docs/remember.md` · `docs/session.md`
- Architecture [ADR-0022](https://github.com/kprompt/kprompt-architecture/blob/main/decisions/ADR-0022-laptop-ai-native.md)

### Notes

Experimental — prefer non-production clusters. Autopilot remains propose-only by default. Laptop `watch` is not a required daemon; always-on Observe stays on `kprompt agent`.

## [v0.7.0](https://github.com/kprompt/kprompt/releases/tag/v0.7.0) — 2026-07-28

Community-powered patch-plus release: first-wave contributor PRs, plus day-2 CLI features shipped on `main` since v0.6.0.

### Thanks

Huge thanks to first-time and returning contributors:

- [@syloe1](https://github.com/syloe1) — docs, tests, charts, UX copy (#19, #27–#32)
- [@atharvafulay](https://github.com/atharvafulay) — doctor Helm setup hint (#43)
- [@terminalchai](https://github.com/terminalchai) — detect helper unit tests (#26)
- [@pollychen-lab](https://github.com/pollychen-lab) — contexts help clarification (#9)

### Community contributions

- **Docs / help:** theme flag docs; Cobra `Example` fields for `doctor` / `contexts` / `history`; GitOps PR flags in README; `learn --show` header clarity; contexts help text
- **Tests:** UI helpers, route helpers, tools detect helpers
- **Charts:** `kprompt-coordinator` Helm `NOTES.txt`
- **UX:** doctor Helm-missing hint points at `kprompt setup` (no longer “coming soon”)

### Features (since v0.6.0)

- **`kprompt setup`** — detect/plan + approve-gated host Helm and cluster operator installs (T-062…T-064)
- **GitOps PR mode** — `--gitops` opens/updates a GitHub PR instead of applying live (T-072)
- **`kprompt learn`** — local cluster tool profiles (S-009)
- **Drift scan** — GitOps out-of-sync apps (S-008)
- **Recipes** — curated packs that expand to approve-gated routes (S-013)
- **Optimize** — labeled cost/carbon estimate notes on idle/rightsizing (T-073)
- **Moonshot / Kimi K3** — named BYOK provider preset

### Notes

Experimental — prefer non-production clusters. Autopilot remains propose-only by default.

## [v0.6.0](https://github.com/kprompt/kprompt/releases/tag/v0.6.0) — 2026-07-26

Namespace Agent pack: multi-signal Observe (Prom/OTel/GitOps), InvestigationReport v2, Slack ask, thin Coordinator, gated Autopilot (`policyAuto`), plus CLI investigate/why/timeline/impact/audit/cleanup.
