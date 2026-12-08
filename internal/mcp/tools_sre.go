package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/kprompt/kprompt/internal/config"
)

// registerSRETools wires the read-only AI SRE reasoning tools (ADR-0024, T-069).
// Each compiles a canonical prompt onto its intent kind and returns an
// InvestigationDoc inside the PlanResult JSON. None apply a mutation.
func (s *Server) registerSRETools() {
	s.register(toolDef{
		Name:        "kprompt.investigate",
		Description: "Root-cause a workload with a multi-hop Service→Endpoints→Pods→Events→Logs walk. Returns an investigation PlanResult. Read-only.",
		InputSchema: sreSchema("Workload to investigate (e.g. \"payment-api\")."),
		Handler:     s.sreHandler("investigate %s"),
	})
	s.register(toolDef{
		Name:        "kprompt.why",
		Description: "Explain why a workload is failing/pending/crashing (causal analysis). Returns an investigation PlanResult. Read-only.",
		InputSchema: sreSchema("Workload to explain (e.g. \"ledger\")."),
		Handler:     s.sreHandler("why is %s failing"),
	})
	s.register(toolDef{
		Name:        "kprompt.timeline",
		Description: "Build a chronological timeline of what happened to a workload. Returns an investigation PlanResult. Read-only.",
		InputSchema: sreSchema("Workload to build a timeline for (e.g. \"api\")."),
		Handler:     s.sreHandler("timeline for %s"),
	})
	s.register(toolDef{
		Name:        "kprompt.impact",
		Description: "Compute reverse dependencies / blast radius — who consumes or depends on a live object. Returns an impact PlanResult. Read-only.",
		InputSchema: sreSchema("Service or Deployment to assess impact for (e.g. \"redis\")."),
		Handler:     s.sreHandler("impact of %s"),
	})
	s.register(toolDef{
		Name:        "kprompt.crypto",
		Description: "Cryptography inventory (CR-003): API server TLS version and key exchange (hybrid ML-KEM or classical), kubeconfig client cert, cert-manager lifetimes, TLS Secret keys and expiry (public cert only), Ingress/Gateway TLS, retired ingress-nginx, Istio/Linkerd mTLS, etcd encryption at rest, Trivy crypto-library CVEs; probe=true adds edge TLS handshakes. Cluster-wide unless namespace is set. Returns an investigation PlanResult. Read-only.",
		InputSchema: cryptoSchema(),
		Handler:     s.handleCrypto,
	})
}

// cryptoSchema is the input schema for kprompt.crypto: no target, optional scope.
func cryptoSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"namespace": map[string]any{
				"type":        "string",
				"description": "Optional namespace. Omit for a cluster-wide scan (includes API server and kubeconfig checks).",
			},
			"context": contextProperty(),
			"probe": map[string]any{
				"type":        "boolean",
				"description": "Opt in to one TLS handshake per edge endpoint (Ingress TLS hosts, Gateway HTTPS/TLS listeners, Istio Gateway TLS servers, LoadBalancer Services) from the machine running kprompt. Opens network connections; changes nothing. Default false.",
			},
		},
	}
}

// handleCrypto runs the read-only crypto inventory through the pipeline.
func (s *Server) handleCrypto(ctx context.Context, args map[string]any) (string, error) {
	probe, _ := args["probe"].(bool)
	return s.runPromptJSONWith(ctx, "crypto audit", strings.TrimSpace(strArg(args, "namespace")), strArg(args, "context"), func(cfg *config.Resolved) {
		cfg.Probe = probe
	})
}

// sreSchema builds the shared input schema for target-based SRE tools.
func sreSchema(targetDesc string) map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"target": map[string]any{
				"type":        "string",
				"description": targetDesc,
			},
			"namespace": map[string]any{
				"type":        "string",
				"description": "Optional namespace override.",
			},
			"context": contextProperty(),
		},
		"required": []any{"target"},
	}
}

// sreHandler returns a handler that formats promptFmt with the target argument
// and runs it through the read-only pipeline.
func (s *Server) sreHandler(promptFmt string) func(context.Context, map[string]any) (string, error) {
	return func(ctx context.Context, args map[string]any) (string, error) {
		target := strings.TrimSpace(strArg(args, "target"))
		if target == "" {
			return "", fmt.Errorf("target is required")
		}
		prompt := fmt.Sprintf(promptFmt, target)
		return s.runPromptJSON(ctx, prompt, strArg(args, "namespace"), strArg(args, "context"))
	}
}

// contextProperty is the shared optional kubeconfig context input.
func contextProperty() map[string]any {
	return map[string]any{
		"type":        "string",
		"description": "Optional kubeconfig context override.",
	}
}
