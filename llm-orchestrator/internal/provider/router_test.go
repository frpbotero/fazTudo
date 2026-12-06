package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRunner returns scripted results per binary and records calls.
type fakeRunner struct {
	mu      sync.Mutex
	results map[string][]result
	calls   []Invocation
}

type result struct {
	out string
	err error
}

func (f *fakeRunner) Run(_ context.Context, inv Invocation) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, inv)
	queue := f.results[inv.CLI.Binary]
	if len(queue) == 0 {
		return "ok from " + inv.CLI.Binary, nil
	}
	f.results[inv.CLI.Binary] = queue[1:]
	return queue[0].out, queue[0].err
}

func allInstalled(string) (string, error)  { return "/usr/bin/x", nil }
func noneInstalled(string) (string, error) { return "", errors.New("not found") }
func discard(slog.Level, string, ...any)   {}

func newTestRouter(dry bool, real *fakeRunner, look func(string) (string, error)) *Router {
	return NewRouter(dry, []CLI{ClaudeCLI, CodexCLI},
		WithRunners(real, &fakeRunner{}),
		WithLookPath(look),
		WithPollInterval(10*time.Millisecond),
	)
}

func TestExecuteUsesTierModel(t *testing.T) {
	real := &fakeRunner{}
	r := newTestRouter(false, real, allInstalled)

	resp, err := r.Execute(context.Background(), Request{Role: "arch", Tier: TierHeavy}, discard)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Provider != Claude || resp.Model != ClaudeCLI.Defaults.HeavyModel {
		t.Errorf("got %s/%s, want claude heavy model", resp.Provider, resp.Model)
	}
}

func TestExecuteLightTierUsesLightModel(t *testing.T) {
	real := &fakeRunner{}
	r := newTestRouter(false, real, allInstalled)

	resp, err := r.Execute(context.Background(), Request{Role: "detect", Tier: TierLight}, discard)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Model != "claude-haiku-5-5" || resp.Effort != "low" {
		t.Errorf("got %s/%s, want haiku with low effort", resp.Model, resp.Effort)
	}
}

func TestExecuteFailsOverOnQuota(t *testing.T) {
	real := &fakeRunner{results: map[string][]result{
		"claude": {{out: "Error: rate limit exceeded, try again in 10m", err: errors.New("exit status 1")}},
	}}
	r := newTestRouter(false, real, allInstalled)

	resp, err := r.Execute(context.Background(), Request{Role: "spec", Prompt: "do it"}, discard)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Provider != Codex {
		t.Fatalf("expected failover to codex, got %s", resp.Provider)
	}
	if !strings.Contains(real.calls[1].Prompt, "[HAND-OFF]") {
		t.Error("second call should carry hand-off instructions")
	}

	states := r.States()
	if states[0].Status != StatusCooldown || states[0].ResetAt == nil {
		t.Errorf("claude should be in cooldown, got %+v", states[0])
	}
}

func TestExecuteReturnsNonQuotaErrors(t *testing.T) {
	boom := errors.New("syntax error")
	real := &fakeRunner{results: map[string][]result{"claude": {{out: "bad flag", err: boom}}}}
	r := newTestRouter(false, real, allInstalled)

	if _, err := r.Execute(context.Background(), Request{}, discard); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	if len(real.calls) != 1 {
		t.Errorf("non-quota errors must not fail over, got %d calls", len(real.calls))
	}
}

func TestExecuteRealModeWithoutBinaries(t *testing.T) {
	r := newTestRouter(false, &fakeRunner{}, noneInstalled)
	if _, err := r.Execute(context.Background(), Request{}, discard); !errors.Is(err, ErrNoProvider) {
		t.Fatalf("err = %v, want ErrNoProvider", err)
	}
}

func TestExecuteDryRunIgnoresMissingBinaries(t *testing.T) {
	real := &fakeRunner{}
	r := newTestRouter(true, real, noneInstalled)
	resp, err := r.Execute(context.Background(), Request{}, discard)
	if err != nil {
		t.Fatal(err)
	}
	if !resp.Simulated || len(real.calls) != 0 {
		t.Error("dry run must use the simulated runner")
	}
}

func TestExecuteWaitsForCooldown(t *testing.T) {
	r := newTestRouter(false, &fakeRunner{}, allInstalled)
	_ = r.MarkExhausted(Claude, 50*time.Millisecond)
	_ = r.MarkExhausted(Codex, time.Hour)

	start := time.Now()
	resp, err := r.Execute(context.Background(), Request{}, discard)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Provider != Claude {
		t.Errorf("expected claude after its cooldown, got %s", resp.Provider)
	}
	if time.Since(start) < 40*time.Millisecond {
		t.Error("expected to wait for the cooldown")
	}
}

func TestExecuteHonoursCancellation(t *testing.T) {
	r := newTestRouter(false, &fakeRunner{}, allInstalled)
	_ = r.MarkExhausted(Claude, time.Hour)
	_ = r.MarkExhausted(Codex, time.Hour)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := r.Execute(ctx, Request{}, discard); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
}

func TestUpdateConfigValidates(t *testing.T) {
	r := newTestRouter(true, &fakeRunner{}, allInstalled)

	err := r.UpdateConfig(ConfigUpdate{
		DefaultProvider: Codex,
		Providers: map[ID]Settings{
			Claude: {HeavyModel: "opus", StdModel: "sonnet", Effort: "max"},
			Codex:  {HeavyModel: "gpt-6-astra", StdModel: "gpt-5.6-terra", Effort: "ultra"}, // not in fallback efforts
		},
	})
	if err == nil {
		t.Fatal("expected validation error")
	}
	cfg := r.Config()
	if cfg.Providers[Claude] != ClaudeCLI.Defaults || cfg.DefaultProvider != Claude {
		t.Errorf("update must be atomic, got %+v", cfg)
	}

	if err := r.UpdateConfig(ConfigUpdate{Providers: map[ID]Settings{"gemini": {}}}); !errors.Is(err, ErrUnknownProvider) {
		t.Errorf("err = %v, want ErrUnknownProvider", err)
	}
	if err := r.UpdateConfig(ConfigUpdate{DefaultProvider: "gemini"}); !errors.Is(err, ErrUnknownProvider) {
		t.Errorf("err = %v, want ErrUnknownProvider", err)
	}
}

func TestCLIArgs(t *testing.T) {
	inv := Invocation{Model: "opus", Effort: "high", System: "sys", Prompt: "task"}
	claude := ClaudeCLI.Args(inv)
	if !containsSeq(claude, "--model", "opus") || !containsSeq(claude, "--effort", "high") ||
		!containsSeq(claude, "--append-system-prompt", agentSystem) || !containsSeq(claude, "--output-format", "stream-json") || !slices.Contains(claude, "--verbose") ||
		!slices.Contains(claude, "--safe-mode") || !containsSeq(claude, "--permission-mode", "dontAsk") {
		t.Errorf("unexpected claude args: %v", claude)
	}
	if slices.Contains(claude, "--dangerously-skip-permissions") || slices.Contains(claude, "--max-turns") {
		t.Errorf("no permission bypass, no turn limit unless asked: %v", claude)
	}

	inv.Model = "gpt-6-astra"
	codex := CodexCLI.Args(inv)
	if codex[0] != "exec" || !containsSeq(codex, "--sandbox", "workspace-write") || !containsSeq(codex, "-c", `model_reasoning_effort="high"`) {
		t.Errorf("unexpected codex args: %v", codex)
	}
	if slices.Contains(codex, "--full-auto") {
		t.Error("--full-auto was removed from codex exec")
	}
	if last := codex[len(codex)-1]; last != "-" {
		t.Errorf("codex should read the prompt from stdin, last arg %q", last)
	}
	if in := CodexCLI.Stdin(inv); !strings.HasPrefix(in, "<instructions>\n"+agentSystem) || !strings.HasSuffix(in, "task\n\n## Seu papel\n\nsys") {
		t.Errorf("codex stdin should start with the fixed instructions and end with the role, got %q", in)
	}
	if in := ClaudeCLI.Stdin(inv); in != "task\n\n## Seu papel\n\nsys" {
		t.Errorf("claude stdin = %q, want the prompt followed by the role", in)
	}
	for _, args := range [][]string{claude, codex} {
		if slices.Contains(args, "task") {
			t.Errorf("prompt must not be in argv (pkill -f matches it): %v", args)
		}
	}
}

func containsSeq(args []string, a, b string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == a && args[i+1] == b {
			return true
		}
	}
	return false
}

func TestDefaultProviderRunsFirst(t *testing.T) {
	real := &fakeRunner{}
	r := newTestRouter(false, real, allInstalled)
	if err := r.UpdateConfig(ConfigUpdate{DefaultProvider: Codex}); err != nil {
		t.Fatal(err)
	}

	resp, err := r.Execute(context.Background(), Request{}, discard)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Provider != Codex {
		t.Errorf("provider = %s, want codex", resp.Provider)
	}
	states := r.States()
	if states[0].ID != Codex || !states[0].Default || states[1].Default {
		t.Errorf("default provider must be listed first and flagged: %+v", states)
	}
}

func TestFailoverDisabledWaitsForDefault(t *testing.T) {
	real := &fakeRunner{results: map[string][]result{
		"claude": {{out: "rate limit, retry after 1 seconds", err: errors.New("exit 1")}},
	}}
	r := newTestRouter(false, real, allInstalled)
	off := false
	if err := r.UpdateConfig(ConfigUpdate{Failover: &off}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp, err := r.Execute(ctx, Request{}, discard)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Provider != Claude {
		t.Errorf("without failover the default provider must be retried, got %s", resp.Provider)
	}
	for _, c := range real.calls {
		if c.CLI.ID != Claude {
			t.Fatalf("codex must not be called when failover is off: %+v", real.calls)
		}
	}
}

func TestFailoverDisabledWithoutDefaultInstalled(t *testing.T) {
	r := newTestRouter(false, &fakeRunner{}, func(bin string) (string, error) {
		if bin == "codex" {
			return "/usr/bin/codex", nil
		}
		return "", errors.New("not found")
	})
	off := false
	_ = r.UpdateConfig(ConfigUpdate{Failover: &off})
	if _, err := r.Execute(context.Background(), Request{}, discard); !errors.Is(err, ErrNoProvider) {
		t.Fatalf("err = %v, want ErrNoProvider", err)
	}
}

func TestReadOnlyArgs(t *testing.T) {
	inv := Invocation{Model: "m", Prompt: "p", System: "s", ReadOnly: true}
	claude := ClaudeCLI.Args(inv)
	if !containsSeq(claude, "--permission-mode", "plan") || slices.Contains(claude, "--dangerously-skip-permissions") {
		t.Errorf("claude read-only args: %v", claude)
	}
	if codex := CodexCLI.Args(inv); !containsSeq(codex, "--sandbox", "read-only") {
		t.Errorf("codex read-only args: %v", codex)
	}
}

func TestReadOnlyIsForwarded(t *testing.T) {
	real := &fakeRunner{}
	r := newTestRouter(false, real, allInstalled)
	if _, err := r.Execute(context.Background(), Request{ReadOnly: true}, discard); err != nil {
		t.Fatal(err)
	}
	if !real.calls[0].ReadOnly {
		t.Error("ReadOnly must reach the invocation")
	}
}

func TestDiagnoseRunsCommandsButCannotEdit(t *testing.T) {
	args := ClaudeCLI.Args(Invocation{ReadOnly: true, Diagnose: true, Commands: []string{"npx jest"}})
	joined := strings.Join(args, " ")

	if !strings.Contains(joined, "--tools "+claudeDiagnoseTools) || !strings.Contains(joined, "Bash(npx jest)") {
		t.Fatalf("args = %v", args)
	}
	for _, tool := range []string{"Edit", "Write"} {
		if strings.Contains(joined, tool) {
			t.Fatalf("%s must not be available: %v", tool, args)
		}
	}
	if !strings.Contains(strings.Join(CodexCLI.Args(Invocation{ReadOnly: true, Diagnose: true}), " "), "read-only") {
		t.Fatal("a CLI that cannot express it stays read-only")
	}
}

func TestStatesNeverSendNullEfforts(t *testing.T) {
	r := NewRouter(true, []CLI{ClaudeCLI, GeminiCLI})
	for _, s := range r.States() {
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), `"efforts":null`) {
			t.Errorf("%s: efforts must be a list, even empty (the panel iterates it): %s", s.ID, data)
		}
	}
}

func TestPreferredProviderGoesFirstAndKeepsFailover(t *testing.T) {
	real := &fakeRunner{}
	r := newTestRouter(false, real, allInstalled)
	resp, err := r.Execute(context.Background(), Request{Role: "review", Tier: TierStandard, ReadOnly: true, Prefer: Codex}, discard)
	if err != nil || resp.Provider != Codex {
		t.Fatalf("preferred provider = %v, %v", resp, err)
	}
	quota := &fakeRunner{results: map[string][]result{
		"codex": {{out: "You've hit your usage limit. Try again in 2 hours.", err: errors.New("exit status 1")}},
	}}
	r = newTestRouter(false, quota, allInstalled)
	resp, err = r.Execute(context.Background(), Request{Role: "review", Tier: TierStandard, ReadOnly: true, Prefer: Codex}, discard)
	if err != nil || resp.Provider != Claude {
		t.Errorf("a preferred provider out of quota falls back: %v, %v", resp, err)
	}
}

// The reserve's weaker isolation, left out of the preflight, is said when it
// actually takes a writing task.
func TestReserveWithWeakerIsolationIsNamedWhenItTakesATask(t *testing.T) {
	real := &fakeRunner{results: map[string][]result{
		"claude": {{out: "rate limit, retry after 1 seconds", err: errors.New("exit 1")}},
	}}
	r := newTestRouter(false, real, allInstalled)
	var logs []string
	logf := func(_ slog.Level, format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	resp, err := r.Execute(context.Background(), Request{Role: "backend", Tier: TierStandard}, logf)
	if err != nil || resp.Provider != Codex {
		t.Fatalf("failover = %v, %v", resp, err)
	}
	if joined := strings.Join(logs, "\n"); !strings.Contains(joined, "Codex CLI assume a tarefa sem restringir os comandos") {
		t.Errorf("logs = %q", logs)
	}
}
