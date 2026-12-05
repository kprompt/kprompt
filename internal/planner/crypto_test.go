package planner

import (
	"testing"

	"github.com/kprompt/kprompt/internal/intent"
)

func TestBuildCrypto(t *testing.T) {
	plan, err := Build(intent.Intent{Kind: intent.KindCrypto, Target: intent.Target{Namespace: "payments"}})
	if err != nil {
		t.Fatal(err)
	}
	if plan.RequiresApproval || len(plan.Actions) != 1 || plan.Actions[0].Op != OpCrypto {
		t.Fatalf("plan=%+v", plan)
	}
	if got := plan.Actions[0].Object; got.Namespace != "payments" || got.Kind != "Namespace" {
		t.Fatalf("object=%+v", got)
	}

	cluster, err := Build(intent.Intent{
		Kind:   intent.KindCrypto,
		Target: intent.Target{Namespace: "default"},
		Params: map[string]any{"scope": "cluster"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := cluster.Actions[0].Object; got.Namespace != "" || got.Kind != "Cluster" {
		t.Fatalf("cluster scope should clear namespace: %+v", got)
	}
}
