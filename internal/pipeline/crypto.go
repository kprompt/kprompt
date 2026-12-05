package pipeline

import (
	"context"
	"fmt"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/kprompt/kprompt/internal/cluster"
	"github.com/kprompt/kprompt/internal/cryptoaudit"
	"github.com/kprompt/kprompt/internal/incident"
	"github.com/kprompt/kprompt/internal/planner"
)

// optionalDynamic returns the injected dynamic client, or builds one from restCfg.
// It returns nil when neither is available; callers degrade instead of failing.
func optionalDynamic(injected dynamic.Interface, restCfg *rest.Config) dynamic.Interface {
	if injected != nil || restCfg == nil {
		return injected
	}
	if d, err := cluster.DynamicForConfig(restCfg); err == nil {
		return d
	}
	return nil
}

// runCryptoAudit runs the read-only crypto inventory (CR-003) for the plan's scope.
// probe opts in to edge TLS handshakes (CR-005).
func runCryptoAudit(ctx context.Context, plan planner.ExecutionPlan, prompt string, probe bool, client kubernetes.Interface, restCfg *rest.Config, dyn dynamic.Interface) (incident.Investigation, error) {
	req, err := cryptoAuditFromPlan(plan, prompt)
	if err != nil {
		return incident.Investigation{}, err
	}
	req.Probe = probe
	ana := &cryptoaudit.Analyzer{Client: client, Config: restCfg, Dynamic: optionalDynamic(dyn, restCfg)}
	inv, err := ana.Run(ctx, req)
	if err != nil {
		return incident.Investigation{}, cluster.Friendlier(fmt.Errorf("crypto audit: %w", err))
	}
	return inv, nil
}

func cryptoAuditFromPlan(plan planner.ExecutionPlan, prompt string) (cryptoaudit.Request, error) {
	if len(plan.Actions) == 0 {
		return cryptoaudit.Request{}, fmt.Errorf("crypto audit plan has no actions")
	}
	return cryptoaudit.Request{
		Namespace: plan.Actions[0].Object.Namespace,
		Prompt:    prompt,
	}, nil
}
