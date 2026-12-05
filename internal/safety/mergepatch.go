package safety

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kprompt/kprompt/internal/planner"
)

// evaluateMergePatchPlan gates OpMergePatch actions (CR-006 crypto migration plans).
// Only allowlisted kinds and fields may change, every value must be a safe target
// value, and nothing may be removed. handled is false when the plan has no
// OpMergePatch action.
func evaluateMergePatchPlan(plan planner.ExecutionPlan) (res Result, handled bool) {
	risk := RiskMedium
	msg := "Certificate changes may make cert-manager renew now"
	for _, a := range plan.Actions {
		if a.Op != planner.OpMergePatch {
			continue
		}
		handled = true
		if err := checkMergePatch(a); err != nil {
			return Result{Risk: RiskDenied, Denied: true, Message: "🛡️ Refusing merge patch: " + err.Error()}, true
		}
		if a.Object.Kind == "PeerAuthentication" {
			risk = RiskHigh
			msg = "STRICT mTLS refuses plaintext: clients without a sidecar lose access"
		}
	}
	if !handled {
		return Result{}, false
	}
	return Result{Risk: risk, Message: msg}, true
}

func checkMergePatch(a planner.Action) error {
	ref := a.Object
	if strings.TrimSpace(ref.Name) == "" || isUnscoped(ref.Name) || strings.TrimSpace(ref.Namespace) == "" {
		return fmt.Errorf("%s needs one named object in a namespace", ref.Kind)
	}
	if _, ok := planner.MergePatchGVR(ref); !ok {
		return fmt.Errorf("%s %s is not an allowed target", ref.APIVersion, ref.Kind)
	}
	var patch map[string]any
	if err := json.Unmarshal([]byte(a.Manifest), &patch); err != nil || len(patch) == 0 {
		return fmt.Errorf("patch for %s/%s is not a JSON object", ref.Kind, ref.Name)
	}
	leaves := map[string]any{}
	flattenPatch("", patch, leaves)
	allowed := planner.MergePatchFields(ref)
	for path, v := range leaves {
		if !slices.Contains(allowed, path) {
			return fmt.Errorf("%s may not set %s (allowed: %s)", ref.Kind, path, strings.Join(allowed, ", "))
		}
		s, ok := v.(string)
		if !ok || s == "" {
			return fmt.Errorf("%s must be a non-empty string; removing fields is not allowed", path)
		}
		if err := checkPatchValue(path, s); err != nil {
			return err
		}
	}
	return checkRenewWindow(leaves)
}

func flattenPatch(prefix string, m map[string]any, out map[string]any) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		if child, ok := m[k].(map[string]any); ok {
			flattenPatch(path, child, out)
			continue
		}
		out[path] = m[k]
	}
}

func checkPatchValue(path, v string) error {
	switch path {
	case "spec.mtls.mode":
		if v != "STRICT" {
			return fmt.Errorf("spec.mtls.mode may only become STRICT, not %q", v)
		}
	case "spec.privateKey.rotationPolicy":
		if v != "Always" {
			return fmt.Errorf("spec.privateKey.rotationPolicy may only become Always, not %q", v)
		}
	case "spec.duration", "spec.renewBefore":
		if d, err := time.ParseDuration(v); err != nil || d < time.Hour {
			return fmt.Errorf("%s must be a duration of at least 1h, not %q", path, v)
		}
	}
	return nil
}

// checkRenewWindow keeps renewBefore shorter than duration when both change.
func checkRenewWindow(leaves map[string]any) error {
	d, okD := leaves["spec.duration"].(string)
	r, okR := leaves["spec.renewBefore"].(string)
	if !okD || !okR {
		return nil
	}
	dur, _ := time.ParseDuration(d)
	renew, _ := time.ParseDuration(r)
	if renew >= dur {
		return fmt.Errorf("spec.renewBefore (%s) must be shorter than spec.duration (%s)", r, d)
	}
	return nil
}
