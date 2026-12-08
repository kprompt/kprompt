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

// evaluateMergePatchPlan gates OpMergePatch and OpJSONPatch actions (crypto
// migration plans). Only allowlisted kinds and fields may change, every value must
// be a safe target value, and nothing may be removed. handled is false when the
// plan has neither.
func evaluateMergePatchPlan(plan planner.ExecutionPlan) (res Result, handled bool) {
	risk := RiskMedium
	msg := "Certificate changes may make cert-manager renew now"
	for _, a := range plan.Actions {
		check := checkMergePatch
		switch a.Op {
		case planner.OpMergePatch:
		case planner.OpJSONPatch:
			check = checkJSONPatch
		default:
			continue
		}
		handled = true
		if err := check(a); err != nil {
			return Result{Risk: RiskDenied, Denied: true, Message: "🛡️ Refusing " + string(a.Op) + ": " + err.Error()}, true
		}
		if r, m := mergePatchRisk(a); r == RiskHigh {
			risk, msg = r, m
		} else if risk != RiskHigh && m != "" {
			msg = m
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
	if err := checkLeaves(ref.Kind, leaves, allowed); err != nil {
		return err
	}
	if err := checkRenewWindow(leaves); err != nil {
		return err
	}
	return checkCreate(a)
}

func checkLeaves(kind string, leaves map[string]any, allowed []string) error {
	for path, v := range leaves {
		if !slices.Contains(allowed, path) {
			return fmt.Errorf("%s may not set %s (allowed: %s)", kind, path, strings.Join(allowed, ", "))
		}
		switch path {
		case "spec.tls.ecdhCurves":
			if err := checkCurves(v); err != nil {
				return err
			}
			continue
		case "spec.curvePreferences":
			if err := checkTraefikCurves(v); err != nil {
				return err
			}
			continue
		}
		s, ok := v.(string)
		if !ok || s == "" {
			return fmt.Errorf("%s must be a non-empty string; removing fields is not allowed", path)
		}
		if err := checkPatchValue(path, s); err != nil {
			return err
		}
	}
	return nil
}

// Key-exchange groups a curve list may name. The hybrid group must come first and
// at least one classical group must remain as a fallback.
var allowedCurves = []string{"X25519MLKEM768", "X25519", "P-256", "P-384", "P-521"}

func checkCurves(v any) error {
	list, ok := v.([]any)
	if !ok || len(list) < 2 {
		return fmt.Errorf("ecdhCurves must list X25519MLKEM768 first and keep a classical fallback")
	}
	classical := false
	for i, c := range list {
		name, _ := c.(string)
		if !slices.Contains(allowedCurves, name) {
			return fmt.Errorf("ecdhCurves: unknown group %q", c)
		}
		if i == 0 && name != "X25519MLKEM768" {
			return fmt.Errorf("ecdhCurves must start with X25519MLKEM768, not %q", name)
		}
		if i > 0 && name != "X25519MLKEM768" {
			classical = true
		}
	}
	if !classical {
		return fmt.Errorf("ecdhCurves must keep a classical fallback (X25519 or P-256)")
	}
	return nil
}

// checkCreate validates the object an OpMergePatch creates when its target is
// missing: same identity, one Gateway target, and only allowlisted TLS fields.
func checkCreate(a planner.Action) error {
	if strings.TrimSpace(a.Create) == "" {
		return nil
	}
	ref := a.Object
	if !planner.MergePatchCreatable(ref) {
		return fmt.Errorf("%s may not be created", ref.Kind)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(a.Create), &obj); err != nil {
		return fmt.Errorf("create manifest for %s/%s is not a JSON object", ref.Kind, ref.Name)
	}
	meta, _ := obj["metadata"].(map[string]any)
	if obj["apiVersion"] != ref.APIVersion || obj["kind"] != ref.Kind || meta["name"] != ref.Name || meta["namespace"] != ref.Namespace || len(meta) != 2 {
		return fmt.Errorf("create manifest must be exactly %s %s/%s (name and namespace only)", ref.Kind, ref.Namespace, ref.Name)
	}
	spec, _ := obj["spec"].(map[string]any)
	if len(obj) != 4 || spec == nil {
		return fmt.Errorf("create manifest may only hold apiVersion, kind, metadata and spec")
	}
	if err := checkSingleGatewayTarget(spec["targetRefs"]); err != nil {
		return err
	}
	tls, _ := spec["tls"].(map[string]any)
	if len(spec) != 2 || len(tls) == 0 {
		return fmt.Errorf("create manifest spec may only hold targetRefs and tls")
	}
	leaves := map[string]any{}
	flattenPatch("spec.tls", tls, leaves)
	return checkLeaves(ref.Kind, leaves, planner.MergePatchFields(ref))
}

func checkSingleGatewayTarget(v any) error {
	refs, _ := v.([]any)
	if len(refs) != 1 {
		return fmt.Errorf("create manifest must target exactly one Gateway")
	}
	r, _ := refs[0].(map[string]any)
	name, _ := r["name"].(string)
	if r["group"] != "gateway.networking.k8s.io" || r["kind"] != "Gateway" || name == "" || isUnscoped(name) || len(r) != 3 {
		return fmt.Errorf("create manifest must target one named Gateway (group, kind, name; no sectionName)")
	}
	return nil
}

const hybridFallbackMsg = "Hybrid key exchange first; clients without ML-KEM fall back to X25519 / P-256"

func mergePatchRisk(a planner.Action) (Risk, string) {
	switch {
	case a.Object.Kind == "PeerAuthentication":
		return RiskHigh, "STRICT mTLS refuses plaintext: clients without a sidecar lose access"
	case a.Object.Kind == "ClientTrafficPolicy" && strings.Contains(a.Manifest, "minVersion"):
		return RiskHigh, "TLS 1.3 minimum refuses clients that only speak TLS 1.2"
	case a.Object.Kind == "ClientTrafficPolicy":
		return RiskMedium, hybridFallbackMsg
	case a.Object.Kind == "TLSOption" && strings.Contains(a.Manifest, "minVersion"):
		return RiskHigh, "TLS 1.3 minimum refuses clients that only speak TLS 1.2"
	case a.Object.Kind == "TLSOption":
		return RiskMedium, "Hybrid key exchange added; clients without ML-KEM keep the classical groups"
	case a.Object.Kind == "HTTPProxy":
		return RiskHigh, "TLS 1.3 minimum refuses clients that only speak TLS 1.2 on this host"
	case a.Op == planner.OpJSONPatch && strings.Contains(a.Manifest, "minProtocolVersion"):
		return RiskHigh, "TLS 1.3 minimum refuses clients that only speak TLS 1.2"
	case a.Op == planner.OpJSONPatch:
		return RiskMedium, hybridFallbackMsg
	}
	return RiskMedium, ""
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
	case "spec.minVersion":
		if v != "VersionTLS13" {
			return fmt.Errorf("spec.minVersion may only become VersionTLS13, not %q", v)
		}
	case "spec.tls.minVersion", "spec.virtualhost.tls.minimumProtocolVersion":
		if v != "1.3" {
			return fmt.Errorf("%s may only become 1.3, not %q", path, v)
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

// Names Traefik's curvePreferences accepts (pkg/tls/certificate.go CurveIDs).
// A plan may only add X25519MLKEM768 in front of a list that keeps a classical group.
var traefikCurves = []string{
	"X25519MLKEM768", "x25519mlkem768", "SecP256r1MLKEM768", "secp256r1mlkem768",
	"SecP384r1MLKEM1024", "secp384r1mlkem1024", "MLKEM1024", "mlkem1024",
	"X25519", "x25519", "CurveP256", "secp256r1", "CurveP384", "secp384r1", "CurveP521", "secp521r1",
}

var traefikClassicalCurves = traefikCurves[8:]

func checkTraefikCurves(v any) error {
	list, ok := v.([]any)
	if !ok || len(list) < 2 {
		return fmt.Errorf("curvePreferences must list X25519MLKEM768 first and keep a classical group")
	}
	classical := false
	for i, c := range list {
		name, _ := c.(string)
		if !slices.Contains(traefikCurves, name) {
			return fmt.Errorf("curvePreferences: unknown group %q", c)
		}
		if i == 0 && name != "X25519MLKEM768" {
			return fmt.Errorf("curvePreferences must start with X25519MLKEM768, not %q", name)
		}
		classical = classical || slices.Contains(traefikClassicalCurves, name)
	}
	if !classical {
		return fmt.Errorf("curvePreferences must keep a classical group (X25519 or CurveP256)")
	}
	return nil
}
