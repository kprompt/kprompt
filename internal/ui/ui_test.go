package ui

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kprompt/kprompt/internal/intent"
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

func routePlanOutput(r ...string) string {
	return fmt.Sprintf("Aggregate plan:\n  %s\n", strings.Join(r, "\n  "))
}
