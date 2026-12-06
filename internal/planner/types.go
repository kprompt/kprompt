package planner

import "github.com/kprompt/kprompt/internal/intent"

// Op is a planned Kubernetes operation.
type Op string

const (
	OpCreate             Op = "create"
	OpUpdate             Op = "update"
	OpScale              Op = "scale"
	OpRollback           Op = "rollback"
	OpDelete             Op = "delete"
	OpGet                Op = "get"
	OpHelmRepo           Op = "helm-repo"
	OpHelmRepoUpdate     Op = "helm-repo-update"
	OpHelmInstall        Op = "helm-install"
	OpHelmUpgrade        Op = "helm-upgrade"
	OpWorkflowCreate     Op = "workflow-create"
	OpPipelineRunCreate  Op = "pipelinerun-create"
	OpScaledObjectCreate Op = "scaledobject-create"
	OpIstioTraffic       Op = "istio-traffic"
	OpClaimCreate        Op = "claim-create"
	OpGitOpsStatus       Op = "gitops-status"
	OpGitOpsSync         Op = "gitops-sync"
	OpPromQuery          Op = "prom-query"
	OpTraceQuery         Op = "trace-query"
	OpGrafanaQuery       Op = "grafana-query"
	OpOptimize           Op = "optimize"
	OpRoast              Op = "roast"
	OpGraph              Op = "graph"
	OpAudit              Op = "audit"
	OpCrypto             Op = "crypto"
	OpCleanup            Op = "cleanup"
	OpSearch             Op = "search"
	OpScore              Op = "score"
	OpArchitecture       Op = "architecture"
	OpLearn              Op = "learn"
	OpDrift              Op = "drift"
	// OpMergePatch applies Action.Manifest as a JSON merge patch to one named
	// custom resource through the dynamic client (CR-006 crypto migration plans).
	// Safety allows it only for the kinds and fields in MergePatchFields.
	OpMergePatch Op = "merge-patch"
	// OpJSONPatch applies Action.Manifest as an RFC 6902 JSON patch to one named
	// custom resource (Istio Gateway server TLS, list items addressed by index and
	// guarded by test operations). Safety allows it only for JSONPatchServerFields.
	OpJSONPatch Op = "json-patch"
)

// ObjectRef is a Kubernetes object identity.
type ObjectRef struct {
	APIVersion string
	Kind       string
	Name       string
	Namespace  string
}

// Action is one step in an execution plan.
type Action struct {
	Op       Op
	Object   ObjectRef
	Manifest string
	Diff     string
	Replicas *int32
	// Revision is the Deployment rollout target (nil = previous revision).
	Revision *int64
	// Backend is the integration owner (kubernetes, helm).
	Backend string
	// Command is the argv shown and executed for CLI backends (includes binary).
	Command []string
	// Create is the JSON object an OpMergePatch creates when its target does
	// not exist yet (only for kinds MergePatchCreatable allows).
	Create string
}

// ExecutionPlan is the reviewable output of planning.
type ExecutionPlan struct {
	Intent           intent.Intent
	Actions          []Action
	Summary          string
	RequiresApproval bool
	// BlastRadius is optional live enrichment for mutating plans (T-069).
	BlastRadius *BlastRadius
}
