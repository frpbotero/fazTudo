package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"

	"llm-orchestrator/internal/quality"
)

// newEnvTest is a reviewed repository whose policy brings the environment
// up and cleans it; ran records every command, and fail names one to fail.
func newEnvTest(t *testing.T, fail *string) (*Orchestrator, string, *fakeExecutor, *[]string) {
	t.Helper()
	o, repo, exec := newReviewedTest(t, func() bool { return true })
	exec.answer = nil
	policy := o.ws.Policy()
	policy.EnvSetup = []quality.Command{{Name: "subir serviços", Run: "docker compose up -d"}}
	policy.EnvReset = []quality.Command{{Name: "recriar banco de teste", Run: "make db-reset"}}
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	var ran []string
	o.runCheck = func(_ context.Context, _ string, c quality.Command, _ time.Duration) quality.Result {
		ran = append(ran, c.Name)
		if c.Name == *fail {
			return quality.Result{Name: c.Name, Command: c.Run, ExitCode: 1, Output: "Cannot connect to the Docker daemon"}
		}
		return quality.Result{Name: c.Name, Command: c.Run, Passed: true}
	}
	return o, repo, exec, &ran
}

// The environment is brought up once and cleaned before each story, so a
// story never starts on what the one before left behind.
func TestEnvironmentIsSetUpOnceAndResetBeforeEachStory(t *testing.T) {
	none := ""
	o, repo, _, ran := newEnvTest(t, &none)
	initRepo(t, repo)
	_ = o.Start(StartOptions{Stories: threeStories[:2], Source: "Markdown"})
	run := waitDone(t, o)
	if run.Result != ResultSucceeded || run.Validation != ValidationPassed {
		t.Fatalf("result %s, validation %s", run.Result, run.Validation)
	}
	setups, resets := 0, 0
	for _, name := range *ran {
		switch name {
		case "subir serviços":
			setups++
		case "recriar banco de teste":
			resets++
		}
	}
	if setups != 1 || resets != 2 {
		t.Errorf("setup ran %d time(s), reset %d; commands: %v", setups, resets, *ran)
	}
	if (*ran)[0] != "subir serviços" || (*ran)[1] != "recriar banco de teste" {
		t.Errorf("the environment comes before any project command: %v", *ran)
	}
}

// An environment command that fails stops the run before any story agent,
// saying which command failed; resuming runs it again.
func TestEnvironmentCommandThatFailsStopsBeforeAnyAgent(t *testing.T) {
	fail := "subir serviços"
	o, repo, exec, _ := newEnvTest(t, &fail)
	initRepo(t, repo)
	_ = o.Start(StartOptions{Stories: threeStories[:1], Source: "Markdown"})
	run := waitDone(t, o)
	first := run.Stories[0].Steps[0]
	if run.Result != ResultFailed || exec.count("ra") != 0 || first.Status != StepFailed ||
		!strings.Contains(first.Error, `o preparo do ambiente "subir serviços" falhou`) || !strings.Contains(first.Error, "Docker daemon") {
		t.Fatalf("result %s, implementer %d, first step %s %q", run.Result, exec.count("ra"), first.Status, first.Error)
	}
	if run.Resume == nil || run.Resume.Step != first.ID {
		t.Fatalf("resume point = %+v", run.Resume)
	}
	fail = ""
	if err := o.Resume(); err != nil {
		t.Fatal(err)
	}
	if run = waitDone(t, o); run.Result != ResultSucceeded || run.Stories[0].Integration != IntegrationIntegrated {
		t.Errorf("resumed: %s, %s", run.Result, run.Stories[0].Integration)
	}

	fail = "recriar banco de teste"
	o2, repo2, exec2, _ := newEnvTest(t, &fail)
	initRepo(t, repo2)
	_ = o2.Start(StartOptions{Stories: threeStories[:1], Source: "Markdown"})
	if run := waitDone(t, o2); run.Result != ResultFailed || exec2.count("ra") != 0 ||
		!strings.Contains(run.Stories[0].Steps[0].Error, "a limpeza do ambiente") {
		t.Errorf("reset failure: %s %q", run.Result, run.Stories[0].Steps[0].Error)
	}
}
