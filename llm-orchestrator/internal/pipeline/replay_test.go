package pipeline

import (
	"encoding/json"
	"strings"
	"testing"

	"llm-orchestrator/internal/quality"
)

// recordedRun is a story as a real run left it before the rules changed: QA
// accepted two scenarios citing proven cases and, loosely, their command,
// and both were recorded without evidence; a missing web test had been
// asked of the backend, and the review settled on it.
func recordedRun() Run {
	qa := "Julgamentos.\n" + fence(`{"status": "approved", "issues": [], "scenarios": [
		{"id": "AC-1", "criterion": "Remover o painel", "method": "teste unitário", "status": "aceito", "tests": ["US1-WEB-01"], "commands": ["ng test"]},
		{"id": "AC-2", "criterion": "Rota do painel responde 404", "method": "e2e", "status": "aceito", "tests": ["US1-API-01"], "commands": ["npm run test:e2e"]}]}`)
	proven := func(id, name string) quality.Trace {
		return quality.Trace{Requirement: quality.Requirement{ID: id}, Status: quality.TraceProven, Files: []string{"a.spec.ts"},
			Cases: []quality.CaseRef{{Name: name, Status: quality.CasePassed, Command: "web: test"}}}
	}
	return Run{Stories: []StoryRun{{
		ID: "US-1", Title: "US-1 Simplificar", Status: StepWarning, Validation: ValidationFailed,
		Plan: &Plan{Agents: []string{"frontend", "backend"}, Acceptance: []AcceptanceScenario{
			{Criterion: "Remover o painel"}, {Criterion: "Rota do painel responde 404"}}},
		Trace: []quality.Trace{
			proven("US1-WEB-01", "menu › US1-WEB-01 sem painel"), proven("US1-API-01", "api › US1-API-01 painel 404"),
			{Requirement: quality.Requirement{ID: "US1-WEB-02", Kind: "unit"}},
		},
		Acceptance: []ScenarioResult{
			{ID: "AC-1", Criterion: "Remover o painel", Status: ScenarioNoEvidence},
			{ID: "AC-2", Criterion: "Rota do painel responde 404", Status: ScenarioNoEvidence},
		},
		Causes: []Cause{{Fingerprint: "t", Title: "Testes da especificação sem implementação (backend)", Owner: "backend", Status: causePending}},
		Steps: []Step{
			{ID: "frontend", Status: StepDone},
			{ID: "checks", Status: StepDone, Validation: ValidationPassed, Checks: []quality.Result{{Name: "web: test", Command: "cd web && npx ng test --reporters=junit", Passed: true}}},
			{ID: "review", Status: StepDone, Validation: ValidationFailed},
			{ID: "review-verify-2", Kind: "verify", Status: StepWarning, Issues: []Issue{{Agent: "backend", Class: classMissingTest, Description: "US1-WEB-02 sem teste"}}},
			{ID: "acceptance", Status: StepDone, Validation: ValidationInconclusive, Output: qa},
		},
	}}}
}

func TestReplayJudgesARecordedRunWithTheCurrentRules(t *testing.T) {
	replays := ReplayRun(recordedRun(), DefaultStages, true)
	if len(replays) != 1 {
		t.Fatalf("replays = %+v", replays)
	}
	r := replays[0]
	for _, want := range []string{
		"cenário AC-1: sem evidência → aceito",
		"cenário AC-2: sem evidência → aceito",
		"QA funcional e aceitação: inconclusiva → aprovada",
		"teste US1-WEB-02 sem implementação: pedido a backend → frontend",
	} {
		if !slicesContains(r.Changes, want) {
			t.Errorf("missing change %q in %v", want, r.Changes)
		}
	}
	// The review settled on a missing test, which a command found: not a
	// reservation, even with the stack policy.
	if r.Recorded != ValidationFailed || r.Replayed != ValidationFailed {
		t.Errorf("validation %s → %s", r.Recorded, r.Replayed)
	}

	// Without that executable issue, only a review's opinion is left: with
	// the stack policy the story is approved with reservations.
	run := recordedRun()
	run.Stories[0].Steps[3].Issues = []Issue{{Agent: "frontend", Description: "nome confuso"}}
	if got := ReplayRun(run, DefaultStages, true)[0].Replayed; got != ValidationReserved {
		t.Errorf("stack policy: %s", got)
	}
	if got := ReplayRun(run, DefaultStages, false)[0].Replayed; got != ValidationFailed {
		t.Errorf("block policy: %s", got)
	}
}

func TestReadJournalAndSkipStoriesNeverDeveloped(t *testing.T) {
	run := recordedRun()
	run.Stories = append(run.Stories, StoryRun{ID: "US-2", Status: StepSkipped})
	data, err := json.Marshal(journal{Schema: 1, Run: run})
	if err != nil {
		t.Fatal(err)
	}
	read, err := ReadJournal(data)
	if err != nil || len(read.Stories) != 2 {
		t.Fatalf("read = %+v, %v", read, err)
	}
	if got := ReplayRun(read, DefaultStages, false); len(got) != 1 || got[0].ID != "US-1" {
		t.Errorf("a skipped story has nothing to judge: %+v", got)
	}
	if _, err := ReadJournal([]byte(`{"run": {"stories": []}}`)); err == nil || !strings.Contains(err.Error(), "nenhuma US") {
		t.Errorf("empty journal: %v", err)
	}
	if _, err := ReadJournal([]byte(`{`)); err == nil {
		t.Error("broken JSON must be refused")
	}
}

func slicesContains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
