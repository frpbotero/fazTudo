//go:build unix

package provider

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestExecRunnerKillsStuckAgent(t *testing.T) {
	// The shell keeps a child holding stdout, like an agent that left a dev
	// server running in the foreground.
	cli := CLI{Binary: "sh", Args: func(Invocation) []string { return []string{"-c", "sleep 30 & wait"} }}
	start := time.Now()
	_, err := ExecRunner{Timeout: 200 * time.Millisecond}.Run(context.Background(), Invocation{CLI: cli, WorkDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "tempo limite") {
		t.Fatalf("err = %v, want timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("stuck agent took %s to be killed", elapsed)
	}
}

func TestExecRunnerPipesPromptAndExplainsExternalKill(t *testing.T) {
	cli := CLI{Binary: "sh", Args: func(Invocation) []string { return []string{"-c", "cat; kill -TERM $$"} },
		Stdin: func(inv Invocation) string { return inv.Prompt }}
	out, err := ExecRunner{}.Run(context.Background(), Invocation{CLI: cli, Prompt: "ng serve --port 4310", WorkDir: t.TempDir()})
	if !strings.Contains(out, "ng serve --port 4310") {
		t.Errorf("stdin not piped, out = %q", out)
	}
	if err == nil || !strings.Contains(err.Error(), "sinal externo") {
		t.Errorf("err = %v, want external-signal note", err)
	}
}

func TestExecRunnerStreamsEventsWhileRunning(t *testing.T) {
	// The first event must arrive while the process is still sleeping.
	script := `echo '{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"a.go"}}]}}'; sleep 1; echo '{"type":"result","result":"ok"}'`
	cli := CLI{Binary: "sh", Args: func(Invocation) []string { return []string{"-c", script} },
		Parse: parseClaude, Stream: claudeStream}
	got := make(chan time.Duration, 1)
	start := time.Now()
	inv := Invocation{CLI: cli, WorkDir: t.TempDir(), OnEvent: func(e Event) {
		if e.Target == "a.go" {
			got <- time.Since(start)
		}
	}}
	out, err := ExecRunner{}.Run(context.Background(), inv)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-got:
		if d > 800*time.Millisecond {
			t.Errorf("event arrived after %s, want before the process ended", d)
		}
	default:
		t.Fatal("no event")
	}
	if p, ok := parseClaude(out); !ok || p.Text != "ok" {
		t.Errorf("out = %q", out)
	}
}
