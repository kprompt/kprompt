package ui

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kprompt/kprompt/internal/intent"
	"github.com/kprompt/kprompt/internal/optimize"
	"github.com/kprompt/kprompt/internal/planner"
	"github.com/kprompt/kprompt/internal/safety"
	toolotel "github.com/kprompt/kprompt/internal/tools/otel"
)

func TestPrintRoutePlan(t *testing.T) {
	type routePlanStub struct {
		summary  string
		approval bool
	}

	t.Setenv("NO_COLOR", "1")
	tests := map[string]struct {
		plans []routePlanStub
		steps []string
		risks []safety.Result
		want  string
	}{
		"empty step": {
			plans: []routePlanStub{{summary: "Scale Deployment/api"}},
			steps: nil,
			risks: []safety.Result{{Risk: safety.RiskHigh}},
			want:  routePlanOutput("1.  — Scale Deployment/api · risk=high"),
		},
		"empty summary": {
			plans: []routePlanStub{{summary: ""}},
			steps: []string{"first step"},
			risks: []safety.Result{{Risk: safety.RiskHigh}},
			want:  routePlanOutput("1. first step — scale · risk=high"),
		},
		"empty risks": {
			plans: []routePlanStub{{summary: "scale deployment/api"}},
			steps: []string{"first step"},
			risks: nil,
			want:  routePlanOutput("1. first step — scale deployment/api · risk=low"),
		},
		"required approval": {
			plans: []routePlanStub{{summary: "scale deployment/api", approval: true}},
			steps: []string{"first step"},
			risks: []safety.Result{{Risk: safety.RiskMedium}},
			want:  routePlanOutput("1. first step — scale deployment/api · risk=medium [needs approval]"),
		},
		"ordered plan list": {
			plans: []routePlanStub{
				{summary: "scale deployment/client"},
				{summary: "scale deployment/api", approval: true},
			},
			steps: []string{"first prompt", "second prompt"},
			risks: []safety.Result{{Risk: safety.RiskLow}, {Risk: safety.RiskHigh}},
			want: routePlanOutput(
				"1. first prompt — scale deployment/client · risk=low",
				"2. second prompt — scale deployment/api · risk=high [needs approval]",
			),
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			plans := make([]planner.ExecutionPlan, 0, len(tc.plans))
			for _, planStub := range tc.plans {
				plans = append(plans, planner.ExecutionPlan{
					Intent:           intent.Intent{Kind: intent.KindScale},
					Summary:          planStub.summary,
					RequiresApproval: planStub.approval,
				})
			}
			PrintRoutePlan(&buf, tc.steps, plans, tc.risks)
			if got, want := buf.String(), tc.want; got != want {
				t.Errorf("\nwant:\n%q\ngot:\n%q\n", want, got)
			}
		})
	}
}

func TestPrintRouteStep(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	tests := map[string]struct {
		prompt string
		index  int
		total  int
		want   string
	}{
		"typical step": {
			prompt: "scale deployment/api",
			index:  3,
			total:  5,
			want:   "\nStep 3/5: scale deployment/api\n",
		},
		"empty prompt": {
			index: 9,
			total: 11,
			want:  "\nStep 9/11: \n",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			PrintRouteStep(&buf, tc.index, tc.total, tc.prompt)
			if want, got := tc.want, buf.String(); got != want {
				t.Errorf("\nwant:\n%q\ngot:\n%q\n", want, got)
			}
		})
	}
}

func TestPrintRouteStopped(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	tests := map[string]struct {
		reason string
		index  int
		want   string
	}{
		"typical stop": {
			reason: "route was not approved",
			index:  5,
			want:   "Route stopped at step 5: route was not approved\n",
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			PrintRouteStopped(&buf, tc.index, tc.reason)
			if want, got := tc.want, buf.String(); got != want {
				t.Errorf("\nwant:\n%q\ngot:\n%q\n", want, got)
			}
		})
	}
}

func TestPrintTrace(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	tests := map[string]struct {
		report toolotel.TraceReport
		want   string
	}{
		"root service only": {
			report: toolotel.TraceReport{Trace: toolotel.Trace{RootService: "root service"}},
			want:   "Trace: \nRoot:  root service (0s)\nSpans:\n  (no spans)\n",
		},
		"root operation only": {
			report: toolotel.TraceReport{Trace: toolotel.Trace{RootOperation: "root operation"}},
			want:   "Trace: \nRoot:  root operation (0s)\nSpans:\n  (no spans)\n",
		},
		"full trace": {
			report: toolotel.TraceReport{
				Trace: toolotel.Trace{
					TraceID:       "abc123",
					RootService:   "checkout",
					RootOperation: "POST /orders",
					Duration:      300 * time.Millisecond,
				},
				Summary: "payments dominates the request",
				Spans: []toolotel.SpanRow{
					{Depth: 0, Span: toolotel.Span{Service: "checkout", Operation: "POST /orders", Duration: 300 * time.Millisecond, Status: "ok"}},
					{Depth: 1, Span: toolotel.Span{Service: "payments", Operation: "charge", Duration: 250 * time.Millisecond, Status: "error"}},
				},
				Bottlenecks: []toolotel.Bottleneck{
					{Message: "payments: charge took 83% of the trace"},
					{Message: "payments: charge returned error"},
				},
			},
			want: "Trace: abc123\n" +
				"Root:  checkout — POST /orders (300ms)\n" +
				"Summary: payments dominates the request\n" +
				"Spans:\n" +
				"  └─ checkout: POST /orders (300ms) [ok]\n" +
				"    └─ payments: charge (250ms) [error]\n" +
				"Bottlenecks:\n" +
				"  - payments: charge took 83% of the trace\n" +
				"  - payments: charge returned error\n",
		},
		"no root": {
			report: toolotel.TraceReport{Trace: toolotel.Trace{TraceID: "abc123"}},
			want:   "Trace: abc123\nSpans:\n  (no spans)\n",
		},
		"spans from trace fallback": {
			report: toolotel.TraceReport{Trace: toolotel.Trace{
				TraceID: "abc123",
				Spans: []toolotel.Span{
					{SpanID: "1", Service: "checkout", Operation: "POST /orders", Duration: 300 * time.Millisecond},
					{SpanID: "2", ParentSpanID: "1", Service: "payments", Operation: "charge", Duration: 250 * time.Millisecond},
				},
			}},
			want: "Trace: abc123\n" +
				"Spans:\n" +
				"  └─ checkout: POST /orders (300ms)\n" +
				"    └─ payments: charge (250ms)\n",
		},
		"span without service and status": {
			report: toolotel.TraceReport{Spans: []toolotel.SpanRow{
				{Span: toolotel.Span{Operation: "charge", Duration: 250 * time.Millisecond}},
			}},
			want: "Trace: \nSpans:\n  └─ charge (250ms)\n",
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			PrintTrace(&out, tc.report)
			if want, got := tc.want, out.String(); got != want {
				t.Errorf("\nwant:\n%q\ngot:\n%q\n", want, got)
			}
		})
	}
}

func TestPrintOptimizeReport(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	ready := optimize.SectionStatus{Status: "ready"}
	readySections := optimize.Sections{Inventory: ready, Idle: ready, Rightsizing: ready, HPA: ready}
	readySectionsOut := "Sections:\n" +
		"  - inventory: ready — ready\n" +
		"  - idle: ready — ready\n" +
		"  - rightsizing: ready — ready\n" +
		"  - hpa: ready — ready\n"

	// 41 workloads: only the first 40 are printed, then a "… N more" line.
	var manyWorkloads []optimize.Workload
	var manyWorkloadsOut strings.Builder
	for i := range 41 {
		wl := optimize.Workload{Kind: "Deployment", Namespace: "shop", Name: fmt.Sprintf("app-%d", i), Replicas: 1, ReadyReplicas: 1}
		manyWorkloads = append(manyWorkloads, wl)
		if i < 40 {
			fmt.Fprintf(&manyWorkloadsOut, "  - shop/app-%d Deployment  replicas 1/1  -\n", i)
		}
	}
	manyWorkloadsOut.WriteString("  … 1 more workloads\n")

	tests := map[string]struct {
		report optimize.Report
		want   string
	}{
		"full report": {
			report: optimize.Report{
				Scope:          "namespace",
				Namespace:      "shop",
				ClusterContext: "prod",
				Window:         "7d",
				Summary:        "2 workloads scanned",
				Findings: []optimize.Finding{
					{Severity: "high", Title: "No limits", Message: "api has no memory limit", ClusterContext: "prod"},
				},
				Workloads: []optimize.Workload{
					{Kind: "Deployment", Namespace: "shop", Name: "api", Replicas: 3, ReadyReplicas: 2,
						CPURequest: "100m", MemoryRequest: "128Mi", CPULimit: "500m", MemoryLimit: "256Mi"},
				},
				Idle: []optimize.IdleWorkload{
					{Message: "worker uses 2% of requested CPU", CostNote: "~$12/mo"},
				},
				Rightsizing: []optimize.RightsizingDelta{
					{Message: "api cpu request 100m → 50m", CostNote: "~$4/mo"},
				},
				HPA: []optimize.HPAHint{
					{Message: "api HPA is at max replicas"},
				},
				Suggestions: []optimize.Suggestion{
					{Title: "Lower CPU", Message: "api is over-provisioned", ActionHint: "patch-resources"},
				},
				Sections: optimize.Sections{
					Inventory:   optimize.SectionStatus{Status: "ready", Message: "1 workload"},
					Idle:        ready,
					Rightsizing: ready,
					HPA:         optimize.SectionStatus{Status: "skipped", Message: "no HPA API"},
				},
			},
			want: "Optimize: namespace/shop @prod (7d)\n" +
				"Summary:  2 workloads scanned\n" +
				"Findings:\n" +
				"  - [high] [prod] No limits: api has no memory limit\n" +
				"Inventory:\n" +
				"  - shop/api Deployment  replicas 2/3  cpuReq=100m memReq=128Mi cpuLim=500m memLim=256Mi\n" +
				"Idle:\n" +
				"  - worker uses 2% of requested CPU\n" +
				"    ~$12/mo\n" +
				"Rightsizing:\n" +
				"  - api cpu request 100m → 50m\n" +
				"    ~$4/mo\n" +
				"HPA:\n" +
				"  - api HPA is at max replicas\n" +
				"Suggestions:\n" +
				"  - Lower CPU: api is over-provisioned (patch-resources)\n" +
				"Sections:\n" +
				"  - inventory: ready — 1 workload\n" +
				"  - idle: ready — ready\n" +
				"  - rightsizing: ready — ready\n" +
				"  - hpa: skipped — no HPA API\n",
		},
		"minimal report": {
			report: optimize.Report{Scope: "cluster", Summary: "nothing to report"},
			want: "Optimize: cluster\n" +
				"Summary:  nothing to report\n" +
				"Sections:\n" +
				"  - inventory:  — \n" +
				"  - idle:  — \n" +
				"  - rightsizing:  — \n" +
				"  - hpa:  — \n",
		},
		"finding without cluster context": {
			report: optimize.Report{
				Scope:    "cluster",
				Findings: []optimize.Finding{{Severity: "low", Title: "Old image", Message: "api uses :latest"}},
				Sections: readySections,
			},
			want: "Optimize: cluster\nSummary:  \n" +
				"Findings:\n" +
				"  - [low] Old image: api uses :latest\n" +
				readySectionsOut,
		},
		"workload resource fallbacks": {
			report: optimize.Report{
				Scope: "cluster",
				Workloads: []optimize.Workload{
					{Kind: "Deployment", Namespace: "shop", Name: "api", Replicas: 1, ReadyReplicas: 1, MissingReq: true},
					{Kind: "StatefulSet", Namespace: "shop", Name: "db", Replicas: 1, ReadyReplicas: 0},
				},
				Sections: readySections,
			},
			want: "Optimize: cluster\nSummary:  \n" +
				"Inventory:\n" +
				"  - shop/api Deployment  replicas 1/1  no requests/limits\n" +
				"  - shop/db StatefulSet  replicas 0/1  -\n" +
				readySectionsOut,
		},
		"inventory truncated after 40 rows": {
			report: optimize.Report{Scope: "cluster", Workloads: manyWorkloads, Sections: readySections},
			want: "Optimize: cluster\nSummary:  \n" +
				"Inventory:\n" +
				manyWorkloadsOut.String() +
				readySectionsOut,
		},
		"cost note already in message": {
			report: optimize.Report{
				Scope:       "cluster",
				Idle:        []optimize.IdleWorkload{{Message: "worker is idle (~$12/mo)", CostNote: "~$12/mo"}},
				Rightsizing: []optimize.RightsizingDelta{{Message: "lower api cpu (~$4/mo)", CostNote: "~$4/mo"}},
				Sections:    readySections,
			},
			want: "Optimize: cluster\nSummary:  \n" +
				"Idle:\n" +
				"  - worker is idle (~$12/mo)\n" +
				"Rightsizing:\n" +
				"  - lower api cpu (~$4/mo)\n" +
				readySectionsOut,
		},
		"suggestion without action hint": {
			report: optimize.Report{
				Scope:       "cluster",
				Suggestions: []optimize.Suggestion{{Title: "Review", Message: "check api replicas"}},
				Sections:    readySections,
			},
			want: "Optimize: cluster\nSummary:  \n" +
				"Suggestions:\n" +
				"  - Review: check api replicas\n" +
				readySectionsOut,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			PrintOptimizeReport(&out, tc.report)
			if want, got := tc.want, out.String(); got != want {
				t.Errorf("\nwant:\n%q\ngot:\n%q\n", want, got)
			}
		})
	}
}

func routePlanOutput(r ...string) string {
	return fmt.Sprintf("Aggregate plan:\n  %s\n", strings.Join(r, "\n  "))
}
