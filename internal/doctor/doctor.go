// Package doctor runs local health checks for `kprompt doctor`.
package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kprompt/kprompt/internal/config"
	"github.com/kprompt/kprompt/internal/learn"
	"github.com/kprompt/kprompt/internal/llm"
	"github.com/kprompt/kprompt/internal/team"
	"github.com/kprompt/kprompt/internal/tools"
)

// Severity of a check outcome.
type Severity string

const (
	Pass Severity = "pass"
	Fail Severity = "fail"
	Skip Severity = "skip" // optional / not enrolled
	Warn Severity = "warn" // usable but degraded
)

// Check is one doctor row.
type Check struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Status   Severity `json:"status"`
	Detail   string   `json:"detail"`
	Hint     string   `json:"hint,omitempty"`
	Required bool     `json:"required"`
}

// Report is the full doctor result.
type Report struct {
	Checks  []Check   `json:"checks"`
	OK      bool      `json:"ok"`
	Checked time.Time `json:"checked_at"`
}

// Options configures Run.
type Options struct {
	Context string // kube context override
	// Me probes Team /v1/me when a token is present. nil = use real HTTP client.
	Me func(ctx context.Context, apiURL, token string) (team.MeResponse, error)
	// Detect overrides tools.Detect (tests).
	Detect func(ctx context.Context, opts tools.DetectOptions) (*tools.Registry, error)
	// ProbeAgentEgress overrides the cluster NetworkPolicy advisory (tests).
	ProbeAgentEgress ProbeAgentEgress
}

// Run executes required + optional checks. Does not print secrets.
func Run(ctx context.Context, opts Options) (Report, error) {
	file, err := config.LoadFile()
	if err != nil {
		return Report{}, err
	}
	detect := opts.Detect
	if detect == nil {
		detect = tools.Detect
	}
	me := opts.Me
	if me == nil {
		me = defaultMe
	}
	probeEgress := opts.ProbeAgentEgress
	if probeEgress == nil {
		probeEgress = defaultProbeAgentEgress
	}

	kubeCtx := first(opts.Context, file.Context)

	var checks []Check
	checks = append(checks, checkConfig(file))
	checks = append(checks, checkLLM(file))
	checks = append(checks, checkEndpointURLs(file))

	reg, err := detect(ctx, tools.DetectOptions{
		Context: kubeCtx,
		File:    file,
	})
	if err != nil {
		checks = append(checks, Check{
			ID:       "kubernetes",
			Name:     "Kubernetes",
			Status:   Fail,
			Detail:   err.Error(),
			Hint:     "Fix kubeconfig / context, then re-run: kprompt doctor",
			Required: true,
		})
	} else {
		checks = append(checks, checkKubernetes(reg))
		checks = append(checks, checkToolsSummary(reg)...)
		sum, probeErr := probeEgress(ctx, kubeCtx)
		checks = append(checks, checkAgentEgress(sum, probeErr))
	}

	checks = append(checks, checkTeam(ctx, me))
	checks = append(checks, checkPolicyCache())
	checks = append(checks, checkPulledSecrets())
	checks = append(checks, checkLearnProfile(kubeCtx))
	checks = append(checks, checkGitHub(file))

	rep := Report{Checks: checks, Checked: time.Now().UTC()}
	rep.OK = true
	for _, c := range checks {
		if c.Required && c.Status == Fail {
			rep.OK = false
			break
		}
	}
	return rep, nil
}

func checkConfig(file config.File) Check {
	path, err := config.DefaultPath()
	if err != nil {
		return Check{
			ID: "config", Name: "Config", Status: Fail, Required: true,
			Detail: err.Error(), Hint: "Ensure home directory is writable",
		}
	}
	prov := strings.TrimSpace(file.Provider)
	if prov == "" {
		prov = "(unconfigured)"
	}
	return Check{
		ID: "config", Name: "Config", Status: Pass, Required: true,
		Detail: fmt.Sprintf("%s · provider %s", path, prov),
	}
}

func checkLLM(file config.File) Check {
	c := Check{ID: "llm", Name: "LLM provider", Required: true}
	if strings.TrimSpace(file.Provider) == "" {
		c.Status = Fail
		c.Detail = "no provider configured"
		c.Hint = "kprompt init --ollama  ($0)  or  kprompt init --provider openai"
		return c
	}
	r := config.Merge(file, "", "", "", "", false, "")
	preset, ok := llm.LookupPreset(r.Provider)
	if !ok {
		c.Status = Fail
		c.Detail = fmt.Sprintf("unknown provider %q", r.Provider)
		c.Hint = "kprompt init --ollama  or  kprompt config set provider <name>"
		return c
	}
	// Presets with no built-in endpoint (azure, openai-compatible) are unusable
	// without base_url — catch it here instead of at the first request.
	if preset.Kind == "openai" && preset.BaseURL == "" && strings.TrimSpace(r.BaseURL) == "" {
		c.Status = Fail
		c.Detail = fmt.Sprintf("%s · model %s · base_url unset", r.Provider, r.Model)
		c.Hint = fmt.Sprintf("kprompt config set base_url https://…  or: export %s=…", config.EnvOpenAIBaseURL)
		return c
	}
	key := config.APIKeyFor(r.Provider)
	if preset.AllowEmptyKey {
		c.Status = Pass
		c.Detail = fmt.Sprintf("%s · model %s · key optional (local)", r.Provider, r.Model)
		return c
	}
	if key == "" {
		c.Status = Fail
		c.Detail = fmt.Sprintf("%s · model %s · API key unset", r.Provider, r.Model)
		hints := strings.Join(preset.EnvKeys, " or ")
		c.Hint = fmt.Sprintf("export %s=…  or: kprompt init --ollama", hints)
		return c
	}
	c.Status = Pass
	c.Detail = fmt.Sprintf("%s · model %s · API key set", r.Provider, r.Model)
	return c
}

func checkKubernetes(reg *tools.Registry) Check {
	r, ok := reg.Get(tools.IDKubernetes)
	if !ok {
		return Check{
			ID: "kubernetes", Name: "Kubernetes", Status: Fail, Required: true,
			Detail: "no detect result", Hint: tools.MissingHint(tools.IDKubernetes),
		}
	}
	c := Check{ID: "kubernetes", Name: "Kubernetes", Required: true, Detail: r.Detail, Hint: r.Hint}
	if r.Available() {
		c.Status = Pass
		c.Hint = ""
		return c
	}
	c.Status = Fail
	if c.Hint == "" {
		c.Hint = tools.MissingHint(tools.IDKubernetes)
	}
	return c
}

func checkToolsSummary(reg *tools.Registry) []Check {
	// Helm is the most common optional PATH tool; others are informational.
	out := make([]Check, 0, 2)
	if r, ok := reg.Get(tools.IDHelm); ok {
		c := Check{ID: "helm", Name: "Helm", Required: false, Detail: r.Detail, Hint: r.Hint}
		switch {
		case r.Available():
			c.Status = Pass
			c.Hint = ""
		case r.Status == tools.StatusDisabled:
			c.Status = Skip
		default:
			c.Status = Warn
			if c.Hint == "" {
				c.Hint = "Optional for chart installs. Plan installation with: kprompt setup --profile minimal"
			}
		}
		out = append(out, c)
	}
	var avail, missing []string
	for _, r := range reg.All() {
		if r.ID == tools.IDKubernetes || r.ID == tools.IDHelm {
			continue
		}
		if r.Available() {
			avail = append(avail, string(r.ID))
		} else if r.Status != tools.StatusDisabled {
			missing = append(missing, string(r.ID))
		}
	}
	detail := fmt.Sprintf("available: %s", orDash(avail))
	if len(missing) > 0 {
		detail += fmt.Sprintf(" · not detected: %s", strings.Join(missing, ", "))
	}
	out = append(out, Check{
		ID: "integrations", Name: "Integrations", Status: Pass, Required: false,
		Detail: detail,
		Hint:   "See: kprompt tools",
	})
	return out
}

func checkTeam(ctx context.Context, me func(context.Context, string, string) (team.MeResponse, error)) Check {
	c := Check{ID: "team", Name: "Team enrollment", Required: false}
	creds, ok, err := team.LoadCredentials()
	if err != nil {
		c.Status = Warn
		c.Detail = err.Error()
		c.Hint = "Fix ~/.kprompt/credentials.yaml or run: kprompt logout"
		return c
	}
	token := team.ResolveToken(creds)
	if !ok || token == "" {
		c.Status = Skip
		c.Detail = "not enrolled (optional)"
		c.Hint = "Optional, self-hosted only: kprompt login --api-url <your kprompt-api URL>"
		return c
	}
	apiURL := team.ResolveAPIURL(creds)
	res, err := me(ctx, apiURL, token)
	if err != nil {
		c.Detail = err.Error()
		if errors.Is(err, team.ErrNoAPIURL) {
			// Token present but no self-hosted Team API configured (ADR-0027):
			// local prompts still work, so warn instead of failing doctor.
			c.Status = Warn
			c.Hint = "Set KPROMPT_API_URL to your self-hosted kprompt-api, or run: kprompt logout"
			return c
		}
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			// Team API unreachable (DNS, TLS, reset, timeout): the CLI still
			// works locally, so this must not fail the whole doctor run.
			c.Status = Warn
			c.Hint = "Team API unreachable — local prompts still work; retry later or run: kprompt logout"
			return c
		}
		c.Status = Fail
		c.Required = true // API answered but rejected the token → required fail
		c.Hint = "kprompt logout && kprompt login"
		return c
	}
	c.Status = Pass
	c.Detail = fmt.Sprintf("%s · %s (%s)", res.Org.Name, res.Member.Email, res.Member.Role)
	return c
}

func checkPolicyCache() Check {
	c := Check{ID: "policy", Name: "Org policy cache", Required: false}
	pol, ok, err := team.LoadPolicy()
	if err != nil {
		c.Status = Warn
		c.Detail = err.Error()
		return c
	}
	if !ok {
		c.Status = Skip
		c.Detail = "no cached policy"
		c.Hint = "After login: kprompt policy pull"
		return c
	}
	c.Status = Pass
	c.Detail = fmt.Sprintf("org %s · version %d · max_risk %s", pol.OrgID, pol.Version, pol.MaxRisk)
	return c
}

func checkPulledSecrets() Check {
	c := Check{ID: "secrets", Name: "Pulled provider keys", Required: false}
	path, err := config.ProviderSecretsPath()
	if err != nil {
		c.Status = Skip
		c.Detail = "n/a"
		return c
	}
	n, err := readPulledProviderCount(path)
	if err != nil {
		c.Status = Skip
		c.Detail = "no pulled secrets file"
		c.Hint = "Optional: kprompt secrets pull"
		return c
	}
	if n == 0 {
		c.Status = Skip
		c.Detail = "empty secrets cache"
		c.Hint = "Optional: save keys in your self-hosted Team app, then kprompt secrets pull"
		return c
	}
	c.Status = Pass
	c.Detail = fmt.Sprintf("%d provider key(s) cached (values not shown)", n)
	return c
}

func checkLearnProfile(kubeCtx string) Check {
	c := Check{ID: "learn", Name: "Cluster tool profile", Required: false}
	p, ok := learn.LoadBestEffort(kubeCtx)
	if !ok {
		c.Status = Skip
		c.Detail = "no learned profile"
		c.Hint = "kprompt learn — detect Helm/Linkerd/Prom/Gateway API/cert-manager/GitOps and save ~/.kprompt/profiles"
		return c
	}
	c.Status = Pass
	c.Detail = p.Summary()
	c.Hint = "Refresh: kprompt learn"
	return c
}

// checkGitHub reports GitHub Integration MVP readiness (T-072 / AG-056).
// Optional unless gitops.mode=pr or gitops.repo is configured.
func checkGitHub(file config.File) Check {
	c := Check{ID: "github", Name: "GitHub Integration", Required: false}
	mode := strings.ToLower(strings.TrimSpace(file.GitOps.Mode))
	repo := strings.TrimSpace(file.GitOps.Repo)
	if env := strings.TrimSpace(os.Getenv("KPROMPT_GITOPS_REPO")); env != "" {
		repo = env
	}
	wantPR := mode == "pr" || repo != ""

	_, ghErr := exec.LookPath("gh")
	token := strings.TrimSpace(first(os.Getenv("GH_TOKEN"), os.Getenv("GITHUB_TOKEN")))
	hasAuth := ghErr == nil || token != ""

	switch {
	case !wantPR && !hasAuth:
		c.Status = Skip
		c.Detail = "not configured (optional CLI --gitops)"
		c.Hint = "docs/gitops-pr.md — set gitops.repo + gh auth login, or GH_TOKEN"
		return c
	case !wantPR && hasAuth:
		c.Status = Pass
		detail := "gh available"
		if ghErr != nil {
			detail = "token env set"
		}
		c.Detail = detail + " · repo unset (PR mode off)"
		c.Hint = "Enable: kprompt config set gitops.repo owner/name && kprompt config set gitops.mode pr"
		return c
	case wantPR && !hasAuth:
		c.Status = Warn
		c.Detail = fmt.Sprintf("gitops.repo=%s but gh/token missing", repo)
		c.Hint = "Install GitHub CLI (gh auth login) or set GH_TOKEN — see docs/gitops-pr.md"
		return c
	default:
		c.Status = Pass
		parts := []string{}
		if ghErr == nil {
			parts = append(parts, "gh on PATH")
		}
		if token != "" {
			parts = append(parts, "token env")
		}
		if repo != "" {
			parts = append(parts, "repo="+repo)
		}
		if mode != "" {
			parts = append(parts, "mode="+mode)
		}
		c.Detail = strings.Join(parts, " · ")
		c.Hint = "PR instead of apply: kprompt \"deploy redis\" --gitops --approve"
		return c
	}
}

func defaultMe(ctx context.Context, apiURL, token string) (team.MeResponse, error) {
	client := team.NewClient(apiURL, token)
	return client.Me(ctx)
}

// FormatText writes a human table to w.
func FormatText(w io.Writer, rep Report) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CHECK\tSTATUS\tDETAIL")
	for _, c := range rep.Checks {
		detail := sanitize(c.Detail)
		fmt.Fprintf(tw, "%s\t%s\t%s\n", c.Name, strings.ToUpper(string(c.Status)), detail)
		if c.Hint != "" && (c.Status == Fail || c.Status == Warn || c.Status == Skip) {
			fmt.Fprintf(tw, "\t\t→ %s\n", sanitize(c.Hint))
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(w)
	if rep.OK {
		fmt.Fprintln(w, "Overall: OK — ready for prompts (optional checks may still be skipped).")
	} else {
		fmt.Fprintln(w, "Overall: FAIL — fix required checks above, then re-run: kprompt doctor")
	}
	return nil
}

// FormatJSON writes the report as JSON.
func FormatJSON(w io.Writer, rep Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

func first(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func orDash(ss []string) string {
	if len(ss) == 0 {
		return "—"
	}
	return strings.Join(ss, ", ")
}

func sanitize(s string) string {
	return strings.ReplaceAll(s, "\t", " ")
}
