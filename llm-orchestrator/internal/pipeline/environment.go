// The environment the project commands need: brought up once per run and
// put back to clean before each story, by the commands the policy names.

package pipeline

import (
	"context"
	"fmt"
	"time"

	"llm-orchestrator/internal/quality"
)

// runEnv runs environment commands in order, stopping at the first that
// fails. It returns the failed result, or nil when all passed.
func (o *Orchestrator) runEnv(ctx context.Context, ss *session, commands []quality.Command) *quality.Result {
	timeout := time.Duration(ss.policy.CheckTimeoutS) * time.Second
	for _, c := range commands {
		o.logf(LevelInfo, "Ambiente: %s.", c.Name)
		r := o.runGated(ctx, ss, ss.repo, c, timeout)
		if ctx.Err() != nil || !r.Passed {
			return &r
		}
	}
	return nil
}

// envFailure describes an environment command that failed.
func envFailure(what string, r *quality.Result) error {
	why := "falhou"
	if r.TimedOut {
		why = "excedeu o tempo limite"
	}
	detail := clipText(tail(failureText(*r), 400), 300)
	return fmt.Errorf("%w: %s %q %s (%s). Corrija o comando ou o ambiente e retome", ErrEnvironmentDown, what, r.Name, why, detail)
}

// setupEnvironment brings up what the project commands need, once per run,
// before the first story. A failure ends the run at the start of story si,
// where it resumes. It returns false when the run was stopped.
func (o *Orchestrator) setupEnvironment(ctx context.Context, ss *session, si int) bool {
	if ss.dry || len(ss.policy.EnvSetup) == 0 {
		return true
	}
	if r := o.runEnv(ctx, ss, ss.policy.EnvSetup); r != nil {
		if ctx.Err() == nil {
			o.failStoryStart(si, envFailure("o preparo do ambiente", r))
		}
		return false
	}
	return true
}

// resetEnvironment puts the shared test state back to clean before story si
// is developed or judged, so nothing an earlier story left (a migration of
// a branch kept out of the base, say) counts against it.
func (o *Orchestrator) resetEnvironment(ctx context.Context, ss *session, si int) bool {
	if ss.dry || len(ss.policy.EnvReset) == 0 {
		return true
	}
	if r := o.runEnv(ctx, ss, ss.policy.EnvReset); r != nil {
		if ctx.Err() == nil {
			o.failStoryStart(si, envFailure("a limpeza do ambiente", r))
		}
		return false
	}
	return true
}

// firstUnfinished is the first story of the waves still to run, or -1.
func (o *Orchestrator) firstUnfinished(waves [][]int) int {
	for _, wave := range waves {
		for _, si := range wave {
			if !o.storyFinished(si) {
				return si
			}
		}
	}
	return -1
}
