package ui

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/kprompt/kprompt/internal/intent"
	"github.com/kprompt/kprompt/internal/planner"
	"github.com/kprompt/kprompt/internal/safety"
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

func routePlanOutput(r ...string) string {
	return fmt.Sprintf("Aggregate plan:\n  %s\n", strings.Join(r, "\n  "))
}
