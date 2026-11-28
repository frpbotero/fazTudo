package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"llm-orchestrator/internal/provider"
	"llm-orchestrator/internal/quality"
	"llm-orchestrator/internal/workspace"
)

// reviewedStages implement, verify by command and then review by model.
var reviewedStages = []Stage{
	{ID: "a", Title: "A", Role: "ra", Implementer: true},
	{ID: "checks", Title: "Checks", Role: "gate", Verifier: true},
	{ID: "review", Title: "Review", Role: "rev", Gate: true, ReadOnly: true},
}

const reviewComplains = `{"status": "changes_requested", "issues": [{"agent": "a", "severity": "alta", "description": "nome confuso", "location": "um.txt:1"}]}`

// newReviewedTest is a git repository whose commands pass (unless pass says
// otherwise) and whose reviewer never accepts US-1.
func newReviewedTest(t *testing.T, pass func() bool) (*Orchestrator, string, *fakeExecutor) {
	t.Helper()
	exec := &fakeExecutor{}
	o, repo := newParallelStoryTest(t, exec)
	o.baseStages = reviewedStages
	o.stages = o.baseStages
	policy := o.ws.Policy()
	policy.PromoteUnverified = false
	policy.Sequential = true
	policy.Checks = []quality.Command{{Name: "unit", Run: "npm test"}}
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	exec.onCall = func(req provider.Request) {
		if m := storyMarker(req.Prompt); m != "" && req.Role == "ra" {
			writeFile(t, req.WorkDir, m+".txt", m+"\n")
		}
	}
	exec.answer = func(req provider.Request) string {
		switch {
		case req.Role == AnalysisStage.Role:
			return independentPair
		case req.Role == "rev" && storyMarker(req.Prompt) == "um":
			return fence(reviewComplains)
		}
		return ""
	}
	o.runCheck = func(_ context.Context, _ string, c quality.Command, _ time.Duration) quality.Result {
		if pass() {
			return quality.Result{Name: c.Name, Command: c.Run, Passed: true}
		}
		return quality.Result{Name: c.Name, Command: c.Run, ExitCode: 1, Output: "FAIL um.test: expected 1, got 2"}
	}
	return o, repo, exec
}

func setReservations(t *testing.T, o *Orchestrator, mode string) {
	t.Helper()
	policy := o.ws.Policy()
	policy.Reservations = mode
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
}

// Commands green and only a review left open: by default the story is
// rejected and kept out, as before.
func TestReviewLeftOpenRejectsByDefault(t *testing.T) {
	o, repo, _ := newReviewedTest(t, func() bool { return true })
	base := initRepo(t, repo)
	_ = o.Start(StartOptions{Stories: threeStories[:1], Source: "Markdown"})
	run := waitDone(t, o)
	st := run.Stories[0]
	if st.Validation != ValidationFailed || st.Integration != IntegrationBlocked || run.Stack != nil || baseHas(t, repo, base, "um.txt") {
		t.Fatalf("validation %s, integration %s, stack %+v", st.Validation, st.Integration, run.Stack)
	}
	if rev := step(st.Steps, "review"); !rev.Soft || rev.Executable {
		t.Errorf("the review's outcome is soft, not executable: %+v", rev)
	}
	if checks := step(st.Steps, "checks"); !checks.Executable || checks.Soft || checks.Validation != ValidationPassed {
		t.Errorf("checks = %+v", checks)
	}
}

// With the stack policy, the same story is approved with reservations and
// goes to a review stack; the story after it is built on the stack and lands
// there too. The base receives nothing, and the repository ends on it.
func TestReservedStoryOpensAStackTheNextStoriesBuildOn(t *testing.T) {
	o, repo, _ := newReviewedTest(t, func() bool { return true })
	setReservations(t, o, workspace.ReservationsStack)
	base := initRepo(t, repo)
	_ = o.Start(StartOptions{Stories: threeStories[:2], Source: "Markdown"})
	run := waitDone(t, o)

	one, two := run.Stories[0], run.Stories[1]
	if one.Validation != ValidationReserved || one.Integration != IntegrationStacked || one.Status != StepWarning {
		t.Fatalf("US-1 = %s %s %s (%s)", one.Status, one.Validation, one.Integration, one.IntegrationNote)
	}
	if two.Validation != ValidationPassed || two.Integration != IntegrationStacked {
		t.Fatalf("US-2 = %s %s (%s)", two.Validation, two.Integration, two.IntegrationNote)
	}
	if run.Stack == nil || !strings.HasPrefix(run.Stack.Branch, "faztudo/pilha-") || strings.Join(run.Stack.Stories, ",") != "US-1,US-2" || run.Stack.Bases["."] != base {
		t.Fatalf("stack = %+v", run.Stack)
	}
	stack := run.Stack.Branch
	if baseHas(t, repo, base, "um.txt") || baseHas(t, repo, base, "dois.txt") {
		t.Error("the base must receive nothing once the stack opens")
	}
	if !baseHas(t, repo, stack, "um.txt") || !baseHas(t, repo, stack, "dois.txt") {
		t.Error("the stack must hold both stories")
	}
	if got := gitOut(t, repo, "branch", "--show-current"); got != base {
		t.Errorf("the run must end on the base, not on %s", got)
	}
	if run.Validation != ValidationReserved || !hasLog(run, "aguardam sua revisão") || !hasLog(run, "git merge "+stack) {
		t.Errorf("run validation %s, logs %+v", run.Validation, run.Logs[len(run.Logs)-3:])
	}
	if p := renderPendencies(run); !strings.Contains(p, "aprovada com ressalvas") || !strings.Contains(p, stack) {
		t.Errorf("pending file:\n%s", p)
	}
}

// A command that fails is never a reservation: the story is rejected and no
// stack opens, whatever the policy.
func TestFailedCommandIsNeverAReservation(t *testing.T) {
	o, repo, _ := newReviewedTest(t, func() bool { return false })
	setReservations(t, o, workspace.ReservationsStack)
	initRepo(t, repo)
	_ = o.Start(StartOptions{Stories: threeStories[:1], Source: "Markdown"})
	run := waitDone(t, o)
	if st := run.Stories[0]; st.Validation != ValidationFailed || st.Integration != IntegrationBlocked || run.Stack != nil {
		t.Fatalf("validation %s, integration %s, stack %+v", st.Validation, st.Integration, run.Stack)
	}
}

func TestReservedOnlyNeedsAnExecutedGateAndOnlySoftFailures(t *testing.T) {
	passed := Step{ID: "checks", Validation: ValidationPassed, Executable: true}
	soft := Step{ID: "review", Validation: ValidationFailed, Soft: true}
	for name, tc := range map[string]struct {
		steps []Step
		want  bool
	}{
		"commands green, review open":      {[]Step{passed, soft}, true},
		"QA without evidence":              {[]Step{passed, {ID: "acceptance", Validation: ValidationInconclusive, Soft: true}}, true},
		"a command failed":                 {[]Step{{ID: "checks", Validation: ValidationFailed, Executable: true}, soft}, false},
		"a hard failure beside a soft":     {[]Step{passed, soft, {ID: "migrations", Validation: ValidationInconclusive, Executable: true}}, false},
		"nothing executed":                 {[]Step{soft}, false},
		"all passed: no reservation":       {[]Step{passed}, false},
		"only a model's approval and soft": {[]Step{{ID: "security", Validation: ValidationPassed}, soft}, false},
	} {
		if got := reservedOnly(tc.steps); got != tc.want {
			t.Errorf("%s: reservedOnly = %v, want %v", name, got, tc.want)
		}
	}
}

// A story rejected because the environment made its commands fail is
// revalidated once the environment is fixed: the implementer is not called
// again, the commands run on the code its branch already has, and it enters
// the base.
func TestRevalidateJudgesTheCodeAlreadyBuilt(t *testing.T) {
	ok := false
	o, repo, exec := newReviewedTest(t, func() bool { return ok })
	exec.answer = nil // the reviewer approves
	base := initRepo(t, repo)
	if err := o.Revalidate(0); !errors.Is(err, ErrNotRevalidable) {
		t.Fatalf("nothing ran yet: %v", err)
	}
	_ = o.Start(StartOptions{Stories: threeStories[:1], Source: "Markdown"})
	run := waitDone(t, o)
	st := run.Stories[0]
	if st.Validation != ValidationFailed || st.Integration != IntegrationBlocked || baseHas(t, repo, base, "um.txt") {
		t.Fatalf("first attempt: %s %s", st.Validation, st.Integration)
	}
	branch, built := st.Branch, exec.count("ra")
	if got := gitOut(t, repo, "branch", "--show-current"); got != base {
		t.Fatalf("a rejected story leaves the repository on the base, not %s", got)
	}

	ok = true
	if err := o.Revalidate(0); err != nil {
		t.Fatal(err)
	}
	run = waitDone(t, o)
	st = run.Stories[0]
	if st.Validation != ValidationPassed || st.Integration != IntegrationIntegrated || st.Branch != branch {
		t.Fatalf("revalidated: %s %s on %s (%s); logs %+v", st.Validation, st.Integration, st.Branch, st.IntegrationNote, run.Logs)
	}
	if exec.count("ra") != built {
		t.Errorf("the implementer ran again: %d call(s), was %d", exec.count("ra"), built)
	}
	if !baseHas(t, repo, base, "um.txt") {
		t.Error("the revalidated story must be in the base")
	}
	if !hasLog(run, "Revalidando") || !hasLog(run, "Pipeline concluído após revalidar a US sobre o código já feito") {
		t.Errorf("logs = %+v", run.Logs)
	}
	if prompt := lastPromptOf(exec, "rev"); !strings.Contains(prompt, "`um.txt`") {
		t.Errorf("the reviewer must see the story's files as its changes:\n%s", prompt)
	}
	if err := o.Revalidate(0); !errors.Is(err, ErrNotRevalidable) {
		t.Errorf("a story in the base has nothing to revalidate: %v", err)
	}
}

const reviewNeedsAPerson = `{"status": "changes_requested", "issues": [{"agent": "a", "severity": "alta", "human": true, ` +
	`"description": "confirmar com o cliente se o catálogo pode listar itens sem preço", "location": "um.txt:1"}]}`

// An issue the gate says no agent can settle goes to a person: no fixer is
// called for it, the cause says so, and with the commands green the story is
// approved with reservations instead of burning fix rounds.
func TestIssueOnlyAPersonCanSettleCallsNoFixer(t *testing.T) {
	o, repo, exec := newReviewedTest(t, func() bool { return true })
	setReservations(t, o, workspace.ReservationsStack)
	exec.answer = func(req provider.Request) string {
		if req.Role == "rev" {
			return fence(reviewNeedsAPerson)
		}
		return ""
	}
	initRepo(t, repo)
	_ = o.Start(StartOptions{Stories: threeStories[:1], Source: "Markdown"})
	run := waitDone(t, o)
	st := run.Stories[0]
	if n := exec.count("ra"); n != 1 {
		t.Errorf("the implementer was called %d time(s); nothing here is an agent's to fix", n)
	}
	if n := exec.count("rev"); n != 1 {
		t.Errorf("the reviewer was asked %d time(s)", n)
	}
	if len(st.Causes) != 1 || st.Causes[0].Status != causeHuman || st.Causes[0].Reason != humanReason {
		t.Fatalf("causes = %+v", st.Causes)
	}
	if st.Validation != ValidationReserved || st.Integration != IntegrationStacked {
		t.Errorf("validation %s, integration %s", st.Validation, st.Integration)
	}
	if !hasLog(run, "1 causa(s) para revisão humana") {
		t.Errorf("logs = %+v", run.Logs)
	}
	if p := renderPendencies(run); !strings.Contains(p, "(para revisão humana") || !strings.Contains(p, "confirmar com o cliente") {
		t.Errorf("pending file:\n%s", p)
	}
}
