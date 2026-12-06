package pipeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"llm-orchestrator/internal/provider"
	"llm-orchestrator/internal/quality"
)

// Every agent call moves the counters on screen at once: the run's, the
// story's in this run, and the story's across runs.
func TestEveryCallUpdatesTheCountersAndNotifies(t *testing.T) {
	exec := &fakeExecutor{usage: &provider.Usage{InputTokens: 1000, CachedTokens: 800, OutputTokens: 50, CostUSD: 0.01}}
	o, _ := newVerifierTest(t, exec, func(int) quality.Result { return quality.Result{Passed: true} })
	var notified atomic.Int32
	o.onChange = func() { notified.Add(1) }
	before := notified.Load()
	o.mu.Lock()
	o.run.Stories = []StoryRun{{ID: "US-1"}}
	o.mu.Unlock()
	o.account(0, &provider.Response{Usage: exec.usage, Model: "m"}, o.ws.Policy())
	if notified.Load() == before {
		t.Error("an agent call must notify the dashboard")
	}
	run := o.Snapshot()
	if run.Usage == nil || run.Usage.Tokens() != 1050 || run.Stories[0].Usage.Tokens() != 1050 || run.Stories[0].UsageAll.Tokens() != 1050 {
		t.Fatalf("usage = %+v / %+v / %+v", run.Usage, run.Stories[0].Usage, run.Stories[0].UsageAll)
	}
	o.account(-1, &provider.Response{Usage: exec.usage, Model: "m"}, o.ws.Policy())
	if run = o.Snapshot(); run.Usage.Tokens() != 2100 || run.Stories[0].Usage.Tokens() != 1050 || run.PrepUsage.Tokens() != 1050 {
		t.Errorf("a run-level call counts for the run and the preparation only: %+v / %+v", run.Usage, run.PrepUsage)
	}
}

// A story that ran before on the same repository starts with what it spent
// then: the counter across runs is the token log's, plus this run's calls.
func TestStoryCounterAddsWhatEarlierRunsSpent(t *testing.T) {
	exec := &fakeExecutor{usage: &provider.Usage{InputTokens: 100, CachedTokens: 60, OutputTokens: 10, CostUSD: 0.5}}
	o, repo := newVerifierTest(t, exec, func(int) quality.Result { return quality.Result{Passed: true} })
	log := filepath.Join(t.TempDir(), "tokens.jsonl")
	var lines []string
	for _, r := range []UsageRecord{
		{Run: "r1", Repo: repo, Story: "US-7", Reported: true, Usage: provider.Usage{InputTokens: 1000, CachedTokens: 900, OutputTokens: 100, CostUSD: 1}},
		{Run: "r1", Repo: repo, Story: "US-7", Reported: true, Usage: provider.Usage{InputTokens: 2000, OutputTokens: 200, CostUSD: 2}},
		{Run: "r2", Repo: repo, Story: "US-7", Reported: false},
		{Run: "r2", Repo: repo, Story: "US-8", Reported: true, Usage: provider.Usage{InputTokens: 9}},
		{Run: "r3", Repo: "/outro", Story: "US-7", Reported: true, Usage: provider.Usage{InputTokens: 9}},
		{Run: "r3", Repo: repo, Task: "discovery", Reported: true, Usage: provider.Usage{InputTokens: 9}},
	} {
		b, _ := json.Marshal(r)
		lines = append(lines, string(b))
	}
	if err := os.WriteFile(log, []byte(strings.Join(lines, "\n")+"\nnão é json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.SetUsageLog(log)

	_ = o.Start(realStory("Carrinho"))
	run := waitDone(t, o)
	st := run.Stories[0]
	calls := st.Usage.Calls
	if calls == 0 || st.Runs != 3 {
		t.Fatalf("calls %d, runs %d", calls, st.Runs)
	}
	all := st.UsageAll
	if all.Calls != 3+calls || all.Unreported != 1 || all.InputTokens != 3000+int64(100*calls) || all.OutputTokens != 300+int64(10*calls) {
		t.Errorf("usage across runs = %+v (this run: %d call(s))", all, calls)
	}
	if got := all.CostObservedUSD; got < 3+0.5*float64(calls)-1e-9 || got > 3+0.5*float64(calls)+1e-9 {
		t.Errorf("cost across runs = %v", got)
	}

	// A simulation does not read the token log: nothing earlier counts.
	opts := realStory("Carrinho")
	opts.DryRun = true
	_ = o.Start(opts)
	if st := waitDone(t, o).Stories[0]; st.Runs != 1 || (st.UsageAll != nil && st.UsageAll.Calls != st.Usage.Calls) {
		t.Errorf("simulation: all %+v, this run %+v, runs %d", st.UsageAll, st.Usage, st.Runs)
	}
}

// A story started over keeps what it spent before: the answers to its
// decisions, or a resume, never zero the counter across runs.
func TestStartingAStoryOverKeepsItsCounter(t *testing.T) {
	o, _ := newVerifierTest(t, &fakeExecutor{}, func(int) quality.Result { return quality.Result{Passed: true} })
	o.run.Stories = []StoryRun{{ID: "US-1", Title: "US-1", UsageAll: &RunUsage{Calls: 7}, Runs: 2, Usage: &RunUsage{Calls: 3}}}
	o.resetStoryLocked(0)
	st := o.run.Stories[0]
	if st.UsageAll == nil || st.UsageAll.Calls != 7 || st.Runs != 2 || st.Usage == nil || st.Usage.Calls != 3 {
		t.Errorf("after reset: all %+v, runs %d, this attempt %+v", st.UsageAll, st.Runs, st.Usage)
	}
}
