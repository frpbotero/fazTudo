package pipeline

import (
	"strings"
	"testing"

	"llm-orchestrator/internal/provider"
	"llm-orchestrator/internal/quality"
	"llm-orchestrator/internal/workspace"
)

func requestOf(t *testing.T, exec *fakeExecutor, role string) provider.Request {
	t.Helper()
	exec.mu.Lock()
	defer exec.mu.Unlock()
	for _, r := range exec.reqs {
		if r.Role == role {
			return r
		}
	}
	t.Fatalf("no call for %s", role)
	return provider.Request{}
}

func sessionTest(t *testing.T, tune func(*workspace.Policy)) (*fakeExecutor, Run) {
	t.Helper()
	exec := &fakeExecutor{sessions: true}
	o, _ := newVerifierTest(t, exec, func(int) quality.Result { return quality.Result{Passed: true} })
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
	_ = o.Start(realStory("Como cliente quero ver o total do carrinho na página."))
	return exec, waitDone(t, o)
}

// Passo 0 starts the story's conversation; spec, architect and implementer
// resume it with a prompt that leaves out what it already holds. The review
// starts clean.
func TestSequentialStagesShareTheStoryConversation(t *testing.T) {
	exec, run := sessionTest(t, nil)

	first := requestOf(t, exec, "Context Scout")
	if !first.KeepSession || first.Session != nil {
		t.Errorf("Passo 0 starts the conversation: keep %v, session %+v", first.KeepSession, first.Session)
	}
	for _, role := range []string{"Staff Spec Engineer", "Chief Architect"} {
		req := requestOf(t, exec, role)
		if req.Session == nil || req.Session.ID != "conversa-1" || !req.KeepSession {
			t.Errorf("%s does not resume: %+v", role, req.Session)
		}
		if !strings.HasPrefix(req.ResumePrompt, resumeHeader) || strings.Contains(req.ResumePrompt, "## User Story") {
			t.Errorf("%s resume prompt repeats the shared context:\n%s", role, req.ResumePrompt)
		}
		if !strings.Contains(req.Prompt, "## User Story") {
			t.Errorf("%s full prompt must stay whole for another provider", role)
		}
	}
	// What the conversation made is not sent again: the architect saw the spec.
	if arch := requestOf(t, exec, "Chief Architect"); !strings.Contains(arch.Prompt, "artifact-Staff Spec Engineer") ||
		strings.Contains(arch.ResumePrompt, "artifact-Staff Spec Engineer") {
		t.Error("the spec, made in this conversation, must be in the full prompt only")
	}
	if rev := requestOf(t, exec, "Staff Reviewer"); rev.KeepSession || rev.Session != nil {
		t.Errorf("the review must start clean: %+v", rev)
	}

	sr := run.Stories[0]
	if sr.Session == nil || len(sr.SessionSeen) < 3 || sr.SessionSeen[0] != "context" {
		t.Errorf("story session = %+v %v", sr.Session, sr.SessionSeen)
	}
	if spec := step(sr.Steps, "spec"); len(spec.Calls) != 1 || !spec.Calls[0].Resumed || spec.Calls[0].PromptBytes >= len(requestOf(t, exec, "Staff Spec Engineer").Prompt) {
		t.Errorf("the call record must show the resumed, shorter prompt: %+v", spec.Calls)
	}
}

func TestSessionsOffKeepsNothing(t *testing.T) {
	exec, run := sessionTest(t, func(p *workspace.Policy) { p.Sessions = workspace.SessionsOff })
	exec.mu.Lock()
	defer exec.mu.Unlock()
	for _, r := range exec.reqs {
		if r.KeepSession || r.Session != nil {
			t.Fatalf("%s kept a session with sessions off", r.Role)
		}
	}
	if run.Stories[0].Session != nil {
		t.Error("no session recorded")
	}
}

// The implementer that built the story fixes a failing check in its own
// conversation, without the plan it already holds.
func TestFixResumesTheImplementerConversation(t *testing.T) {
	exec := &fakeExecutor{sessions: true}
	o, _ := newVerifierTest(t, exec, func(n int) quality.Result {
		if n == 1 {
			return quality.Result{ExitCode: 1, Output: "FAIL cart.test.mjs: expected 2, got 1"}
		}
		return quality.Result{Passed: true}
	})
	_ = o.Start(realStory("Carrinho soma itens"))
	waitDone(t, o)
	exec.mu.Lock()
	defer exec.mu.Unlock()
	var fixes []provider.Request
	for _, r := range exec.reqs {
		if r.Role == "fe" {
			fixes = append(fixes, r)
		}
	}
	if len(fixes) < 2 {
		t.Fatalf("no fix call: %d implementer calls", len(fixes))
	}
	fix := fixes[1]
	if fix.Session == nil || !strings.Contains(fix.ResumePrompt, "Correções obrigatórias") || strings.Contains(fix.ResumePrompt, "## User Story") {
		t.Errorf("fix does not resume the implementer's conversation:\n%+v\n%s", fix.Session, fix.ResumePrompt)
	}
}
