package planner

import (
	"fmt"
	"strings"

	"github.com/kprompt/kprompt/internal/intent"
)

// buildCrypto plans a read-only cryptography inventory (CR-003).
func buildCrypto(in intent.Intent) (ExecutionPlan, error) {
	scopeNS := strings.TrimSpace(in.Target.Namespace)
	if scope, ok := in.StringParam("scope"); ok && scope == "cluster" {
		scopeNS = ""
		in.Target.Namespace = ""
	}
	if in.Params == nil {
		in.Params = map[string]any{}
	}

	summary := "Crypto inventory of the cluster (read-only)"
	diff := "inspect API server TLS, kubeconfig client cert, cert-manager Certificates, TLS Secrets (public cert only), Ingress and Gateway TLS"
	if scopeNS != "" {
		summary = fmt.Sprintf("Crypto inventory of namespace %s (read-only)", scopeNS)
		diff = "inspect cert-manager Certificates, TLS Secrets (public cert only), Ingress and Gateway TLS"
	}
	if scopeNS == "" {
		in.Target.Kind = "Cluster"
	} else {
		in.Target.Kind = "Namespace"
	}

	return ExecutionPlan{
		Intent: in,
		Actions: []Action{{
			Op:      OpCrypto,
			Backend: "cryptoaudit",
			Object: ObjectRef{
				Kind:      in.Target.Kind,
				Namespace: scopeNS,
			},
			Diff: diff,
		}},
		Summary:          summary,
		RequiresApproval: false,
	}, nil
}
