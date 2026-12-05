package safety

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/kprompt/kprompt/internal/intent"
	"github.com/kprompt/kprompt/internal/planner"
)

// Risk levels for an execution plan.
type Risk string

const (
	RiskLow    Risk = "low"
	RiskMedium Risk = "medium"
	RiskHigh   Risk = "high"
	RiskDenied Risk = "denied"
)

// Result is the outcome of a safety evaluation.
type Result struct {
	Risk    Risk
	Denied  bool
	Message string
}

var hardDenyPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(delete(?:d|ing)?|remove(?:d|ing)?|wipe(?:d|ing)?|destroy(?:ed|ing)?|drop(?:ped|ping)?)\b.*\b(cluster|everything|all\s+namespaces)\b`),
	regexp.MustCompile(`(?i)\b(cluster)\b.*\b(delete(?:d|ing)?|remove(?:d|ing)?|wipe(?:d|ing)?|destroy(?:ed|ing)?)\b`),
	regexp.MustCompile(`(?i)\bwipe\s+(the\s+)?cluster\b`),
	regexp.MustCompile(`(?i)\bdelete\s+all\s+(pods|deployments|resources|namespaces|services)\b`),
	regexp.MustCompile(`(?i)\b(delete|remove|wipe)\s+(the\s+)?namespace\b`),
	regexp.MustCompile(`(?i)\bf\*?cking\s+cluster\b`),
}

// CheckPrompt hard-denies destructive natural-language prompts before LLM spend.
func CheckPrompt(prompt string) Result {
	p := strings.TrimSpace(prompt)
	for _, re := range hardDenyPatterns {
		if re.MatchString(p) {
			return Result{
				Risk:    RiskDenied,
				Denied:  true,
				Message: WipeDenyMessage(p),
			}
		}
	}
	if helmDenied := CheckHelmPrompt(p); helmDenied.Denied {
		return helmDenied
	}
	if argoDenied := CheckArgoPrompt(p); argoDenied.Denied {
		return argoDenied
	}
	if tektonDenied := CheckTektonPrompt(p); tektonDenied.Denied {
		return tektonDenied
	}
	if kedaDenied := CheckKEDAPrompt(p); kedaDenied.Denied {
		return kedaDenied
	}
	if hpaDenied := CheckHPAPrompt(p); hpaDenied.Denied {
		return hpaDenied
	}
	if istioDenied := CheckIstioPrompt(p); istioDenied.Denied {
		return istioDenied
	}
	if xpDenied := CheckCrossplanePrompt(p); xpDenied.Denied {
		return xpDenied
	}
	if gitopsDenied := CheckGitOpsPrompt(p); gitopsDenied.Denied {
		return gitopsDenied
	}
	return Result{Risk: RiskLow}
}

// EvaluatePlan scores a plan and may deny unsafe actions.
func EvaluatePlan(plan planner.ExecutionPlan) Result {
	if plan.Intent.Kind == intent.KindDeny {
		return Result{
			Risk:    RiskDenied,
			Denied:  true,
			Message: "🛡️ Intent classified as deny — aborting",
		}
	}
	for _, a := range plan.Actions {
		if a.Op != planner.OpDelete {
			continue
		}
		if strings.TrimSpace(a.Object.Name) == "" || isUnscoped(a.Object.Name) {
			return Result{
				Risk:    RiskDenied,
				Denied:  true,
				Message: "🛡️ Refusing unscoped delete — name a single resource",
			}
		}
		if strings.EqualFold(a.Object.Kind, "Namespace") {
			return Result{
				Risk:    RiskDenied,
				Denied:  true,
				Message: "🛡️ Refusing namespace deletion",
			}
		}
		switch strings.ToLower(a.Object.Kind) {
		case "pod", "deployment", "service", "job", "replicaset":
			// Named Job / ReplicaSet deletes are allowed for cleanup remediations.
		case "configmap", "secret":
			// ConfigMap/Secret deletes require Intent.Params.confirm_orphans
			// (stricter cleanup orphan gate — false positives are common).
			if !paramTruthy(plan.Intent.Params, "confirm_orphans") {
				return Result{
					Risk:    RiskDenied,
					Denied:  true,
					Message: fmt.Sprintf("🛡️ Refusing delete of %s (allowed: Pod, Deployment, Service, Job, ReplicaSet; ConfigMap/Secret only with confirm_orphans)", a.Object.Kind),
				}
			}
		case "":
			return Result{
				Risk:    RiskDenied,
				Denied:  true,
				Message: "🛡️ Refusing delete without a resource kind",
			}
		default:
			return Result{
				Risk:    RiskDenied,
				Denied:  true,
				Message: fmt.Sprintf("🛡️ Refusing delete of %s (allowed: Pod, Deployment, Service, Job, ReplicaSet; ConfigMap/Secret only with confirm_orphans)", a.Object.Kind),
			}
		}
	}
	if helmDenied := evaluateHelmPlan(plan); helmDenied.Denied {
		return helmDenied
	}
	if argoDenied := evaluateArgoPlan(plan); argoDenied.Denied {
		return argoDenied
	}
	if tektonDenied := evaluateTektonPlan(plan); tektonDenied.Denied {
		return tektonDenied
	}
	if kedaDenied := evaluateKEDAPlan(plan); kedaDenied.Denied {
		return kedaDenied
	}
	if hpaDenied := evaluateHPAPlan(plan); hpaDenied.Denied {
		return hpaDenied
	}
	if istioDenied := evaluateIstioPlan(plan); istioDenied.Denied {
		return istioDenied
	}
	if xpDenied := evaluateCrossplanePlan(plan); xpDenied.Denied {
		return xpDenied
	}
	if gitopsDenied := evaluateGitOpsPlan(plan); gitopsDenied.Denied {
		return gitopsDenied
	}
	if mp, ok := evaluateMergePatchPlan(plan); ok {
		return mp
	}
	switch plan.Intent.Kind {
	case intent.KindDelete:
		return Result{Risk: RiskHigh, Message: "Delete requires approval"}
	case intent.KindCrossplane:
		return Result{Risk: RiskHigh, Message: "Cloud claim requires strong approval"}
	case intent.KindGitOps:
		if plan.RequiresApproval {
			return Result{Risk: RiskMedium, Message: "GitOps sync requires approval"}
		}
		return Result{Risk: RiskLow}
	case intent.KindScale, intent.KindDeploy, intent.KindInstall, intent.KindUpgrade, intent.KindRollback, intent.KindPatch, intent.KindWorkflow, intent.KindTekton, intent.KindKEDA, intent.KindHPA:
		return Result{Risk: RiskMedium, Message: "Mutation requires approval"}
	case intent.KindGet, intent.KindExplain, intent.KindInvestigate, intent.KindWhy, intent.KindTimeline, intent.KindImpact, intent.KindAudit, intent.KindCrypto, intent.KindCleanup, intent.KindSearch, intent.KindScore, intent.KindArchitecture, intent.KindLearn, intent.KindDrift, intent.KindLogs, intent.KindDescribe, intent.KindPerformance, intent.KindTrace, intent.KindDashboard, intent.KindOptimize, intent.KindRoast, intent.KindGraph, intent.KindIstio:
		// Generic Kubernetes reads, learn/drift reports, and optimize (including Secret) are RiskLow.
		// Authorization is the caller's kubeconfig RBAC — no special Secret redaction or deny.
		// Mutating unknown kinds remains denied above; generic mutate is out of scope (T-048).
		// Optimize reports are RiskLow. Optional follow-up scale/patch plans from T-057
		// are evaluated as their own KindScale/KindPatch plans (RiskMedium) when offered.
		// Drift/learn scans are read-only; approve-gated sync follow-ups are separate KindGitOps plans.
		return Result{Risk: RiskLow}
	default:
		return Result{Risk: RiskHigh, Message: fmt.Sprintf("Unknown or unsupported intent %q", plan.Intent.Kind)}
	}
}

func isUnscoped(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "*", "all", "everything", "--all", "any":
		return true
	default:
		return false
	}
}

// paramTruthy reports whether params[key] is bool true or string "true".
func paramTruthy(params map[string]any, key string) bool {
	if params == nil {
		return false
	}
	v, ok := params[key]
	if !ok || v == nil {
		return false
	}
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return strings.EqualFold(b, "true")
	default:
		return false
	}
}
