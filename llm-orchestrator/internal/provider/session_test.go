package provider

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"testing"
)

func TestSessionArgs(t *testing.T) {
	plain := ClaudeCLI.Args(Invocation{})
	keep := ClaudeCLI.Args(Invocation{Session: Session{ID: "s1", Keep: true}})
	resume := ClaudeCLI.Args(Invocation{ReadOnly: true, Session: Session{ID: "s1", Resume: true}})
	if !slices.Contains(plain, "--no-session-persistence") || slices.Contains(plain, "--resume") {
		t.Errorf("a plain call keeps nothing: %v", plain)
	}
	if !containsSeq(keep, "--session-id", "s1") || slices.Contains(keep, "--no-session-persistence") {
		t.Errorf("keep: %v", keep)
	}
	// Resuming keeps the call's own permissions: a read-only stage stays so.
	if !containsSeq(resume, "--resume", "s1") || !containsSeq(resume, "--permission-mode", "plan") || !slices.Contains(resume, "--safe-mode") {
		t.Errorf("resume: %v", resume)
	}

	if c := CodexCLI.Args(Invocation{}); !slices.Contains(c, "--ephemeral") {
		t.Errorf("a plain codex call is ephemeral: %v", c)
	}
	if c := CodexCLI.Args(Invocation{Session: Session{Keep: true}}); slices.Contains(c, "--ephemeral") || !containsSeq(c, "--sandbox", "workspace-write") {
		t.Errorf("codex keep: %v", c)
	}
	c := CodexCLI.Args(Invocation{ReadOnly: true, Model: "m", Session: Session{ID: "t1", Resume: true}})
	if !slices.Equal(c[:2], []string{"exec", "resume"}) || !containsSeq(c, "-c", `sandbox_mode="read-only"`) ||
		!slices.Equal(c[len(c)-2:], []string{"t1", "-"}) || slices.Contains(c, "--sandbox") {
		t.Errorf("codex resume: %v", c)
	}
}

func TestParseReadsSessionIDs(t *testing.T) {
	if p, _ := parseClaude(`{"type":"result","result":"ok","session_id":"abc","usage":{}}`); p.SessionID != "abc" {
		t.Errorf("claude session = %q", p.SessionID)
	}
	out := "{\"type\":\"thread.started\",\"thread_id\":\"t9\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"ok\"}}"
	if p, _ := parseCodex(out); p.SessionID != "t9" {
		t.Errorf("codex session = %q", p.SessionID)
	}
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// The first call keeps a new conversation; the next resumes it with the
// short prompt, only on the provider that kept it.
func TestExecuteKeepsAndResumesSessions(t *testing.T) {
	real := &fakeRunner{}
	r := newTestRouter(false, real, allInstalled)
	ctx := context.Background()

	resp, err := r.Execute(ctx, Request{Prompt: "full", KeepSession: true}, discard)
	if err != nil {
		t.Fatal(err)
	}
	first := real.calls[0]
	if !first.Session.Keep || !uuidRe.MatchString(first.Session.ID) || resp.SessionID != first.Session.ID || resp.Resumed {
		t.Fatalf("first call: %+v, resp %+v", first.Session, resp)
	}

	ref := &SessionRef{Provider: resp.Provider, ID: resp.SessionID}
	resp, err = r.Execute(ctx, Request{Prompt: "full", ResumePrompt: "short", KeepSession: true, Session: ref}, discard)
	if err != nil {
		t.Fatal(err)
	}
	if s := real.calls[1]; !s.Session.Resume || s.Session.ID != ref.ID || s.Prompt != "short" || !resp.Resumed {
		t.Errorf("resume: %+v prompt %q resumed %v", s.Session, s.Prompt, resp.Resumed)
	}

	// Another provider's conversation cannot be resumed here.
	_, _ = r.Execute(ctx, Request{Prompt: "full", ResumePrompt: "short", KeepSession: true, Session: &SessionRef{Provider: Codex, ID: "t1"}}, discard)
	if s := real.calls[2]; s.Session.Resume || s.Prompt != "full" {
		t.Errorf("foreign session resumed: %+v %q", s.Session, s.Prompt)
	}

	// Without KeepSession nothing is kept.
	_, _ = r.Execute(ctx, Request{Prompt: "p"}, discard)
	if s := real.calls[3]; s.Session != (Session{}) {
		t.Errorf("plain call: %+v", s.Session)
	}
}

// A conversation that cannot be resumed is started over once, with the
// whole prompt, on the same provider.
func TestExecuteStartsOverWhenResumeFails(t *testing.T) {
	real := &fakeRunner{results: map[string][]result{"claude": {{out: "No conversation found with session ID", err: errors.New("exit status 1")}}}}
	r := newTestRouter(false, real, allInstalled)
	resp, err := r.Execute(context.Background(), Request{Prompt: "full", ResumePrompt: "short", KeepSession: true,
		Session: &SessionRef{Provider: Claude, ID: "gone"}}, discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(real.calls) != 2 || real.calls[1].CLI.ID != Claude || real.calls[1].Session.Resume || real.calls[1].Prompt != "full" || resp.Resumed {
		t.Errorf("calls = %+v", real.calls)
	}
}
