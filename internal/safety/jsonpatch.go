package safety

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kprompt/kprompt/internal/planner"
)

// Item fields every changed list item must be pinned to with a test operation,
// so the patch fails instead of changing the wrong item when the list moved.
var jsonPatchGuards = []string{"port/number", "tls/mode"}

type jsonPatchOp struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value"`
}

// checkJSONPatch gates an OpJSONPatch (Istio Gateway server TLS). Allowed: test
// operations on the guard fields, and add/replace on the allowlisted item fields
// with safe values, each on an item pinned by both guards earlier in the patch.
func checkJSONPatch(a planner.Action) error {
	ref := a.Object
	if strings.TrimSpace(ref.Name) == "" || isUnscoped(ref.Name) || strings.TrimSpace(ref.Namespace) == "" {
		return fmt.Errorf("%s needs one named object in a namespace", ref.Kind)
	}
	if _, ok := planner.JSONPatchGVR(ref); !ok {
		return fmt.Errorf("%s %s is not an allowed json-patch target", ref.APIVersion, ref.Kind)
	}
	if strings.TrimSpace(a.Create) != "" {
		return fmt.Errorf("%s may not be created", ref.Kind)
	}
	var ops []jsonPatchOp
	if err := json.Unmarshal([]byte(a.Manifest), &ops); err != nil || len(ops) == 0 {
		return fmt.Errorf("patch for %s/%s is not a JSON patch list", ref.Kind, ref.Name)
	}
	listPath, fields := planner.JSONPatchServerFields(ref)
	guarded := map[int][]string{}
	changes := 0
	for _, op := range ops {
		idx, field, err := splitItemPath(op.Path, listPath)
		if err != nil {
			return err
		}
		switch op.Op {
		case "test":
			if !slices.Contains(jsonPatchGuards, field) || op.Value == nil {
				return fmt.Errorf("test operations may only pin %s of an item, not %s", strings.Join(jsonPatchGuards, " and "), op.Path)
			}
			guarded[idx] = append(guarded[idx], field)
		case "add", "replace":
			if err := checkItemChange(op, field, fields, guarded[idx]); err != nil {
				return err
			}
			changes++
		default:
			return fmt.Errorf("json-patch operation %q is not allowed (only test, add, replace)", op.Op)
		}
	}
	if changes == 0 {
		return fmt.Errorf("patch for %s/%s changes nothing", ref.Kind, ref.Name)
	}
	return nil
}

func checkItemChange(op jsonPatchOp, field string, allowed, guards []string) error {
	if !slices.Contains(allowed, field) {
		return fmt.Errorf("may not set %s (allowed per item: %s)", op.Path, strings.Join(allowed, ", "))
	}
	for _, g := range jsonPatchGuards {
		if !slices.Contains(guards, g) {
			return fmt.Errorf("%s changes an item not pinned by a test on %s", op.Path, g)
		}
	}
	switch field {
	case "tls/ecdhCurves":
		return checkCurves(op.Value)
	case "tls/minProtocolVersion":
		if op.Value != "TLSV1_3" {
			return fmt.Errorf("tls.minProtocolVersion may only become TLSV1_3, not %v", op.Value)
		}
	}
	return nil
}

// splitItemPath parses <listPath>/<index>/<field> into the index and the field.
func splitItemPath(path, listPath string) (int, string, error) {
	rest, ok := strings.CutPrefix(path, listPath+"/")
	if listPath == "" || !ok {
		return 0, "", fmt.Errorf("path %s is outside %s", path, listPath)
	}
	idxStr, field, ok := strings.Cut(rest, "/")
	idx, err := strconv.Atoi(idxStr)
	if !ok || err != nil || idx < 0 || field == "" {
		return 0, "", fmt.Errorf("path %s must address one item by index", path)
	}
	return idx, field, nil
}
