package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/kprompt/kprompt/internal/planner"
)

type jsonPatchOp struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value"`
}

// applyJSONPatch applies one approved OpJSONPatch. The API server rejects the
// whole patch when a test operation fails (the list changed since the plan was
// built). Every add/replace value is read back from the returned object.
func applyJSONPatch(ctx context.Context, dyn dynamic.Interface, a planner.Action) (string, error) {
	id := fmt.Sprintf("%s %s/%s", a.Object.Kind, a.Object.Namespace, a.Object.Name)
	gvr, ok := planner.JSONPatchGVR(a.Object)
	if !ok {
		return "", fmt.Errorf("json patch: %s %s is not an allowed target", a.Object.APIVersion, a.Object.Kind)
	}
	var ops []jsonPatchOp
	if err := json.Unmarshal([]byte(a.Manifest), &ops); err != nil {
		return "", fmt.Errorf("json patch %s: %w", id, err)
	}
	got, err := dyn.Resource(gvr).Namespace(a.Object.Namespace).Patch(ctx, a.Object.Name, types.JSONPatchType, []byte(a.Manifest), metav1.PatchOptions{FieldManager: FieldManager})
	if err != nil {
		return "", fmt.Errorf("patch %s: %w (if a test failed, the Gateway changed since the scan: re-run the audit)", id, err)
	}
	var fields []string
	for _, op := range ops {
		if op.Op != "add" && op.Op != "replace" {
			continue
		}
		want := valueString(op.Value)
		have := valueString(pointerValue(got.Object, op.Path))
		if have != want {
			return "", fmt.Errorf("verify %s: %s is %q after patch, want %q", id, op.Path, have, want)
		}
		fields = append(fields, op.Path+"="+have)
	}
	return id + ": " + strings.Join(fields, ", "), nil
}

// pointerValue resolves a JSON pointer (no escapes needed for the allowlisted paths).
func pointerValue(obj map[string]any, ptr string) any {
	var cur any = obj
	for _, part := range strings.Split(strings.TrimPrefix(ptr, "/"), "/") {
		switch t := cur.(type) {
		case map[string]any:
			cur = t[part]
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(t) {
				return nil
			}
			cur = t[i]
		default:
			return nil
		}
	}
	return cur
}

func valueString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case []any:
		parts := make([]string, 0, len(t))
		for _, e := range t {
			parts = append(parts, fmt.Sprint(e))
		}
		return strings.Join(parts, ",")
	default:
		return fmt.Sprint(t)
	}
}
