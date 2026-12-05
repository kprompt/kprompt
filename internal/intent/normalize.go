package intent

import (
	"strings"

	"github.com/kprompt/kprompt/internal/tools/argo"
)

// NormalizeVerb adjusts intent kind using prompt phrasing when the model confuses similar verbs.
func NormalizeVerb(in Intent, prompt string) Intent {
	p := strings.ToLower(strings.TrimSpace(prompt))
	if strings.HasPrefix(p, "install ") && in.Kind == KindDeploy {
		in.Kind = KindInstall
	}
	in = NormalizeWorkflow(in, prompt)
	in = NormalizeTekton(in, prompt)
	in = NormalizeKEDA(in, prompt)
	in = NormalizeHPA(in, prompt)
	in = NormalizeIstio(in, prompt)
	in = NormalizeCrossplane(in, prompt)
	in = NormalizeGitOps(in, prompt)
	in = NormalizePerformance(in, prompt)
	in = NormalizeWhy(in, prompt)
	in = NormalizeTimeline(in, prompt)
	in = NormalizeImpact(in, prompt)
	in = NormalizeAudit(in, prompt)
	in = NormalizeCleanup(in, prompt)
	in = NormalizeSearch(in, prompt)
	in = NormalizeLearn(in, prompt)
	in = NormalizeDrift(in, prompt)
	in = NormalizeTrace(in, prompt)
	in = NormalizeDashboard(in, prompt)
	in = NormalizeOptimize(in, prompt)
	in = NormalizeRoast(in, prompt)
	in = NormalizeScore(in, prompt)
	in = NormalizeCrypto(in, prompt)
	in = NormalizeArchitecture(in, prompt)
	in = NormalizeInvestigate(in, prompt)
	return NormalizeGraph(in, prompt)
}

// NormalizeWorkflow maps workflow-shaped prompts to workflow intent and fills params.
func NormalizeWorkflow(in Intent, prompt string) Intent {
	if !LooksLikeWorkflowPrompt(prompt) {
		return in
	}
	p := strings.ToLower(strings.TrimSpace(prompt))
	if in.Kind == KindDeploy || in.Kind == KindUnknown {
		in.Kind = KindWorkflow
	}
	if in.Kind != KindWorkflow {
		return in
	}
	if in.Params == nil {
		in.Params = map[string]any{}
	}
	if _, ok := in.Task(); !ok {
		if strings.Contains(p, "train") {
			in.Params["task"] = "train"
		}
	}
	if _, ok := in.Model(); !ok {
		if m := argo.InferModelFromPrompt(prompt); m != "" {
			in.Params["model"] = m
		}
	}
	if strings.TrimSpace(in.Target.Name) == "" {
		task, _ := in.Task()
		if model, ok := in.Model(); ok {
			in.Target.Name = argo.DefaultWorkflowName(task, model)
		}
	}
	if strings.TrimSpace(in.Target.Kind) == "" {
		in.Target.Kind = "Workflow"
	}
	return in
}
