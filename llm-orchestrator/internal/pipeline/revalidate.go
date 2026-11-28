// Revalidation: judging again the code a story already has, instead of
// developing the story again.

package pipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"llm-orchestrator/internal/workspace"
)

// ErrNotRevalidable is returned when the story has no finished work kept on
// a branch to judge again.
var ErrNotRevalidable = errors.New("a US não tem trabalho concluído fora da base para revalidar")

// revalidable tells why story r cannot be revalidated, or "".
func revalidable(r StoryRun, dry bool) string {
	switch {
	case dry:
		return "a execução foi uma simulação"
	case r.Status != StepWarning && r.Status != StepDone:
		return "a US não foi concluída"
	case r.Integration != IntegrationBlocked:
		return "a US não ficou fora da base"
	case r.Branch == "":
		return "a US não tem branch"
	}
	return ""
}

// Revalidate judges story si again on the code its branch already has: the
// implementation is kept, and the stages from the first executable
// verification on (commands, migrations, reviews, QA) run again, with their
// fix rounds. It is how a story rejected for a reason since removed (the
// environment, a missing command, a gate's mistake) gets approved without
// being developed a second time. Stories skipped only because they depended
// on it run afterwards.
func (o *Orchestrator) Revalidate(si int) error {
	o.mu.Lock()
	if o.busyLocked() {
		o.mu.Unlock()
		return ErrAlreadyRunning
	}
	if o.run.Kind == RunCleanup {
		o.mu.Unlock()
		return ErrCleanupNotResumable
	}
	if si < 0 || si >= len(o.run.Stories) || len(o.last.Stories) != len(o.run.Stories) {
		o.mu.Unlock()
		return ErrNotRevalidable
	}
	if why := revalidable(o.run.Stories[si], o.run.DryRun); why != "" {
		o.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrNotRevalidable, why)
	}
	stageAt := slices.IndexFunc(o.stages, func(s Stage) bool { return s.Verifier })
	if stageAt < 0 {
		o.mu.Unlock()
		return fmt.Errorf("%w: o fluxo não tem verificação executável", ErrNotRevalidable)
	}
	unlock, err := workspace.LockRepository(o.ws.Path())
	if err != nil {
		o.mu.Unlock()
		return err
	}
	o.run.ResumeChecks = nil
	// The causes and judgments of the rejected attempt would count against
	// the new one (a cause out of attempts is not sent to a fixer again).
	o.run.Stories[si].Causes = nil
	o.run.Stories[si].Acceptance = nil
	o.restartStoryLocked(si, stageAt, unlock, true, func(previous StoryRun) {
		o.logf(LevelInfo, "Revalidando %q na branch %s: a implementação é mantida; refazendo a partir de %s.",
			previous.Title, previous.Branch, o.stages[stageAt].Title)
	})
	return nil
}

// checkoutStory switches every repository to the story's branch. The files
// the story changed get the checkout's time, after the resume started, so
// they count as the story's changes again.
func (o *Orchestrator) checkoutStory(ctx context.Context, ss *session, si int) bool {
	if ss.git == nil {
		return true
	}
	branch := o.storyBranch(si)
	if branch == "" || ss.git.Branch(ctx) == branch {
		return true
	}
	// The repositories' clocks may be coarse: the checkout must postdate the
	// instant the resume started by more than their resolution.
	if wait := time.Until(o.storyStarted(si).Add(1100 * time.Millisecond)); wait > 0 {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
	}
	targets := map[string]string{}
	for repo := range ss.bases {
		targets[repo] = branch
	}
	if err := ss.git.SwitchBranches(ctx, targets); err != nil {
		o.failRun(fmt.Errorf("abrir a branch %s para revalidar: %w", branch, err))
		return false
	}
	return true
}

func (o *Orchestrator) storyStarted(si int) time.Time {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if t := o.run.Stories[si].StartedAt; t != nil {
		return *t
	}
	return time.Time{}
}
