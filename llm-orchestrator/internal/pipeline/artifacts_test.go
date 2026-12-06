package pipeline

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"llm-orchestrator/internal/quality"
)

// A long output cut to the budget leaves its full text on disk, outside the
// repository, and the next prompt says where; agents may read that folder
// but it is not the repository they edit.
func TestClippedOutputPointsAtItsFullText(t *testing.T) {
	long := strings.Repeat("x", 3000) + "FIM-DO-PLANO"
	exec := &fakeExecutor{outputs: map[string][]string{"fe": {long + "\n" + fence(approved)}}}
	o, repo := newVerifierTest(t, exec, func(int) quality.Result { return quality.Result{Passed: true} })
	journal := t.TempDir()
	o.SetJournalDir(journal)
	o.baseStages = []Stage{
		{ID: "frontend", Title: "Front", Role: "fe", Implementer: true},
		{ID: "review", Title: "Review", Role: "rev", Gate: true, ReadOnly: true},
	}
	o.stages = o.baseStages
	policy := o.ws.Policy()
	policy.ContextBytes = 1000
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	_ = o.Start(realStory("Carrinho"))
	waitDone(t, o)

	prompt := lastPromptOf(exec, "rev")
	m := regexp.MustCompile("Íntegra em `([^`]+)`").FindStringSubmatch(prompt)
	if m == nil {
		t.Fatalf("no pointer to the full output:\n%s", prompt)
	}
	data, err := os.ReadFile(m[1])
	if err != nil || !strings.Contains(string(data), "FIM-DO-PLANO") {
		t.Fatalf("artifact %s: %v", m[1], err)
	}
	if !strings.HasPrefix(m[1], journal) || strings.HasPrefix(m[1], repo) {
		t.Errorf("artifact %s must live beside the journal, not in the repository", m[1])
	}
	exec.mu.Lock()
	defer exec.mu.Unlock()
	last := exec.reqs[len(exec.reqs)-1]
	if !slices.Contains(last.ReadDirs, filepath.Dir(filepath.Dir(m[1]))) {
		t.Errorf("artifacts folder not readable: %v", last.ReadDirs)
	}
}

// Without a journal there is nowhere to keep the outputs: the cut stays as it
// was, with no pointer.
func TestNoPointerWithoutJournal(t *testing.T) {
	sc := storyContext{ArtifactBytes: 1000, ArtifactPath: artifactLookup("")}
	out := sc.clipStep(Step{ID: "arch", Output: strings.Repeat("y", 2000)})
	if strings.Contains(out, "Íntegra") || !strings.Contains(out, truncationMark) {
		t.Errorf("out = %q", out)
	}
	dir := t.TempDir()
	sc.ArtifactPath = artifactLookup(dir)
	if out := sc.clipStep(Step{ID: "arch", Output: strings.Repeat("y", 2000)}); strings.Contains(out, "Íntegra") {
		t.Error("no pointer to a file that was never saved")
	}
	if out := sc.clipStep(Step{ID: "arch", Output: "curto"}); out != "curto" {
		t.Errorf("a short output is unchanged: %q", out)
	}
}

// A new run does not point at the previous run's files.
func TestNewRunClearsArtifacts(t *testing.T) {
	o, _ := newVerifierTest(t, &fakeExecutor{}, func(int) quality.Result { return quality.Result{Passed: true} })
	o.SetJournalDir(t.TempDir())
	_ = o.Start(realStory("Primeira"))
	waitDone(t, o)
	o.mu.RLock()
	root := o.artifactRootLocked()
	o.mu.RUnlock()
	stale := filepath.Join(root, "us01", "velho.md")
	if err := os.MkdirAll(filepath.Dir(stale), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = o.Start(realStory("Segunda"))
	waitDone(t, o)
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale artifact survived: %v", err)
	}
}
