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

// Commands green and only a review left open: with the block policy the
// story is rejected and kept out.
func TestReviewLeftOpenRejectsWithBlock(t *testing.T) {
	o, repo, _ := newReviewedTest(t, func() bool { return true })
	setReservations(t, o, workspace.ReservationsBlock)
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

// With the stack policy (the default), the same story is approved with
// reservations and goes to a review stack; the story after it is built on
// the stack and lands there too. The base receives nothing, and the
// repository ends on it.
func TestReservedStoryOpensAStackTheNextStoriesBuildOn(t *testing.T) {
	o, repo, _ := newReviewedTest(t, func() bool { return true })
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
// stack opens, even with the default stack policy.
func TestFailedCommandIsNeverAReservation(t *testing.T) {
	o, repo, _ := newReviewedTest(t, func() bool { return false })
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

// qaWithoutEvidence approves US-1 without proving its scenario by any
// executed case: the validation is inconclusive, nothing failed.
const qaWithoutEvidence = `{"status":"approved","issues":[],"scenarios":[
	{"criterion":"lista o catálogo","method":"e2e","status":"aceito","evidence":"a implementação lista"}]}`

// dependentPair makes US-2 build on US-1.
var dependentPair = fence(`{"stories": [
	{"id": "US-1", "depends_on": []},
	{"id": "US-2", "depends_on": ["US-1"]}]}`)

// newInconclusiveTest is a git repository whose commands pass, whose QA
// approves US-1 without evidence and where US-2 depends on US-1.
func newInconclusiveTest(t *testing.T, sequential bool) (*Orchestrator, string) {
	t.Helper()
	o, repo, exec := newReviewedTest(t, func() bool { return true })
	o.baseStages = []Stage{
		{ID: "a", Title: "A", Role: "ra", Implementer: true},
		{ID: "checks", Title: "Checks", Role: "gate", Verifier: true},
		{ID: "acceptance", Title: "QA", Role: "qa", Gate: true, Acceptor: true, ReadOnly: true},
	}
	o.stages = o.baseStages
	policy := o.ws.Policy()
	policy.Sequential = sequential
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	exec.answer = func(req provider.Request) string {
		switch {
		case req.Role == AnalysisStage.Role:
			return dependentPair
		case req.Role == "qa" && storyMarker(req.Prompt) == "um":
			return fence(qaWithoutEvidence)
		}
		return ""
	}
	return o, repo
}

// Inconclusive is not a rejection: with the default policy the story goes to
// the review stack, says why, and the story depending on it is built on the
// stack instead of being skipped. The base receives nothing.
func TestInconclusiveStoryGoesToTheStackAndItsDependentBuildsOnIt(t *testing.T) {
	for _, sequential := range []bool{true, false} {
		t.Run(map[bool]string{true: "sequential", false: "parallel"}[sequential], func(t *testing.T) {
			o, repo := newInconclusiveTest(t, sequential)
			base := initRepo(t, repo)
			_ = o.Start(StartOptions{Stories: threeStories[:2], Source: "Markdown"})
			run := waitDone(t, o)

			one, two := run.Stories[0], run.Stories[1]
			if one.Validation != ValidationInconclusive || one.Integration != IntegrationStacked || one.Status != StepWarning {
				t.Fatalf("US-1 = %s %s %s (%s); logs %+v", one.Status, one.Validation, one.Integration, one.IntegrationNote, run.Logs)
			}
			if two.Status == StepSkipped || two.Integration != IntegrationStacked || two.Validation != ValidationPassed {
				t.Fatalf("US-2 must run on top of US-1: %s %s %s (%s)", two.Status, two.Validation, two.Integration, two.IntegrationNote)
			}
			if run.Stack == nil || strings.Join(run.Stack.Stories, ",") != "US-1,US-2" {
				t.Fatalf("stack = %+v", run.Stack)
			}
			stack := run.Stack.Branch
			// Only the parallel flow reads the dependencies; the sequential
			// one builds every story on the one before.
			if _, ok := two.BuiltOn["US-1"]; !ok && !sequential {
				t.Errorf("US-2 must record the stacked US-1 it was built on: %+v", two.BuiltOn)
			}
			if baseHas(t, repo, base, "um.txt") || baseHas(t, repo, base, "dois.txt") {
				t.Error("the base must receive nothing once the stack opens")
			}
			if !baseHas(t, repo, stack, "um.txt") || !baseHas(t, repo, stack, "dois.txt") {
				t.Error("the stack must hold both stories")
			}
			if !hasLog(run, "US-1 validação inconclusiva: vai para a pilha de revisão (branch "+stack+"); as dependentes seguem sobre ela.") {
				t.Errorf("the reason must be logged: %+v", run.Logs)
			}
			if !strings.Contains(one.IntegrationNote, stack) || !strings.Contains(one.IntegrationNote, "aguardando revisão humana") {
				t.Errorf("integration note = %q", one.IntegrationNote)
			}
			if d := renderStoryDelivery(run, one); !strings.Contains(d, "| Validação | inconclusiva |") || !strings.Contains(d, "aguardando revisão humana") {
				t.Errorf("delivery:\n%s", d)
			}
			if p := renderPendencies(run); !strings.Contains(p, "inconclusiva; revise antes de levar à base") {
				t.Errorf("pending file:\n%s", p)
			}
		})
	}
}

// With an explicit block, an inconclusive story stays out of the base as
// before, and the story depending on it does not run (the parallel flow is
// the one that reads dependencies).
func TestInconclusiveStoryStaysBlockedWithExplicitBlock(t *testing.T) {
	o, repo := newInconclusiveTest(t, false)
	setReservations(t, o, workspace.ReservationsBlock)
	base := initRepo(t, repo)
	_ = o.Start(StartOptions{Stories: threeStories[:2], Source: "Markdown"})
	run := waitDone(t, o)

	one, two := run.Stories[0], run.Stories[1]
	if one.Validation != ValidationInconclusive || one.Integration != IntegrationBlocked || one.IntegrationNote != "validação inconclusiva" || run.Stack != nil {
		t.Fatalf("US-1 = %s %s (%s), stack %+v", one.Validation, one.Integration, one.IntegrationNote, run.Stack)
	}
	if two.Status != StepSkipped || !strings.Contains(two.IntegrationNote, "depende de US-1, que não entrou na base") {
		t.Errorf("US-2 = %s %q", two.Status, two.IntegrationNote)
	}
	if baseHas(t, repo, base, "um.txt") || hasLog(run, "vai para a pilha de revisão") {
		t.Error("nothing may enter the base nor a stack")
	}
}

func TestStackableTakesReservedAndInconclusiveNeverFailed(t *testing.T) {
	passed := Step{ID: "checks", Validation: ValidationPassed, Executable: true}
	missing := Step{ID: "migrations", Validation: ValidationInconclusive}
	stack, block := workspace.DefaultPolicy(), workspace.DefaultPolicy()
	block.Reservations = workspace.ReservationsBlock
	pr := workspace.DefaultPolicy()
	pr.SCM.Mode = workspace.SCMPullRequest
	for name, tc := range map[string]struct {
		run    StoryRun
		policy workspace.Policy
		want   bool
	}{
		"reserved":                     {StoryRun{Status: StepWarning, Validation: ValidationReserved}, stack, true},
		"inconclusive, commands green": {StoryRun{Status: StepWarning, Validation: ValidationInconclusive, Steps: []Step{passed, missing}}, stack, true},
		"inconclusive, nothing ran":    {StoryRun{Status: StepWarning, Validation: ValidationInconclusive, Steps: []Step{missing}}, stack, false},
		"failed":                       {StoryRun{Status: StepWarning, Validation: ValidationFailed, Steps: []Step{passed}}, stack, false},
		"passed goes to the base":      {StoryRun{Status: StepDone, Validation: ValidationPassed, Steps: []Step{passed}}, stack, false},
		"explicit block":               {StoryRun{Status: StepWarning, Validation: ValidationInconclusive, Steps: []Step{passed, missing}}, block, false},
		"pull request mode":            {StoryRun{Status: StepWarning, Validation: ValidationInconclusive, Steps: []Step{passed, missing}}, pr, false},
		"not finished":                 {StoryRun{Status: StepFailed, Validation: ValidationInconclusive, Steps: []Step{passed, missing}}, stack, false},
	} {
		if got := stackable(tc.run, tc.policy); got != tc.want {
			t.Errorf("%s: stackable = %v, want %v", name, got, tc.want)
		}
	}
}
