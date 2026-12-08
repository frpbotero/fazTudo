package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"llm-orchestrator/internal/quality"
	"llm-orchestrator/internal/vcs"
)

// storyRoles are the agents a run called for its stories: discovery runs
// before any story.
func storyRoles(exec *fakeExecutor) []string {
	exec.mu.Lock()
	defer exec.mu.Unlock()
	var roles []string
	for _, r := range exec.roles {
		if r != DiscoveryStage.Role {
			roles = append(roles, r)
		}
	}
	return roles
}

// A link to the base's node_modules is a file to git, which a
// "node_modules/" ignore rule does not cover: every package's must be left
// out of commits, not only the root's.
func TestDependencyPathsCoverEveryPackage(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, repo, "miseos-api/package.json", "{}")
	writeFile(t, repo, "miseos-front/package.json", "{}")

	got := dependencyPaths(repo, []string{"libs/core"})

	for _, want := range []string{"node_modules", ".venv", "miseos-api/node_modules", "miseos-front/node_modules", "libs/core/venv",
		".faztudo/reports", "miseos-api/.faztudo/reports", "libs/core/.faztudo/reports"} {
		if !slices.Contains(got, want) {
			t.Errorf("faltou %s em %v", want, got)
		}
	}
}

// The per-case reports the suggested checks write are no one's change: a
// story's commit leaves them out with or without the local exclude rule,
// and with it git ignores them in every worktree of the repository.
func TestReportsStayOutOfCommits(t *testing.T) {
	ctx := context.Background()
	for _, excluded := range []bool{false, true} {
		repo := t.TempDir()
		writeFile(t, repo, "miseos-api/package.json", "{}")
		initRepo(t, repo)
		if excluded {
			ignoreReports(repo, nil)
		}
		writeFile(t, repo, ".faztudo/reports/test.json", "{}")
		writeFile(t, repo, "miseos-api/.faztudo/reports/test.json", "{}")
		writeFile(t, repo, ".faztudo/skills/spec.md", "complemento")
		writeFile(t, repo, "miseos-api/src/cart.ts", "export const a = 1;\n")
		g, _, err := vcs.Open(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}

		c, err := g.CommitAll(ctx, "faztudo(US-1): carrinho", dependencyPaths(repo, nil)...)
		if err != nil || c == nil {
			t.Fatalf("excluded=%v: commit %+v, %v", excluded, c, err)
		}
		var files []string
		for _, f := range c.Files {
			files = append(files, f.Path)
		}
		slices.Sort(files)
		if want := []string{".faztudo/skills/spec.md", "miseos-api/src/cart.ts"}; !slices.Equal(files, want) {
			t.Errorf("excluded=%v: committed %v, want %v", excluded, files, want)
		}
	}

	repo := t.TempDir()
	writeFile(t, repo, "README.md", "x")
	initRepo(t, repo)
	ignoreReports(repo, nil)
	ignoreReports(repo, nil) // idempotent
	data, _ := os.ReadFile(filepath.Join(repo, ".git", "info", "exclude"))
	if n := strings.Count(string(data), reportIgnore); n != 1 {
		t.Fatalf("exclude file has the rule %d times:\n%s", n, data)
	}
	work := filepath.Join(t.TempDir(), "us-1")
	gitOut(t, repo, "worktree", "add", "-q", "-b", "us-1", work)
	writeFile(t, work, "web/.faztudo/reports/test.xml", "<x/>")
	if out := gitOut(t, work, "status", "--porcelain", "--untracked-files=all"); out != "" {
		t.Errorf("a worktree shows the reports: %q", out)
	}
}

func TestCheckDirsKeepsTheFoldersCommandsRunIn(t *testing.T) {
	checks := []quality.Command{{Run: "cd miseos-api && npm run lint"}, {Run: "cd 'my app' && npm test"}}
	got := checkDirs(checks, []string{".", "miseos-api", "miseos-front", "my app"})
	if !slices.Equal(got, []string{"miseos-api", "my app"}) {
		t.Fatalf("checkDirs = %v", got)
	}
	if got := checkDirs([]quality.Command{{Run: "go test ./..."}}, []string{".", "web"}); !slices.Equal(got, []string{"."}) {
		t.Fatalf("checkDirs = %v", got)
	}
}

// A package the commands run in that has nothing installed and no lockfile
// to install from would fail every verification with "command not found":
// the run stops before the first story's agents.
func TestPreflightStopsWhenAPackageCannotGetItsDependencies(t *testing.T) {
	exec := &fakeExecutor{}
	o, repo := newVerifierTest(t, exec, alwaysPasses)
	writeFile(t, repo, "api/package.json", `{"devDependencies":{"eslint":"9"}}`)
	policy := o.ws.Policy()
	policy.Checks = []quality.Command{{Name: "api: lint", Run: "cd api && npm run lint"}}
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}

	_ = o.Start(realStory("Carrinho"))
	run := waitDone(t, o)

	if roles := storyRoles(exec); run.Result != ResultFailed || len(roles) != 0 {
		t.Fatalf("result %s after story agent call(s) %v", run.Result, roles)
	}
	first := run.Stories[0].Steps[0]
	if first.Status != StepFailed || !strings.Contains(first.Error, "dependências do projeto indisponíveis (api: sem node_modules") {
		t.Fatalf("first step = %s %q", first.Status, first.Error)
	}
	if run.Resume == nil || run.Resume.Story != 0 {
		t.Fatalf("resume point = %+v", run.Resume)
	}
}

// The MiseOS run: the worktree had no node_modules and lint exited 127. At
// the baseline that stops the story before any agent, with what to do.
func TestMissingToolAtTheBaselineStopsBeforeAnyAgent(t *testing.T) {
	o, exec := newBaselineTest(t, func(int) quality.Result {
		return quality.Result{ExitCode: 127, Output: "> api@1.0.0 lint\n> eslint .\n\nsh: eslint: command not found"}
	})
	_ = o.Start(realStory("Carrinho"))
	run := waitDone(t, o)

	if roles := storyRoles(exec); run.Result != ResultFailed || len(roles) != 0 {
		t.Fatalf("result %s after story agent call(s) %v", run.Result, roles)
	}
	st := run.Stories[0]
	if st.Baseline == nil || !strings.Contains(st.Baseline.Unavailable["unit"], "ferramenta ausente: sh: eslint: command not found") {
		t.Fatalf("baseline = %+v", st.Baseline)
	}
	if first := st.Steps[0]; first.FailureClass != FailureInfra || !strings.Contains(first.Error, "instale as dependências") {
		t.Errorf("first step = %q %q", first.FailureClass, first.Error)
	}
}

// A command that cannot start proves nothing about any fix: the gate settles
// without a fix round, even when another command failed on the code.
func TestMissingToolGetsNoFixRoundEvenBesideACodeFailure(t *testing.T) {
	exec := &fakeExecutor{}
	o, _ := newVerifierTest(t, exec, func(n int) quality.Result {
		if n%2 == 1 {
			return quality.Result{ExitCode: 1, Output: "src/cart.ts\n  3:1  error  'total' is not defined  no-undef"}
		}
		return quality.Result{ExitCode: 127, Output: "sh: ng: command not found"}
	})
	// Both run in the same layer: lint first, then the build.
	policy := o.ws.Policy()
	policy.Checks = []quality.Command{{Name: "lint", Run: "npm run lint"}, {Name: "build", Run: "npm run build"}}
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}

	_ = o.Start(realStory("Carrinho"))
	run := waitDone(t, o)

	if calls := exec.count("fe"); calls != 1 {
		t.Fatalf("frontend calls = %d, want only the implementation: %s", calls, joinedStepIDs(run.Stories[0].Steps))
	}
	checks := step(run.Stories[0].Steps, "checks")
	if checks == nil || checks.Status != StepWarning || !strings.Contains(checks.Error, "infraestrutura") {
		t.Fatalf("checks = %+v", checks)
	}
	if !slices.ContainsFunc(checks.Issues, func(is Issue) bool {
		return is.Infra && strings.Contains(is.InfraReason, "dependências não estão instaladas")
	}) {
		t.Errorf("issues = %+v", checks.Issues)
	}
}

// The readability check runs again on every assessment: a long line that is
// gone is fixed, even when the tests were skipped for a red build.
func TestStaticCauseGoneIsFixedEvenWithSkippedCommands(t *testing.T) {
	o, _ := newVerifierTest(t, &fakeExecutor{}, alwaysPasses)
	o.run.Stories = []StoryRun{{Causes: []Cause{
		{Fingerprint: "long", Status: causeOpen, Static: true},
		{Fingerprint: "test", Status: causeOpen},
	}}}

	o.closeCauses(&storyState{skipped: true}, nil)

	causes := o.causes(0)
	if causes["long"].Status != causeFixed || causes["test"].Status != causeUnverified {
		t.Fatalf("causes = %+v", causes)
	}
}

// Every gate after a failing command re-runs it and settles the same
// failure: the delivery lists it once.
func TestPendingIssuesAreListedOnce(t *testing.T) {
	lint := Issue{Severity: "alta", Description: "lint falhou", Location: "api: lint", Fingerprints: []string{"f1"}}
	steps := []Step{
		{ID: "checks", Status: StepWarning, Issues: []Issue{lint}},
		{ID: "security", Status: StepWarning, Issues: []Issue{lint, {Description: "outra", Location: "x"}}},
		{ID: "review", Status: StepWarning, Issues: []Issue{lint}},
	}
	if got := pendingIssues(steps); len(got) != 2 {
		t.Fatalf("pending = %+v", got)
	}
	steps[0].Checks = []quality.Result{{Name: "api: lint"}}
	steps[1].Checks = []quality.Result{{Name: "api: lint"}}
	out := renderPendencies(Run{Stories: []StoryRun{{ID: "US-1", Title: "Login", Steps: steps}}})
	if n := strings.Count(out, "lint falhou"); n != 1 {
		t.Errorf("issue listed %d times:\n%s", n, out)
	}
	if n := strings.Count(out, "Verificação `api: lint` falhou"); n != 1 {
		t.Errorf("check listed %d times:\n%s", n, out)
	}
}
