# Team (self-hosted only)

kprompt Team adds org-level policy, audit, shared provider keys and app-initiated
runs on top of the free CLI. **Team is self-hosted only**: kprompt does not run a
hosted Team service, there is no hosted billing, and the CLI has no default Team
API URL.

> **Availability:** the Team server (`kprompt-api`) and web UI (`kprompt-app`) are
> not publicly released yet. Until they are, Team is not generally available. The
> free CLI — plan, investigate, MCP agent gate, Observe agent — does not need Team
> and is unaffected.

## What a company runs

| Component | Role | Required |
|-----------|------|----------|
| `kprompt-api` | Team API (Go) + Postgres — org identity, policy, audit, encrypted provider keys, run queue | Yes |
| `kprompt-app` | Team web UI — Connect CLI, policy, audit, `/run`, integrations | Optional |
| `kprompt` CLI | Each engineer's laptop; enrolls against your API | Yes |

`kprompt-api` ships a `Dockerfile` and a `docker-compose.yml` (API + Postgres).
Run it behind your own TLS ingress or reverse proxy, inside your network. Cluster
credentials never go to it: plans and applies still run on the engineer's laptop.

## Point the CLI at your API

The Team API URL comes from, in order:

1. `--api-url` on `kprompt login`
2. `$KPROMPT_API_URL`
3. `api_url` in `~/.kprompt/credentials.yaml` (saved by `kprompt login`)

There is no fallback. If none is set, Team commands stop with a message that
explains how to point at a self-hosted API.

```bash
kprompt login --api-url https://kprompt-api.example.internal   # approve the code in your Team app
kprompt whoami
kprompt policy pull
kprompt secrets pull
kprompt run listen
```

`KPROMPT_API_TOKEN` overrides the stored `kp_…` token (CI, for example).
`kprompt doctor` reports the Team check as **skip** when you are not enrolled.

## CI

The `report-plan` job in this repo's CI only runs when both the
`KPROMPT_API_URL` repository variable and the `KPROMPT_ORG_TOKEN` secret are
set — see [ci.md](./ci.md#team-org-ingest-this-repos-actions).

See also: [runs.md](./runs.md) (app runs + CLI bridge) · [audit.md](./audit.md)
