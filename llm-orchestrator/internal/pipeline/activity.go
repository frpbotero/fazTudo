package pipeline

import (
	"sync"
	"time"

	"llm-orchestrator/internal/provider"
)

const (
	// maxActivity is how many recent actions a step keeps for the UI.
	maxActivity = 20
	// maxActivityText bounds one action's text: a command line, a path.
	maxActivityText = 160
	// activityEvery spaces the UI updates caused by activity; each one
	// serializes the whole snapshot.
	activityEvery = 500 * time.Millisecond
)

// Activity is one action an agent took while its step was running.
type Activity struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// activityThrottle coalesces the UI updates of agents' activity into at most
// one per activityEvery, with a trailing update so the last action shows.
type activityThrottle struct {
	mu      sync.Mutex
	last    time.Time
	pending bool
}

// onActivity returns the callback that records what the agent of ref does.
func (o *Orchestrator) onActivity(ref stepRef) func(provider.Event) {
	return func(ev provider.Event) {
		text := activityText(ev)
		if text == "" {
			return
		}
		o.mu.Lock()
		if step := o.stepLocked(ref); step != nil && step.Status == StepRunning {
			step.Activity = append(step.Activity, Activity{At: time.Now(), Text: text})
			if over := len(step.Activity) - maxActivity; over > 0 {
				step.Activity = append(step.Activity[:0:0], step.Activity[over:]...)
			}
		}
		o.mu.Unlock()
		o.notifyActivity()
	}
}

// notifyActivity updates the UI without saving the journal: activity is
// transient, and a save per action would multiply the disk writes.
func (o *Orchestrator) notifyActivity() {
	t := &o.activity
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.pending {
		return
	}
	wait := activityEvery - time.Since(t.last)
	if wait <= 0 {
		t.last = time.Now()
		o.notifyUI()
		return
	}
	t.pending = true
	time.AfterFunc(wait, func() {
		t.mu.Lock()
		t.pending, t.last = false, time.Now()
		t.mu.Unlock()
		o.notifyUI()
	})
}

func (o *Orchestrator) notifyUI() {
	if o.onChange != nil {
		o.onChange()
	}
}

// activityText says in Portuguese what the agent is doing, redacted and
// short: agents' commands may carry tokens.
func activityText(ev provider.Event) string {
	var s string
	switch ev.Kind {
	case provider.EventRead:
		s = "Lendo " + ev.Target
	case provider.EventEdit:
		s = "Editando " + ev.Target
	case provider.EventRun:
		s = "Rodando " + ev.Target
	case provider.EventSearch:
		s = "Buscando " + ev.Target
	case provider.EventTool:
		s = "Usando " + ev.Tool
	case provider.EventText:
		s = ev.Target
	}
	if ev.Target == "" && ev.Kind != provider.EventTool {
		return ""
	}
	return clipRunes(redactSecrets(s), maxActivityText-1)
}
