// The review stack: where stories approved with reservations or with an
// inconclusive validation go, so the ones after them are developed while a
// person reviews.

package pipeline

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"llm-orchestrator/internal/vcs"
)

// Stack is a run's review stack: one FazTudo branch per repository, started
// at the base, that receives every story from the first one approved with
// reservations on. The base itself receives nothing after the stack opens:
// a story built on a reserved one cannot enter the base before it.
type Stack struct {
	Branch string `json:"branch"`
	// Bases are the branches the run started from, which the stack stands
	// in for.
	Bases map[string]string `json:"bases"`
	// Stories are the stories in the stack, in the order they entered.
	Stories []string `json:"stories,omitempty"`
}

// openStack creates the review stack at the bases, if the run has none yet,
// and makes it the session's base. Idempotent. It returns false when the
// run was failed.
func (o *Orchestrator) openStack(ctx context.Context, ss *session) bool {
	if ss.realBases != nil || ss.git == nil || ss.bases["."] == "" {
		return true
	}
	o.mu.RLock()
	stack := o.run.Stack
	id := o.run.ID
	o.mu.RUnlock()
	if stack == nil {
		name := vcs.BranchPrefix + "pilha-" + stackSuffix(id)
		if err := ss.git.CreateBranchesAt(ctx, name, ss.bases); err != nil {
			o.failRun(fmt.Errorf("criar a pilha de revisão %s: %w", name, err))
			return false
		}
		stack = &Stack{Branch: name, Bases: maps.Clone(ss.bases)}
		o.mu.Lock()
		o.run.Stack = stack
		o.mu.Unlock()
		o.notify()
		o.logf(LevelWarn, "Pilha de revisão %s aberta a partir de %s: recebe as US aprovadas com ressalvas ou com validação inconclusiva e as seguintes. "+
			"A base não recebe mais nada nesta execução; revise a pilha e faça o merge dela.", name, ss.bases["."])
	}
	o.useStack(ss, stack)
	return true
}

// useStack makes the stack's branches the session's base.
func (o *Orchestrator) useStack(ss *session, stack *Stack) {
	ss.realBases = maps.Clone(stack.Bases)
	bases := map[string]string{}
	for repo := range stack.Bases {
		bases[repo] = stack.Branch
	}
	ss.bases = bases
}

// stackSuffix names a stack after its run.
func stackSuffix(runID string) string {
	id := strings.ToLower(runID)
	id = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, id)
	if len(id) > 12 {
		id = id[len(id)-12:]
	}
	if id == "" {
		id = "revisao"
	}
	return id
}

// landed says where stories just merged ended up: in the base, or, with a
// review stack open, in the stack, which is recorded on it.
func (o *Orchestrator) landed(ss *session, stories []int) (Integration, string) {
	if ss.realBases == nil {
		return IntegrationIntegrated, ""
	}
	o.mu.Lock()
	branch := ""
	if o.run.Stack != nil {
		branch = o.run.Stack.Branch
		for _, si := range stories {
			if label := cmpOrString(o.run.Stories[si].ID, o.run.Stories[si].Title); !slices.Contains(o.run.Stack.Stories, label) {
				o.run.Stack.Stories = append(o.run.Stack.Stories, label)
			}
		}
	}
	o.mu.Unlock()
	return IntegrationStacked, "na pilha de revisão " + branch + ", aguardando revisão humana"
}

// resumeStack puts a resumed run back on its review stack: the session's
// base is the stack again and, unless a story continues on its own branch,
// the repositories are switched to it.
func (o *Orchestrator) resumeStack(ctx context.Context, ss *session, onStoryBranch bool) bool {
	o.mu.RLock()
	stack := o.run.Stack
	o.mu.RUnlock()
	if stack == nil || ss.git == nil {
		return true
	}
	o.useStack(ss, stack)
	if onStoryBranch {
		return true
	}
	if err := ss.git.SwitchBranches(ctx, ss.bases); err != nil {
		o.failRun(fmt.Errorf("voltar para a pilha de revisão %s: %w", stack.Branch, err))
		return false
	}
	return true
}

// leaveStack ends a run that opened a review stack: the repositories go back
// to the branches the run started from, and the log says what to review.
func (o *Orchestrator) leaveStack(ctx context.Context, ss *session) {
	if ss.realBases == nil || ss.git == nil {
		return
	}
	o.mu.RLock()
	stack := o.run.Stack
	o.mu.RUnlock()
	if stack == nil {
		return
	}
	if err := ss.git.SwitchBranches(ctx, ss.realBases); err != nil {
		o.logf(LevelWarn, "Não foi possível voltar para %s (%v); o repositório ficou na pilha de revisão %s.", ss.realBases["."], err, stack.Branch)
		return
	}
	o.logf(LevelWarn, "Pilha de revisão %s: %d US (%s) aguardam sua revisão. A base %s não foi alterada; depois de revisar, faça o merge: git merge %s.",
		stack.Branch, len(stack.Stories), strings.Join(stack.Stories, ", "), ss.realBases["."], stack.Branch)
}
