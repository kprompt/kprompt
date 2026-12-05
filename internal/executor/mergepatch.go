package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/kprompt/kprompt/internal/planner"
)

// ApplyMergePatch applies approved OpMergePatch actions (CR-006) and checks that
// the object returned by the API server holds every patched value. It returns
// one line per verified object.
func ApplyMergePatch(ctx context.Context, dyn dynamic.Interface, plan planner.ExecutionPlan) ([]string, error) {
	if dyn == nil {
		return nil, fmt.Errorf("merge patch: no dynamic client")
	}
	var verified []string
	for _, a := range plan.Actions {
		if a.Op != planner.OpMergePatch {
			return verified, fmt.Errorf("executor: unsupported op %q in merge patch plan", a.Op)
		}
		gvr, ok := planner.MergePatchGVR(a.Object)
		if !ok {
			return verified, fmt.Errorf("merge patch: %s %s is not an allowed target", a.Object.APIVersion, a.Object.Kind)
		}
		var want map[string]any
		if err := json.Unmarshal([]byte(a.Manifest), &want); err != nil {
			return verified, fmt.Errorf("merge patch %s/%s: %w", a.Object.Kind, a.Object.Name, err)
		}
		got, err := dyn.Resource(gvr).Namespace(a.Object.Namespace).Patch(ctx, a.Object.Name, types.MergePatchType, []byte(a.Manifest), metav1.PatchOptions{FieldManager: FieldManager})
		if err != nil {
			return verified, fmt.Errorf("patch %s %s/%s: %w", a.Object.Kind, a.Object.Namespace, a.Object.Name, err)
		}
		fields, err := checkPatched(got, want)
		if err != nil {
			return verified, fmt.Errorf("verify %s %s/%s: %w", a.Object.Kind, a.Object.Namespace, a.Object.Name, err)
		}
		verified = append(verified, fmt.Sprintf("%s %s/%s: %s", a.Object.Kind, a.Object.Namespace, a.Object.Name, strings.Join(fields, ", ")))
	}
	return verified, nil
}

// checkPatched compares every string leaf of want with obj.
func checkPatched(obj *unstructured.Unstructured, want map[string]any) ([]string, error) {
	leaves := map[string]string{}
	collectLeaves(nil, want, leaves)
	paths := make([]string, 0, len(leaves))
	for p := range leaves {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var out []string
	for _, p := range paths {
		got, _, _ := unstructured.NestedString(obj.Object, strings.Split(p, ".")...)
		if got != leaves[p] {
			return nil, fmt.Errorf("%s is %q after patch, want %q", p, got, leaves[p])
		}
		out = append(out, p+"="+got)
	}
	return out, nil
}

func collectLeaves(prefix []string, m map[string]any, out map[string]string) {
	for k, v := range m {
		path := append(append([]string{}, prefix...), k)
		switch t := v.(type) {
		case map[string]any:
			collectLeaves(path, t, out)
		case string:
			out[strings.Join(path, ".")] = t
		}
	}
}
