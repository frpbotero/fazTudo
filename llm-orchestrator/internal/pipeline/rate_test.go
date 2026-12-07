package pipeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"llm-orchestrator/internal/provider"
	"llm-orchestrator/internal/quality"
)

// Every story gets one outcome and, out of the base, one cause bucket,
// derived only from what the run recorded.
func TestStoryOutcomeClassifiesTheCause(t *testing.T) {
	warn := func(s Step) Step { s.Status = StepWarning; return s }
	cases := []struct {
		name          string
		st            StoryRun
		outcome, want string
	}{
		{"integrated", StoryRun{Status: StepDone, Validation: ValidationPassed, Integration: IntegrationIntegrated}, OutcomeIntegrated, ""},
		{"stacked with reservations", StoryRun{Status: StepWarning, Validation: ValidationReserved, Integration: IntegrationStacked}, OutcomeStacked, ""},
		{"awaiting a pull request review", StoryRun{Status: StepDone, Integration: IntegrationAwaitingReview}, OutcomeStacked, ""},
		{"skipped for a dependency", StoryRun{Status: StepSkipped, Integration: IntegrationBlocked, IntegrationNote: dependsPrefix + " US-1, que não entrou na base"}, OutcomeSkipped, BucketCascade},
		{"waiting for a product decision", StoryRun{Status: StepWaiting}, OutcomeWaiting, BucketDecision},
		{"running", StoryRun{Status: StepRunning}, OutcomeRunning, ""},
		{"never started", StoryRun{Status: StepPending}, OutcomeNotStarted, BucketOther},
		{"agent call failed on the machine", StoryRun{Status: StepFailed, Steps: []Step{{Status: StepFailed, FailureClass: FailureInfra}}}, OutcomeFailed, BucketEnvironment},
		{"no provider", StoryRun{Status: StepFailed, Steps: []Step{{Status: StepFailed, FailureClass: FailureProvider}}}, OutcomeFailed, BucketEnvironment},
		{"budget", StoryRun{Status: StepFailed, Steps: []Step{{Status: StepFailed, FailureClass: FailureBudget}}}, OutcomeFailed, BucketOther},
		{"canceled", StoryRun{Status: StepCanceled}, OutcomeCanceled, BucketOther},
		{"service down settles the gate", StoryRun{Status: StepWarning, Validation: ValidationFailed, Integration: IntegrationBlocked,
			Steps: []Step{warn(Step{FailureClass: FailureInfra, Issues: []Issue{{Infra: true, InfraReason: "postgres recusou a conexão"}}})}}, OutcomeBlocked, BucketEnvironment},
		{"infra cause", StoryRun{Status: StepWarning, Validation: ValidationFailed, Causes: []Cause{{Status: causeInfra}}}, OutcomeBlocked, BucketEnvironment},
		{"preexisting failure", StoryRun{Status: StepWarning, Validation: ValidationFailed,
			Steps: []Step{warn(Step{FailureClass: FailureBehavior, Issues: []Issue{{Class: classTest, Origin: "preexistente"}}})}}, OutcomeBlocked, BucketEnvironment},
		{"environment beats the code it hid", StoryRun{Status: StepWarning, Validation: ValidationFailed,
			Steps: []Step{warn(Step{Issues: []Issue{{Class: classTest}, {Infra: true, InfraReason: "redis"}}})}}, OutcomeBlocked, BucketEnvironment},
		{"failing test on the story's code", StoryRun{Status: StepWarning, Validation: ValidationFailed, Integration: IntegrationBlocked,
			Steps: []Step{{ID: "checks", Validation: ValidationFailed, Executable: true, Issues: []Issue{{Class: classTest}}}, warn(Step{ID: "checks-verify-2", FailureClass: FailureBehavior, Issues: []Issue{{Class: classTest}}})}}, OutcomeBlocked, BucketCode},
		{"failed command", StoryRun{Status: StepWarning, Validation: ValidationFailed,
			Steps: []Step{warn(Step{Checks: []quality.Result{{Name: "unit", ExitCode: 1}}})}}, OutcomeBlocked, BucketCode},
		{"command out of time", StoryRun{Status: StepWarning, Validation: ValidationFailed,
			Steps: []Step{warn(Step{Checks: []quality.Result{{Name: "e2e", TimedOut: true}}})}}, OutcomeBlocked, BucketEnvironment},
		{"rejected scenario", StoryRun{Status: StepWarning, Validation: ValidationFailed, Acceptance: []ScenarioResult{{Status: ScenarioRejected}, {Status: ScenarioNoEvidence}}}, OutcomeBlocked, BucketCode},
		{"code beats the review", StoryRun{Status: StepWarning, Validation: ValidationFailed,
			Steps: []Step{warn(Step{Issues: []Issue{{Class: classBuild}}}), warn(Step{Issues: []Issue{{Agent: "backend", Description: "nome ruim"}}})}}, OutcomeBlocked, BucketCode},
		{"review issues settled", StoryRun{Status: StepWarning, Validation: ValidationFailed, Integration: IntegrationBlocked,
			Steps: []Step{warn(Step{ID: "security", Validation: ValidationFailed, Soft: true, Issues: []Issue{{Agent: "backend", Description: "SQL injection"}}})}}, OutcomeBlocked, BucketReview},
		{"review beats missing evidence", StoryRun{Status: StepWarning, Validation: ValidationFailed,
			Trace: []quality.Trace{{Status: quality.TraceExitOnly}},
			Steps: []Step{{Validation: ValidationFailed, Soft: true}}}, OutcomeBlocked, BucketReview},
		{"inconclusive validation", StoryRun{Status: StepWarning, Validation: ValidationInconclusive, Integration: IntegrationBlocked}, OutcomeBlocked, BucketEvidence},
		{"no verdict could be read", StoryRun{Status: StepWarning, Steps: []Step{warn(Step{FailureClass: FailureFormat})}}, OutcomeBlocked, BucketEvidence},
		{"scenario with no evidence", StoryRun{Status: StepWarning, Validation: ValidationFailed, Acceptance: []ScenarioResult{{Status: ScenarioNoEvidence}}}, OutcomeBlocked, BucketEvidence},
		{"only exit codes", StoryRun{Status: StepWarning, Validation: ValidationFailed, Trace: []quality.Trace{{Status: quality.TraceExitOnly}}}, OutcomeBlocked, BucketEvidence},
		{"unverified cause", StoryRun{Status: StepWarning, Validation: ValidationFailed, Causes: []Cause{{Status: causeUnverified}}}, OutcomeBlocked, BucketEvidence},
		{"nothing evaluated", StoryRun{Status: StepDone, Integration: IntegrationBlocked, IntegrationNote: "sem validação executada"}, OutcomeBlocked, BucketEvidence},
		{"baseline environment unavailable", StoryRun{Status: StepDone, Validation: ValidationPassed, Integration: IntegrationBlocked,
			Baseline: &Baseline{Unavailable: map[string]string{"e2e": "serviço fora"}}}, OutcomeBlocked, BucketEnvironment},
		{"candidate failed at the base", StoryRun{Status: StepDone, Validation: ValidationPassed, Integration: IntegrationBlocked, IntegrationNote: "unit falhou no candidato"}, OutcomeBlocked, BucketCode},
		{"reservations without a stack", StoryRun{Status: StepWarning, Validation: ValidationPassed, Integration: IntegrationBlocked, IntegrationNote: "aprovada com ressalvas, sem pilha de revisão para recebê-la"}, OutcomeBlocked, BucketReview},
		{"partial integration", StoryRun{Status: StepDone, Validation: ValidationPassed, Integration: IntegrationPartial}, OutcomeBlocked, BucketOther},
		{"fixed issues on a done step do not count", StoryRun{Status: StepDone, Validation: ValidationPassed, Integration: IntegrationBlocked, IntegrationNote: "a base andou",
			Steps: []Step{{Status: StepDone, Issues: []Issue{{Class: classTest}}}}}, OutcomeBlocked, BucketOther},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			outcome, cause := storyOutcome(c.st)
			if outcome != c.outcome || cause != c.want {
				t.Errorf("got %s/%s, want %s/%s", outcome, cause, c.outcome, c.want)
			}
		})
	}
}

func TestDeliveryRateSummarizesByCause(t *testing.T) {
	stories := []StoryRun{
		{ID: "US-1", Integration: IntegrationIntegrated},
		{ID: "US-2", Integration: IntegrationStacked},
		{ID: "US-3", Status: StepSkipped},
		{ID: "US-4", Status: StepSkipped},
		{ID: "US-5", Status: StepWarning, Validation: ValidationInconclusive},
		{ID: "US-6", Status: StepFailed, Steps: []Step{{Status: StepFailed, FailureClass: FailureInfra}}},
	}
	r := deliveryRate(stories)
	if r.Total != 6 || r.Integrated != 1 || r.Stacked != 1 || r.Out != 4 || r.Percent != 16 {
		t.Fatalf("rate = %+v", r)
	}
	if want := "1 de 6 integrada(s) (16%) · 1 na pilha · 4 fora: 2 cascata, 1 evidência, 1 ambiente"; r.Summary != want {
		t.Errorf("summary = %q, want %q", r.Summary, want)
	}
	if r.Stories[4] != (StoryDelivery{Story: "US-5", Outcome: OutcomeBlocked, Cause: BucketEvidence}) {
		t.Errorf("story line = %+v", r.Stories[4])
	}
	if got := deliveryRate([]StoryRun{{ID: "US-1", Integration: IntegrationIntegrated}}); got.Summary != "1 de 1 integrada(s) (100%)" || got.Causes != nil {
		t.Errorf("all integrated: %+v", got)
	}
	if runRate(Run{DryRun: true, StartedAt: &time.Time{}, Stories: stories}) != nil || runRate(Run{Running: true, StartedAt: &time.Time{}, Stories: stories}) != nil {
		t.Error("a simulation or a run still going has no rate")
	}
}

// The package says how many stories reached the base and why the others
// did not, in the README and in metrics.json.
func TestDeliveryPackageReportsTheRate(t *testing.T) {
	o, repo, _ := newDeliveryTest(t)
	run := deliveryRun(repo, time.Now())
	run.Stories = append(run.Stories,
		StoryRun{ID: "US-2", Title: "US-2 Frete", Status: StepDone, Validation: ValidationPassed, Integration: IntegrationIntegrated},
		StoryRun{ID: "US-3", Title: "US-3 Cupom", Status: StepSkipped, Integration: IntegrationBlocked, IntegrationNote: dependsPrefix + " US-1"})
	o.writeDelivery(run)
	dir := o.Snapshot().Delivery.Dir
	index, _ := os.ReadFile(filepath.Join(dir, "README.md"))
	for _, want := range []string{
		"## Taxa de entrega\n\n1 de 3 integrada(s) (33%) · 2 fora: 1 cascata, 1 código\n",
		"- US-1: bloqueada por código\n",
		"- US-3: pulada por cascata\n",
		"resultado integrada\n",
	} {
		if !strings.Contains(string(index), want) {
			t.Errorf("README lacks %q:\n%s", want, index)
		}
	}
	data, _ := os.ReadFile(filepath.Join(dir, "metrics.json"))
	var m struct {
		Delivery *DeliveryRate `json:"delivery"`
	}
	if err := json.Unmarshal(data, &m); err != nil || m.Delivery == nil || m.Delivery.Integrated != 1 || m.Delivery.Causes[BucketCascade] != 1 || len(m.Delivery.Stories) != 3 {
		t.Errorf("metrics.json delivery = %+v, %v\n%s", m.Delivery, err, data)
	}
}

// The history moves forward one run at a time: the same cause grows the
// streak, another starts it over, delivery clears it, a story never judged
// leaves it as it was.
func TestCarryHistoryFollowsTheCause(t *testing.T) {
	evidence := StoryRun{Status: StepWarning, Validation: ValidationInconclusive}
	cases := []struct {
		name   string
		prev   StoryRun
		cause  string
		streak int
	}{
		{"first time", evidence, BucketEvidence, 1},
		{"same cause again", withHistory(evidence, BucketEvidence, 2), BucketEvidence, 3},
		{"another cause", withHistory(StoryRun{Status: StepFailed, Steps: []Step{{Status: StepFailed, FailureClass: FailureInfra}}}, BucketEvidence, 2), BucketEnvironment, 1},
		{"integrated", withHistory(StoryRun{Integration: IntegrationIntegrated}, BucketEvidence, 2), "", 0},
		{"canceled keeps it", withHistory(StoryRun{Status: StepCanceled}, BucketEvidence, 2), BucketEvidence, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var next StoryRun
			carryHistory(&next, c.prev)
			if next.LastCause != c.cause || next.CauseStreak != c.streak {
				t.Errorf("got %q×%d, want %q×%d", next.LastCause, next.CauseStreak, c.cause, c.streak)
			}
		})
	}
}

func withHistory(st StoryRun, cause string, streak int) StoryRun {
	st.LastCause, st.CauseStreak = cause, streak
	return st
}

func TestRerunWarningNeedsRepeatedRunsAndCause(t *testing.T) {
	base := StoryRun{ID: "US-101", Runs: 4, LastCause: BucketEvidence, CauseStreak: 2, UsageAll: &RunUsage{CostObservedUSD: 40, CostEstimatedUSD: 9}}
	if got, want := rerunWarning(base), "US-101 já rodou 3 vez(es) e parou por evidência nas últimas 2; revise a causa antes de gastar de novo (US$ 49.00 até agora)."; got != want {
		t.Errorf("warning = %q, want %q", got, want)
	}
	for name, st := range map[string]StoryRun{
		"few runs":      withRuns(base, 3),
		"one stop only": withHistory(base, BucketEvidence, 1),
		"decision":      withHistory(base, BucketDecision, 3),
		"no history":    withHistory(base, "", 0),
	} {
		if got := rerunWarning(st); got != "" {
			t.Errorf("%s: unexpected warning %q", name, got)
		}
	}
}

func withRuns(st StoryRun, runs int) StoryRun {
	st.Runs = runs
	return st
}

// A story that already ran three times and kept stopping for the same cause
// is flagged before any agent runs again; the run still goes on.
func TestRepeatedRerunIsWarnedBeforeAgentsRun(t *testing.T) {
	exec := &fakeExecutor{usage: &provider.Usage{InputTokens: 10, CostUSD: 0.1}}
	o, repo := newVerifierTest(t, exec, func(int) quality.Result { return quality.Result{Passed: true} })
	log := filepath.Join(t.TempDir(), "tokens.jsonl")
	var lines []string
	for _, run := range []string{"r1", "r2", "r3"} {
		b, _ := json.Marshal(UsageRecord{Run: run, Repo: repo, Story: "US-7", Reported: true, Usage: provider.Usage{InputTokens: 100, CostUSD: 16}})
		lines = append(lines, string(b))
	}
	if err := os.WriteFile(log, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.SetUsageLog(log)
	// The repository's last run: US-7 stopped without evidence, as in the
	// run before it.
	finished := time.Now()
	o.mu.Lock()
	o.run = Run{Repository: repo, Result: ResultSucceeded, StartedAt: &finished, FinishedAt: &finished, Stories: []StoryRun{{
		ID: "US-7", Title: "US-7 Loja", Status: StepWarning, Validation: ValidationInconclusive, Integration: IntegrationBlocked,
		LastCause: BucketEvidence, CauseStreak: 1,
	}}}
	o.mu.Unlock()

	if err := o.Start(realStory("Carrinho")); err != nil {
		t.Fatal(err)
	}
	run := waitDone(t, o)
	st := run.Stories[0]
	want := "US-7 já rodou 3 vez(es) e parou por evidência nas últimas 2; revise a causa antes de gastar de novo (US$ 48.00 até agora)."
	if st.RerunWarning != want || st.LastCause != BucketEvidence || st.CauseStreak != 2 {
		t.Fatalf("story = warning %q, last %q×%d", st.RerunWarning, st.LastCause, st.CauseStreak)
	}
	warnedAt, firstAgent := -1, -1
	for i, l := range run.Logs {
		if l.Message == want && l.Level == LevelWarn && warnedAt < 0 {
			warnedAt = i
		}
		if firstAgent < 0 && strings.Contains(l.Message, "concluída via") {
			firstAgent = i
		}
	}
	if warnedAt < 0 || (firstAgent >= 0 && firstAgent < warnedAt) {
		t.Errorf("the warning must be logged before the agents run (warning at %d, first agent at %d)", warnedAt, firstAgent)
	}
	if run.Result != ResultSucceeded || st.Usage == nil || st.Usage.Calls == 0 {
		t.Errorf("the warning never blocks the run: result %s, usage %+v", run.Result, st.Usage)
	}
	if run.Rate == nil || run.Rate.Total != 1 {
		t.Errorf("rate = %+v", run.Rate)
	}
	if last := run.Logs[len(run.Logs)-1].Message; !strings.Contains(last, "Taxa de entrega: ") {
		t.Errorf("the final line has no delivery rate: %q", last)
	}
}
