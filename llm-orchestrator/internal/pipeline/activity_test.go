package pipeline

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"llm-orchestrator/internal/provider"
	"llm-orchestrator/internal/quality"
)

func activityTest(t *testing.T) (*Orchestrator, *atomic.Int32) {
	t.Helper()
	o, _ := newVerifierTest(t, &fakeExecutor{}, func(int) quality.Result { return quality.Result{Passed: true} })
	var notified atomic.Int32
	o.onChange = func() { notified.Add(1) }
	o.mu.Lock()
	o.run.Stories = []StoryRun{{ID: "US-1", Steps: []Step{{ID: "backend", Status: StepRunning}}}}
	// A journal owner with a dirty channel: activity must not mark it.
	o.journalDirty, o.isJournalOwner = make(chan struct{}, 1), true
	o.mu.Unlock()
	return o, &notified
}

// What the agent does shows on its step while it runs, newest last, redacted
// and bounded; the journal is not written for it.
func TestActivityShowsOnTheRunningStep(t *testing.T) {
	o, _ := activityTest(t)
	on := o.onActivity(stepRef{story: 0, id: "backend"})
	on(provider.Event{Kind: provider.EventRun, Target: "curl -H 'Authorization: Bearer sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789' x"})
	for i := range maxActivity + 5 {
		on(provider.Event{Kind: provider.EventRead, Target: "f" + string(rune('a'+i)) + ".go"})
	}
	on(provider.Event{Kind: provider.EventEdit, Target: strings.Repeat("d/", 200) + "y.go"})
	on(provider.Event{Kind: provider.EventText}) // nothing to show

	o.mu.RLock()
	act := o.run.Stories[0].Steps[0].Activity
	o.mu.RUnlock()
	if len(act) != maxActivity {
		t.Fatalf("activity kept %d, want %d", len(act), maxActivity)
	}
	if last := act[len(act)-1].Text; !strings.HasPrefix(last, "Editando d/") || len([]rune(last)) > maxActivityText {
		t.Errorf("last = %q", last)
	}
	if act[0].Text == "" || strings.Contains(act[0].Text, "Bearer sk-") {
		t.Errorf("oldest kept = %q", act[0].Text)
	}
	if len(o.journalDirty) != 0 {
		t.Error("activity must not save the journal")
	}
}

func TestActivityRedactsSecrets(t *testing.T) {
	got := activityText(provider.Event{Kind: provider.EventRun, Target: "export TOKEN=ghp_abcdefghijklmnopqrstuvwxyz0123456789AB && go test"})
	if strings.Contains(got, "ghp_abcdef") || !strings.HasPrefix(got, "Rodando ") {
		t.Errorf("got %q", got)
	}
}

// A burst of actions updates the screen once now and once after the pause,
// so the last action shows without a refresh per action.
func TestActivityThrottlesUpdates(t *testing.T) {
	o, notified := activityTest(t)
	on := o.onActivity(stepRef{story: 0, id: "backend"})
	for range 50 {
		on(provider.Event{Kind: provider.EventRead, Target: "a.go"})
	}
	if n := notified.Load(); n != 1 {
		t.Errorf("burst notified %d times, want 1 at once", n)
	}
	deadline := time.Now().Add(2 * time.Second)
	for notified.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := notified.Load(); n != 2 {
		t.Errorf("notified %d times, want a trailing update", n)
	}
}

// A finished step shows its output, not the actions that led to it; a step
// that is not running takes no activity.
func TestActivityEndsWithTheStep(t *testing.T) {
	o, _ := activityTest(t)
	ref := stepRef{story: 0, id: "backend"}
	o.onActivity(ref)(provider.Event{Kind: provider.EventRead, Target: "a.go"})
	o.recordDone(ref, &provider.Response{Output: "ok"}, time.Second)
	o.onActivity(ref)(provider.Event{Kind: provider.EventRead, Target: "b.go"})
	o.mu.RLock()
	defer o.mu.RUnlock()
	if act := o.run.Stories[0].Steps[0].Activity; len(act) != 0 {
		t.Errorf("activity after done = %+v", act)
	}
}
