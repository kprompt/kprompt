# kprompt over MCP: the agent gate

`kprompt mcp serve` puts kprompt between your AI agent and your Kubernetes
cluster. Coding agents (Claude Code, Codex, Cursor) and assistants (Claude
Desktop, Windsurf, …) connect to it as a **read/plan-only**
[Model Context Protocol](https://modelcontextprotocol.io) tool provider.

The agent gets rich read and root-cause tools. When it wants to change
something, it gets a typed `PlanResult` (actions, diff, risk, blast radius) and
stops. The MCP surface **never applies a change to the cluster**. Applying is a
human action you run yourself (`kprompt "…" --approve` in your own terminal).

kprompt is an **MCP tool provider**, not an agent platform: keep using the
agent you already have. See
[ADR-0024](https://github.com/kprompt/kprompt-architecture/blob/main/decisions/ADR-0024-mcp-interop.md)
(MCP interop surface).

## Transport

Newline-delimited JSON-RPC 2.0 over stdio. Your editor spawns
`kprompt mcp serve` and talks to it on stdin/stdout; kprompt's human-readable
output goes to stderr, keeping stdout clean for the protocol.

```bash
kprompt mcp serve
```

## Tools

| Tool | What it does | Mutates? |
|------|--------------|----------|
| `kprompt.read` | Natural-language read against the active kubeconfig (`list pods`, `how many nodes`, `describe api`). Returns `PlanResult` JSON. | No |
| `kprompt.investigate` | Multi-hop root-cause walk (Service→Endpoints→Pods→Events→Logs) for a `target`. | No |
| `kprompt.why` | Causal analysis of why a `target` is failing/pending/crashing. | No |
| `kprompt.timeline` | Chronology of what happened to a `target`. | No |
| `kprompt.impact` | Reverse dependencies / blast radius for a `target`. | No |
| `kprompt.crypto` | Cryptography inventory: TLS versions, key exchange (hybrid ML-KEM or classical), certificate keys and expiry. Optional `namespace`; cluster-wide by default. See [crypto.md](./crypto.md). | No |
| `kprompt.plan` | Compile a mutation prompt into a typed `PlanResult` (actions, diff, risk, blast radius). **Never applies.** Wipe-class intents are hard-denied. | No |
| `kprompt.tools` | List detected integrations (Helm, Argo, Prometheus, OTel, Grafana, GitOps, …) as JSON. | No |
| `kprompt.doctor` | Read-only environment health report (kube, LLM provider, integrations, Team). Never prints API keys. | No |

The reasoning tools (`kprompt.read`, `kprompt.investigate`, `kprompt.why`,
`kprompt.timeline`, `kprompt.impact`, `kprompt.crypto`, `kprompt.plan`) need a configured LLM
provider (see [providers.md](./providers.md)), because they compile natural
language into intent. They honor your kubeconfig RBAC — no cluster credentials
leave your machine.

`kprompt.plan` is the explicit mutation surface: it returns the plan an
assistant can show you, but applying it stays a human action you run yourself
(`kprompt "…" --approve`). The MCP server exposes no approval path.

## Bridge story: agent plan → human apply

One contract, two surfaces — same typed `PlanResult`:

```text
Claude Code / Codex / Cursor / Claude Desktop
  └─ MCP tool  kprompt.plan / kprompt.investigate / …
       └─ PlanResult JSON (risk · actions · blast radius)
            └─ you review in the IDE
                 └─ apply out-of-band in a terminal you control:
                      kprompt "scale api to 3" -n payments --approve
                      # or: kprompt history rerun N --approve
```

| Do in the agent (MCP) | Do in your terminal |
|---------------------|---------------|
| `kprompt.read` / investigate / why / timeline / impact | Same prompts without MCP |
| `kprompt.plan` → review PlanResult | `kprompt "…" --approve` after you trust the shape |
| `kprompt.doctor` / `kprompt.tools` | `kprompt doctor` · `kprompt tools` |

**Never:** ask the agent to “just apply it” over MCP — there is no apply tool and no `--approve` flag on the wire ([ADR-0024](https://github.com/kprompt/kprompt-architecture/blob/main/decisions/ADR-0024-mcp-interop.md)). The VS Code PlanResult extension follows the same handoff: [ide.md](./ide.md).

## Agent configuration

### Claude Code

```bash
claude mcp add kprompt -- kprompt mcp serve
```

Add `--scope project` to share the server through the repo's `.mcp.json`.

### Codex (`~/.codex/config.toml`)

```toml
[mcp_servers.kprompt]
command = "kprompt"
args = ["mcp", "serve"]
```

### Cursor (`~/.cursor/mcp.json` or project `.cursor/mcp.json`)

```json
{
  "mcpServers": {
    "kprompt": {
      "command": "kprompt",
      "args": ["mcp", "serve"]
    }
  }
}
```

### Claude Desktop (`claude_desktop_config.json`)

```json
{
  "mcpServers": {
    "kprompt": {
      "command": "kprompt",
      "args": ["mcp", "serve"]
    }
  }
}
```

Use an absolute path to the `kprompt` binary if it is not on the agent's `PATH`.

## Close the side door

kprompt only gates what goes through kprompt. An agent that also has a shell
and a writable kubeconfig can still run `kubectl delete` directly. Close that
path too:

1. **Deny shell mutations in the agent.** Claude Code example
   (`.claude/settings.json`):

   ```json
   {
     "permissions": {
       "deny": [
         "Bash(kubectl apply:*)", "Bash(kubectl delete:*)", "Bash(kubectl patch:*)",
         "Bash(kubectl scale:*)", "Bash(kubectl edit:*)", "Bash(kubectl replace:*)",
         "Bash(kubectl rollout:*)", "Bash(helm install:*)", "Bash(helm upgrade:*)",
         "Bash(helm uninstall:*)", "Bash(kprompt * --approve*)"
       ]
     }
   }
   ```

   Other agents have their own approval or sandbox settings; use the
   equivalent there.

2. **Give the agent a read-only kubeconfig.** This is the stronger guarantee:
   bind the agent's credentials to a read-only RBAC role, and keep the
   write-capable context for your own terminal. kprompt honors kubeconfig RBAC;
   it never widens it. With [`require_alias_match`](./multi-cluster.md), kprompt also refuses to
   mutate unless the current context matches the alias you named.

## Safety

- **Read/plan only.** Every tool is non-mutating; `kprompt.plan` returns a
  `PlanResult` and stops.
- **No remote auto-apply.** The server never executes a mutation; `--approve` is
  not reachable over MCP.
- **Hard-denies intact.** Wipe-class / namespace-delete intents are refused
  regardless of caller.
- **Local trust.** stdio transport is scoped to the operator who launched the
  editor; there is no network listener.

## Quick manual check

```bash
printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize"}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' \
  | kprompt mcp serve
```
