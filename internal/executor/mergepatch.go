package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/kprompt/kprompt/internal/planner"
)

// ApplyMergePatch applies approved OpMergePatch and OpJSONPatch actions (crypto
// migration plans) and checks that the object returned by the API server holds
// every patched value. It returns one line per verified object.
func ApplyMergePatch(ctx context.Context, dyn dynamic.Interface, plan planner.ExecutionPlan) ([]string, error) {
	if dyn == nil {
		return nil, fmt.Errorf("merge patch: no dynamic client")
	}
	var verified []string
	for _, a := range plan.Actions {
		if a.Op == planner.OpJSONPatch {
			line, err := applyJSONPatch(ctx, dyn, a)
			if err != nil {
				return verified, err
			}
			verified = append(verified, line)
			continue
		}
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
		res := dyn.Resource(gvr).Namespace(a.Object.Namespace)
		got, err := res.Patch(ctx, a.Object.Name, types.MergePatchType, []byte(a.Manifest), metav1.PatchOptions{FieldManager: FieldManager})
		if apierrors.IsNotFound(err) && strings.TrimSpace(a.Create) != "" && planner.MergePatchCreatable(a.Object) {
			got, err = createObject(ctx, res, a.Create)
		}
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

func createObject(ctx context.Context, res dynamic.ResourceInterface, manifest string) (*unstructured.Unstructured, error) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(manifest), &obj); err != nil {
		return nil, fmt.Errorf("create manifest: %w", err)
	}
	return res.Create(ctx, &unstructured.Unstructured{Object: obj}, metav1.CreateOptions{FieldManager: FieldManager})
}

// checkPatched compares every leaf of want (strings and string lists) with obj.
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
		got := leafString(obj.Object, strings.Split(p, "."))
		if got != leaves[p] {
			return nil, fmt.Errorf("%s is %q after patch, want %q", p, got, leaves[p])
		}
		out = append(out, p+"="+got)
	}
	return out, nil
}

func leafString(obj map[string]any, path []string) string {
	if list, ok, _ := unstructured.NestedStringSlice(obj, path...); ok {
		return strings.Join(list, ",")
	}
	s, _, _ := unstructured.NestedString(obj, path...)
	return s
}

func collectLeaves(prefix []string, m map[string]any, out map[string]string) {
	for k, v := range m {
		path := append(append([]string{}, prefix...), k)
		key := strings.Join(path, ".")
		switch t := v.(type) {
		case map[string]any:
			collectLeaves(path, t, out)
		case string:
			out[key] = t
		case []any:
			parts := make([]string, 0, len(t))
			for _, e := range t {
				parts = append(parts, fmt.Sprint(e))
			}
			out[key] = strings.Join(parts, ",")
		}
	}
}
