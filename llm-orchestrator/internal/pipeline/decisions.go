package pipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"llm-orchestrator/internal/workspace"
)

// ErrNotWaiting is returned when answering a story that waits on no decision.
var ErrNotWaiting = errors.New("a US não aguarda decisão de produto")

// maxAnswerLen bounds each answer.
const maxAnswerLen = 2000

// StoryAnswers are the user's answers to the decisions one story waits on.
type StoryAnswers struct {
	Story   int      `json:"story"`
	Answers []string `json:"answers"`
}

// AnswerDecisions records the user's answers to the product decisions story
// si waits on and develops it again from Passo 0; see AnswerAll.
func (o *Orchestrator) AnswerDecisions(si int, answers []string) error {
	return o.AnswerAll([]StoryAnswers{{Story: si, Answers: answers}})
}

// AnswerAll records the user's answers for one or more waiting stories at
// once and develops them again from Passo 0, each on a new branch: the
// artifacts that depended on the open questions are all made again. The
// story text is kept as written; the answers travel beside it. Stories
// skipped only because they depend on one of them run again too. Nothing is
// recorded unless every story given waits and every answer is valid.
func (o *Orchestrator) AnswerAll(all []StoryAnswers) error {
	o.mu.Lock()
	if o.busyLocked() {
		o.mu.Unlock()
		return ErrAlreadyRunning
	}
	if o.run.Kind == RunCleanup {
		o.mu.Unlock()
		return ErrCleanupNotResumable
	}
	if len(all) == 0 || len(o.last.Stories) != len(o.run.Stories) {
		o.mu.Unlock()
		return ErrNotWaiting
	}
	seen := map[int]bool{}
	for _, a := range all {
		si := a.Story
		if si < 0 || si >= len(o.run.Stories) || seen[si] ||
			o.run.Stories[si].Status != StepWaiting || o.run.Stories[si].Readiness == nil {
			o.mu.Unlock()
			return ErrNotWaiting
		}
		seen[si] = true
		open := o.run.Stories[si].Readiness.Decisions
		name := cmpOrString(o.run.Stories[si].ID, o.run.Stories[si].Title)
		if len(a.Answers) != len(open) {
			o.mu.Unlock()
			return fmt.Errorf("%s: responda as %d decisão(ões) em aberto", name, len(open))
		}
		for i, ans := range a.Answers {
			if ans = strings.TrimSpace(ans); ans == "" || len(ans) > maxAnswerLen {
				o.mu.Unlock()
				return fmt.Errorf("%s, resposta %d: informe de 1 a %d caracteres", name, i+1, maxAnswerLen)
			}
		}
	}
	unlock, err := workspace.LockRepository(o.ws.Path())
	if err != nil {
		o.mu.Unlock()
		return err
	}

	now := time.Now()
	var stale, titles []string
	first := all[0].Story
	for _, a := range all {
		story := &o.run.Stories[a.Story]
		for i, d := range story.Readiness.Decisions {
			d.Answer, d.AnsweredAt = strings.TrimSpace(a.Answers[i]), &now
			story.Answers = append(story.Answers, d)
		}
		// The waiting story's branch holds no work (Passo 0 stops before any
		// change); the story starts over on a new one, so the old is dropped.
		stale = append(stale, story.Branch)
		titles = append(titles, story.Title)
		o.resetStoryLocked(a.Story)
		if storyWave(o.run.Stories, a.Story) < storyWave(o.run.Stories, first) {
			first = a.Story
		}
	}
	for i := range o.run.Stories {
		if !seen[i] && skippedByDependency(o.run.Stories[i]) {
			stale = append(stale, o.run.Stories[i].Branch)
			o.resetStoryLocked(i)
		}
	}
	o.staleBranches = slices.DeleteFunc(stale, func(b string) bool { return b == "" })
	msg := fmt.Sprintf("Decisões de %s respondidas; a US recomeça do Passo 0.", titles[0])
	if len(titles) > 1 {
		msg = fmt.Sprintf("Decisões de %d US respondidas (%s); elas recomeçam do Passo 0.", len(titles), strings.Join(titles, ", "))
	}
	o.relaunchLocked(first, unlock, msg)
	return nil
}

// relaunchLocked runs the last run again from story si's wave, the stories
// already finished kept as they are. Caller holds o.mu and the repository
// lock, whose unlock runs when the run ends; o.mu is released here.
func (o *Orchestrator) relaunchLocked(si int, unlock func(), msg string) {
	o.run.Running = true
	o.run.Result = ""
	o.run.Validation = ""
	o.run.FinishedAt = nil
	o.run.Resume = nil
	o.run.Current = si
	o.isJournalOwner = true
	ctx, cancel := context.WithCancel(context.Background())
	o.cancel = cancel
	o.done = make(chan struct{})
	done := o.done
	opts := o.last
	customized := o.usePrompts()
	o.mu.Unlock()
	o.notify()
	o.logCustomPrompts(customized)
	o.logf(LevelInfo, "%s", msg)

	started := time.Now()
	go func() {
		defer close(done)
		defer unlock()
		defer cancel()
		defer o.sweepRun(o.ws.Path(), opts.DryRun)
		o.sweepRun(o.ws.Path(), opts.DryRun)
		o.retryExecute(ctx, opts, si, -1, started)
	}()
}

// resetStoryLocked puts a story back to its start, keeping only the user's
// answers. Caller holds o.mu.
func (o *Orchestrator) resetStoryLocked(i int) {
	r := &o.run.Stories[i]
	*r = StoryRun{
		ID: r.ID, Title: r.Title, Status: StepPending, Steps: o.freshSteps(),
		Wave: r.Wave, DependsOn: r.DependsOn, Answers: r.Answers, DecisionRound: r.DecisionRound,
		Usage: r.Usage, UsageAll: r.UsageAll, Runs: r.Runs,
		LastCause: r.LastCause, CauseStreak: r.CauseStreak, RerunWarning: r.RerunWarning,
	}
}
