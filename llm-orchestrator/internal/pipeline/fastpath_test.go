package pipeline

import (
	"fmt"
	"slices"
	"testing"

	"llm-orchestrator/internal/provider"
	"llm-orchestrator/internal/quality"
	"llm-orchestrator/internal/workspace"
)

func passo0(change, files, areas string) string {
	return fmt.Sprintf("Passo 0.\n\n```json\n{\"decision\": \"implement\", \"reason\": \"não existe\", "+
		"\"change_type\": %q, \"change_reason\": \"só texto\", \"files\": %s, \"areas\": %s}\n```", change, files, areas)
}

// fastTest runs a story through the default stages with Passo 0's answer.
func fastTest(t *testing.T, assess string, edit func(repo string), tune func(*workspace.Policy)) (Run, []string) {
	t.Helper()
	exec := &fakeExecutor{outputs: map[string][]string{"Context Scout": {assess}}}
	o, repo := newVerifierTest(t, exec, func(int) quality.Result { return quality.Result{Passed: true} })
	o.baseStages = DefaultStages
	o.stages = resolveStages(DefaultStages, nil)
	policy := o.ws.Policy()
	policy.Flow = workspace.FlowFull
	if tune != nil {
		tune(&policy)
	}
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	exec.onCall = func(req provider.Request) {
		if (req.Role == "Backend & ML Engineer" || req.Role == "Frontend Specialist") && edit != nil {
			edit(repo)
		}
	}
	_ = o.Start(realStory("Corrigir a grafia da mensagem de boas-vindas no texto de ajuda."))
	run := waitDone(t, o)
	exec.mu.Lock()
	defer exec.mu.Unlock()
	return run, slices.Clone(exec.roles)
}

func ran(roles []string, role string) bool { return slices.Contains(roles, role) }

// A trivial, low-risk story expected to touch one file runs Passo 0, the
// implementer, the executable checks and one review: no spec, no architect,
// no review lenses.
func TestTrivialStoryTakesTheFastPath(t *testing.T) {
	run, roles := fastTest(t, passo0("trivial", `["docs/ajuda.md"]`, `["frontend"]`),
		func(repo string) { writeFile(t, repo, "docs/ajuda.md", "Bem-vindo\n") }, nil)
	want := []string{"Staff Engineer (Discovery)", "Context Scout", "Frontend Specialist", "Staff Reviewer"}
	if !slices.Equal(roles, want) {
		t.Errorf("agents = %v, want %v", roles, want)
	}
	sr := run.Stories[0]
	if !sr.FastPath || sr.Plan == nil || sr.Plan.Source != "fast" {
		t.Errorf("story not marked fast: %+v / %+v", sr.FastPath, sr.Plan)
	}
	if s := step(sr.Steps, "spec"); s.Status != StepOmitted || s.Note != fastNote {
		t.Errorf("spec = %s %q", s.Status, s.Note)
	}
	if s := step(sr.Steps, "checks"); s.Status == StepOmitted {
		t.Error("the executable checks always run")
	}
}

// What does not qualify runs the whole flow: not trivial, no files named, too
// many files, or the policy turned off.
func TestFastPathNeedsEveryCondition(t *testing.T) {
	cases := map[string]struct {
		assess string
		tune   func(*workspace.Policy)
	}{
		"feature":    {assess: passo0("feature", `["a.go"]`, `["backend"]`)},
		"no files":   {assess: passo0("trivial", `[]`, `["backend"]`)},
		"too many":   {assess: passo0("trivial", `["a","b","c","d"]`, `["backend"]`)},
		"no json":    {assess: "Passo 0 sem bloco."},
		"policy off": {assess: passo0("trivial", `["a.go"]`, `["backend"]`), tune: func(p *workspace.Policy) { p.FastPath = workspace.FastPathOff }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			run, roles := fastTest(t, c.assess, nil, c.tune)
			if run.Stories[0].FastPath || !ran(roles, "Staff Spec Engineer") || !ran(roles, "Chief Architect") {
				t.Errorf("full flow expected, agents = %v", roles)
			}
		})
	}
}

// A story whose risk rules match is not trivial for the orchestrator, whatever
// Passo 0 says.
func TestRiskyStoryIsNeverFast(t *testing.T) {
	run, roles := fastTest(t, passo0("trivial", `["auth/login.go"]`, `["backend"]`), nil, func(p *workspace.Policy) {
		p.RiskRules = []workspace.RiskRule{{Name: "tudo", Keywords: []string{"mensagem"}, Level: workspace.RiskHigh, Require: []string{"security"}}}
	})
	if run.Stories[0].FastPath || !ran(roles, "Chief Architect") {
		t.Errorf("risky story took the fast path: %v", roles)
	}
}

// The real diff decides: past the expected size, the stages ahead run as in
// the full flow (security and the review lenses), without redoing the ones
// already passed.
func TestFastPathIsUndoneByABigDiff(t *testing.T) {
	run, roles := fastTest(t, passo0("trivial", `["a.go"]`, `["backend"]`), func(repo string) {
		for i := range 5 {
			writeFile(t, repo, fmt.Sprintf("pkg/f%d.go", i), "package pkg\n")
		}
	}, nil)
	if run.Stories[0].FastPath {
		t.Error("fast path kept after a 5-file diff")
	}
	if ran(roles, "Staff Spec Engineer") || ran(roles, "Chief Architect") {
		t.Errorf("stages already passed were redone: %v", roles)
	}
	if !ran(roles, "AppSec & QA Engineer") {
		t.Errorf("security must run once the fast path is undone: %v", roles)
	}
}
