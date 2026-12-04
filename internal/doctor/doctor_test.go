package doctor

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kprompt/kprompt/internal/config"
	"github.com/kprompt/kprompt/internal/team"
	"github.com/kprompt/kprompt/internal/tools"
)

func skipEgressProbe() ProbeAgentEgress {
	return func(context.Context, string) (AgentEgressSummary, error) {
		return AgentEgressSummary{}, nil
	}
}

func TestRunLLMKeyRequired(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("KPROMPT_HOME", filepath.Join(dir, ".kprompt"))
	t.Setenv("KPROMPT_OPENAI_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")

	rep, err := Run(context.Background(), Options{
		Detect: func(context.Context, tools.DetectOptions) (*tools.Registry, error) {
			return tools.NewRegistry([]tools.Result{
				{ID: tools.IDKubernetes, Name: "Kubernetes", Status: tools.StatusAvailable, Detail: "context: kind"},
				{ID: tools.IDHelm, Name: "Helm", Status: tools.StatusUnavailable, Detail: "not on PATH"},
			}), nil
		},
		ProbeAgentEgress: skipEgressProbe(),
		Me: func(context.Context, string, string) (team.MeResponse, error) {
			t.Fatal("me should not be called")
			return team.MeResponse{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK {
		t.Fatal("expected fail without provider")
	}
	llm := find(rep, "llm")
	if llm.Status != Fail || !strings.Contains(llm.Hint, "init --ollama") {
		t.Fatalf("llm=%+v", llm)
	}
	if !strings.Contains(llm.Detail, "no provider configured") {
		t.Fatalf("llm detail=%+v", llm)
	}
	kube := find(rep, "kubernetes")
	if kube.Status != Pass {
		t.Fatalf("kube=%+v", kube)
	}
	helm := find(rep, "helm")
	if helm.Status != Warn {
		t.Fatalf("helm=%+v", helm)
	}
	if helm.Hint != "Optional for chart installs. Plan installation with: kprompt setup --profile minimal" {
		t.Fatalf("helm hint=%q", helm.Hint)
	}
	teamChk := find(rep, "team")
	if teamChk.Status != Skip {
		t.Fatalf("team=%+v", teamChk)
	}
	gh := find(rep, "github")
	if gh.Status != Skip && gh.Status != Pass {
		t.Fatalf("github=%+v", gh)
	}

	var buf bytes.Buffer
	if err := FormatText(&buf, rep); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(strings.ToLower(out), "sk-") {
		t.Fatalf("secret leaked:\n%s", out)
	}
	if !strings.Contains(out, "Overall: FAIL") {
		t.Fatalf("out=%s", out)
	}
}

func TestRunLLMKeyRequiredWithOpenAI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("KPROMPT_HOME", filepath.Join(dir, ".kprompt"))
	t.Setenv("KPROMPT_OPENAI_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")

	if _, err := config.SetField("provider", "openai"); err != nil {
		t.Fatal(err)
	}

	rep, err := Run(context.Background(), Options{
		Detect: func(context.Context, tools.DetectOptions) (*tools.Registry, error) {
			return tools.NewRegistry([]tools.Result{
				{ID: tools.IDKubernetes, Name: "Kubernetes", Status: tools.StatusAvailable, Detail: "ok"},
			}), nil
		},
		ProbeAgentEgress: skipEgressProbe(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK {
		t.Fatal("expected fail without API key")
	}
	llm := find(rep, "llm")
	if llm.Status != Fail || !strings.Contains(llm.Hint, "KPROMPT_OPENAI_API_KEY") {
		t.Fatalf("llm=%+v", llm)
	}
	if !strings.Contains(llm.Hint, "init --ollama") {
		t.Fatalf("hint should mention ollama: %+v", llm)
	}
}

func TestRunOKWithOllama(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("KPROMPT_HOME", filepath.Join(dir, ".kprompt"))
	t.Setenv("KPROMPT_OPENAI_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")

	if _, err := config.SetField("provider", "ollama"); err != nil {
		t.Fatal(err)
	}

	rep, err := Run(context.Background(), Options{
		Detect: func(context.Context, tools.DetectOptions) (*tools.Registry, error) {
			return tools.NewRegistry([]tools.Result{
				{ID: tools.IDKubernetes, Name: "Kubernetes", Status: tools.StatusAvailable, Detail: "ok"},
				{ID: tools.IDHelm, Name: "Helm", Status: tools.StatusAvailable, Detail: "v3"},
			}), nil
		},
		ProbeAgentEgress: skipEgressProbe(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK {
		t.Fatalf("expected ok: %+v", rep.Checks)
	}
	if find(rep, "llm").Status != Pass {
		t.Fatalf("llm=%+v", find(rep, "llm"))
	}
}

func TestRunLLMBaseURLRequiredForAzure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("KPROMPT_HOME", filepath.Join(dir, ".kprompt"))
	t.Setenv("KPROMPT_OPENAI_BASE_URL", "")
	t.Setenv("KPROMPT_AZURE_API_KEY", "sk-azure")

	if _, err := config.SetField("provider", "azure"); err != nil {
		t.Fatal(err)
	}

	rep, err := Run(context.Background(), Options{
		Detect: func(context.Context, tools.DetectOptions) (*tools.Registry, error) {
			return tools.NewRegistry([]tools.Result{
				{ID: tools.IDKubernetes, Name: "Kubernetes", Status: tools.StatusAvailable, Detail: "ok"},
			}), nil
		},
		ProbeAgentEgress: skipEgressProbe(),
	})
	if err != nil {
		t.Fatal(err)
	}
	llm := find(rep, "llm")
	if llm.Status != Fail || !strings.Contains(llm.Detail, "base_url unset") {
		t.Fatalf("llm=%+v", llm)
	}
	if !strings.Contains(llm.Hint, "KPROMPT_OPENAI_BASE_URL") {
		t.Fatalf("hint should name the env var: %+v", llm)
	}
}

// Providers with no base_url concept must not trip the check above.
func TestRunLLMBaseURLNotRequiredForAnthropic(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("KPROMPT_HOME", filepath.Join(dir, ".kprompt"))
	t.Setenv("KPROMPT_OPENAI_BASE_URL", "")
	t.Setenv("KPROMPT_ANTHROPIC_API_KEY", "sk-ant")

	if _, err := config.SetField("provider", "anthropic"); err != nil {
		t.Fatal(err)
	}

	rep, err := Run(context.Background(), Options{
		Detect: func(context.Context, tools.DetectOptions) (*tools.Registry, error) {
			return tools.NewRegistry([]tools.Result{
				{ID: tools.IDKubernetes, Name: "Kubernetes", Status: tools.StatusAvailable, Detail: "ok"},
			}), nil
		},
		ProbeAgentEgress: skipEgressProbe(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if llm := find(rep, "llm"); llm.Status != Pass {
		t.Fatalf("llm=%+v", llm)
	}
}

func find(rep Report, id string) Check {
	for _, c := range rep.Checks {
		if c.ID == id {
			return c
		}
	}
	return Check{}
}

func writeTeamCreds(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("KPROMPT_HOME", dir)
	creds := "api_url: https://api.example.test\napi_token: kp_test_token\n"
	if err := os.WriteFile(filepath.Join(dir, "credentials.yaml"), []byte(creds), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckTeamUnreachableIsWarn(t *testing.T) {
	writeTeamCreds(t)
	me := func(context.Context, string, string) (team.MeResponse, error) {
		return team.MeResponse{}, &url.Error{Op: "Get", URL: "https://api.example.test/v1/me", Err: errors.New("connection reset by peer")}
	}
	c := checkTeam(context.Background(), me)
	if c.Status != Warn || c.Required {
		t.Fatalf("unreachable Team API: got status=%v required=%v, want Warn and not required", c.Status, c.Required)
	}
}

func TestCheckTeamRejectedTokenIsFail(t *testing.T) {
	writeTeamCreds(t)
	me := func(context.Context, string, string) (team.MeResponse, error) {
		return team.MeResponse{}, errors.New("api 401 Unauthorized: invalid token")
	}
	c := checkTeam(context.Background(), me)
	if c.Status != Fail || !c.Required {
		t.Fatalf("rejected token: got status=%v required=%v, want required Fail", c.Status, c.Required)
	}
}

func TestCheckTeamNoAPIURLIsWarn(t *testing.T) {
	writeTeamCreds(t)
	me := func(context.Context, string, string) (team.MeResponse, error) {
		return team.MeResponse{}, team.ErrNoAPIURL
	}
	c := checkTeam(context.Background(), me)
	if c.Status != Warn || c.Required {
		t.Fatalf("no Team API URL: got status=%v required=%v, want Warn and not required", c.Status, c.Required)
	}
}
