// The decision round: Passo 0 for every story before any is developed, so
// the user answers all the open product decisions at once.

package pipeline

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"llm-orchestrator/internal/provider"
	"llm-orchestrator/internal/quality"
)

// decisionRound runs the Passo 0 stage of every story on the code as it is,
// read-only, and stops the ones that leave product decisions open. Without
// it the questions come one story at a time, each stopping the stories that
// depend on it, with a new round of answers per stop. The stories with no
// question go on; when a story is developed its Passo 0 runs again, on the
// code the earlier stories left, and what it asks then is assumed, since
// the round already asked. It returns false when the run was stopped.
func (o *Orchestrator) decisionRound(ctx context.Context, ss *session, opts StartOptions) bool {
	at := slices.IndexFunc(o.stages, func(s Stage) bool { return s.Assessor })
	// With decisions assumed nothing would wait for an answer: no round.
	if !ss.policy.DecisionsFirst || ss.policy.AssumeDecisions() || len(opts.Stories) < 2 || at < 0 || ss.policy.StageDisabled(o.stages[at].ID) {
		return true
	}
	stage := o.stages[at]
	o.logf(LevelInfo, "Rodada de decisões: %s das %d US antes de desenvolver, para reunir as decisões de produto em aberto.", stage.Title, len(opts.Stories))
	var waiting []string
	questions := 0
	for si := range opts.Stories {
		if o.storyFinished(si) {
			continue
		}
		st := &storyState{
			si: si, started: quality.FileClock(ss.repo), sc: o.newStoryContext(si, opts, ss),
			plan: fullPlan(o.stages, "default"),
		}
		ref := stepRef{si, stage.ID}
		resp, ok := o.runStage(ctx, ref, provider.Request{
			Role:     stage.Role,
			System:   stage.System,
			Prompt:   buildPrompt(stage, o.stageContext(ss, st, stage), ss.report, o.stepsBefore(ref)),
			Tier:     stage.Tier,
			WorkDir:  ss.repo,
			ReadOnly: true,
		})
		if !ok {
			return false
		}
		r := readiness(parseAssessment(resp.Output), o.storyRun(si).Answers)
		o.updateStory(si, func(sr *StoryRun) { sr.DecisionRound = true })
		if len(r.Decisions) == 0 {
			// Passo 0 runs again when the story is developed.
			fresh := o.freshSteps()[at]
			o.updateStep(ref, func(s *Step) { *s = fresh })
			continue
		}
		o.updateStory(si, func(sr *StoryRun) { rr := r; sr.Readiness = &rr })
		o.waitForDecisions(st, ref, r.Decisions)
		o.closeStory(ss, st, len(opts.Stories))
		waiting = append(waiting, storyLabel(opts.Stories[si]))
		questions += len(r.Decisions)
	}
	if len(waiting) == 0 {
		o.logf(LevelInfo, "Rodada de decisões: nenhuma decisão de produto em aberto.")
		return true
	}
	o.logf(LevelWarn, "Rodada de decisões: %d pergunta(s) em %d US (%s). Responda todas de uma vez (faztudo decisions e faztudo answer --file); "+
		"as US que não dependem delas seguem agora.", questions, len(waiting), strings.Join(waiting, ", "))
	return true
}

// OpenDecisions lists the waiting stories with the decisions each leaves
// open, as a form to fill in and hand back to AnswerAll.
func (o *Orchestrator) OpenDecisions() []DecisionForm {
	o.mu.RLock()
	defer o.mu.RUnlock()
	var out []DecisionForm
	for si, st := range o.run.Stories {
		if st.Status != StepWaiting || st.Readiness == nil || len(st.Readiness.Decisions) == 0 {
			continue
		}
		f := DecisionForm{Story: si, ID: st.ID, Title: st.Title, Answers: make([]string, len(st.Readiness.Decisions))}
		for _, d := range st.Readiness.Decisions {
			f.Questions = append(f.Questions, DecisionQuestion{Question: d.Question, Options: d.Options, Impact: d.Impact})
		}
		out = append(out, f)
	}
	return out
}

// DecisionForm is one waiting story's open decisions and the place for its
// answers, one per question, in order.
type DecisionForm struct {
	Story     int                `json:"story"`
	ID        string             `json:"id,omitempty"`
	Title     string             `json:"title,omitempty"`
	Questions []DecisionQuestion `json:"questions,omitempty"`
	Answers   []string           `json:"answers"`
}

// DecisionQuestion is one open decision as shown to the user.
type DecisionQuestion struct {
	Question string   `json:"question"`
	Options  []string `json:"options,omitempty"`
	Impact   string   `json:"impact,omitempty"`
}

// String renders the form's questions for the console.
func (f DecisionForm) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "US %d: %s\n", f.Story, f.Title)
	for i, q := range f.Questions {
		fmt.Fprintf(&b, "  %d. %s\n", i+1, q.Question)
		if len(q.Options) > 0 {
			fmt.Fprintf(&b, "     opções: %s\n", strings.Join(q.Options, " | "))
		}
		if q.Impact != "" {
			fmt.Fprintf(&b, "     impacto: %s\n", q.Impact)
		}
	}
	return b.String()
}
