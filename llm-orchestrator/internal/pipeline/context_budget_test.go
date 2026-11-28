package pipeline

import (
	"strings"
	"testing"

	"llm-orchestrator/internal/provider"
	"llm-orchestrator/internal/quality"
	"llm-orchestrator/internal/stories"
)

func TestGatesSeeTheChangedFilesAndArtifactsFitTheBudget(t *testing.T) {
	exec := &fakeExecutor{outputs: map[string][]string{"fe": {strings.Repeat("x", 3000) + "\n" + fence(approved)}}}
	o, repo := newVerifierTest(t, exec, func(int) quality.Result { return quality.Result{Passed: true} })
	o.baseStages = []Stage{
		{ID: "frontend", Title: "Front", Role: "fe", Implementer: true},
		{ID: "checks", Title: "Checks", Role: "gate", Verifier: true},
		{ID: "review", Title: "Review", Role: "rev", Gate: true, ReadOnly: true},
	}
	o.stages = o.baseStages
	policy := o.ws.Policy()
	policy.ContextBytes = 1000
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	exec.onCall = func(req provider.Request) {
		if req.Role == "fe" {
			writeFile(t, repo, "src/cart.js", "export const total = 1\n")
		}
	}
	_ = o.Start(realStory("Carrinho"))
	run := waitDone(t, o)
	prompt := lastPromptOf(exec, "rev")
	if !strings.Contains(prompt, "## Arquivos alterados nesta US") || !strings.Contains(prompt, "`src/cart.js`") {
		t.Errorf("the reviewer was not pointed at the change:\n%s", prompt)
	}
	if strings.Contains(lastPromptOf(exec, "fe"), "Arquivos alterados nesta US") {
		t.Error("only gates get the changed files")
	}
	if !strings.Contains(prompt, truncationMark) || strings.Count(prompt, "x") > 1500 {
		t.Error("the front-end's long output must be cut to the budget, saying so")
	}
	rev := step(run.Stories[0].Steps, "review")
	if len(rev.Calls) != 1 || rev.Calls[0].Truncated != 1 || rev.Calls[0].PromptBytes == 0 {
		t.Errorf("the call record must count the cut: %+v", rev.Calls)
	}
}

func TestWriteChangedCutsALongList(t *testing.T) {
	var files []string
	for i := range maxChangedListed + 5 {
		files = append(files, strings.Repeat("a", i+1)+".go")
	}
	var b strings.Builder
	writeChanged(&b, files)
	if !strings.Contains(b.String(), "e mais 5") || strings.Count(b.String(), ".go`") != maxChangedListed {
		t.Errorf("list = %s", b.String())
	}
}

func TestSameContentKeepsTheApproval(t *testing.T) {
	exec := &fakeExecutor{}
	calls := 0
	o, repo := newVerifierTest(t, exec, func(int) quality.Result { calls++; return quality.Result{Passed: true} })
	o.baseStages = []Stage{
		{ID: "frontend", Title: "Front", Role: "fe", Implementer: true},
		{ID: "checks", Title: "Checks", Role: "gate", Verifier: true},
		{ID: "docs", Title: "Docs", Role: "doc"},
		{ID: "checks2", Title: "Checks 2", Role: "gate", Verifier: true},
	}
	o.stages = o.baseStages
	exec.onCall = func(req provider.Request) {
		// Both agents write the same content: the second rewrite changes nothing.
		writeFile(t, repo, "src/cart.js", "export const total = 1\n")
	}
	_ = o.Start(realStory("Carrinho"))
	run := waitDone(t, o)
	if c := step(run.Stories[0].Steps, "checks2"); c.Status != StepSkipped || !strings.Contains(c.Note, "mesmo conteúdo") {
		t.Errorf("second verification = %s %q", c.Status, c.Note)
	}
	if calls != 1 {
		t.Errorf("the commands ran %d time(s) for one content", calls)
	}
}

// The document's closing assumptions reach every stage: a premise at the
// end of a long shared context ("dados históricos não são excluídos")
// answers what Passo 0 would otherwise ask the user.
func TestDocumentAssumptionsReachTheStages(t *testing.T) {
	preamble := strings.Repeat("Planejamento: US-101 antes de US-102.\n", 60) + "- Dados históricos: não excluir dados existentes."
	if len(preamble) <= 2_000 || len(preamble) > maxPreambleBytes {
		t.Fatalf("fixture of %d bytes must sit between the old and the new cap", len(preamble))
	}
	var b strings.Builder
	writeContext(&b, storyContext{Preamble: preamble, Story: stories.Story{ID: "US-101", Title: "US-101", Content: "x"}}, nil)
	if !strings.Contains(b.String(), "Dados históricos: não excluir dados existentes.") || strings.Contains(b.String(), truncationMark) {
		t.Errorf("the closing assumption was cut:\n%s", b.String()[len(b.String())-300:])
	}
}

// A command's cache is newer than the story's start, but git ignores it: the
// reviewer must not be shown it as a change of the story.
func TestReviewerIsNotShownFilesGitIgnores(t *testing.T) {
	exec := &fakeExecutor{}
	o, repo := newParallelStoryTest(t, exec)
	o.baseStages = []Stage{
		{ID: "frontend", Title: "Front", Role: "fe", Implementer: true},
		{ID: "review", Title: "Review", Role: "rev", Gate: true, ReadOnly: true},
	}
	o.stages = o.baseStages
	writeFile(t, repo, ".gitignore", ".angular/\n")
	initRepo(t, repo)
	exec.onCall = func(req provider.Request) {
		if req.Role == "fe" {
			writeFile(t, repo, "src/cart.js", "export const total = 1\n")
			writeFile(t, repo, ".angular/cache/manifest.json", "{}\n")
		}
	}
	_ = o.Start(StartOptions{Stories: threeStories[:1], Source: "Markdown"})
	waitDone(t, o)
	prompt := lastPromptOf(exec, "rev")
	if !strings.Contains(prompt, "`src/cart.js`") {
		t.Fatalf("the reviewer was not pointed at the change:\n%s", prompt)
	}
	if strings.Contains(prompt, ".angular/cache/manifest.json") {
		t.Errorf("an ignored cache file was shown as a change:\n%s", prompt)
	}
}
