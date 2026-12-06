package pipeline

import (
	"fmt"
	"slices"
	"strings"

	"llm-orchestrator/internal/provider"
)

// A story's sequential stages (Passo 0, spec, architect, implementer and its
// fixes) share one agent conversation: each call resumes where the last one
// stopped, with the files it read still in context and the prompt cache warm,
// and sends only what the conversation does not hold yet. Reviews, gates,
// lenses, candidates and parallel fronts always start clean, so a reviewer
// never inherits the author's reasoning. The router resumes only on the
// provider that kept the conversation; any other starts over with the whole
// prompt.

// chainStage reports whether a stage joins the story's conversation.
func chainStage(s Stage) bool { return s.Assessor || s.Specifier || s.Planner || s.Implementer }

// sessionSeen lists the steps whose output the story's conversation holds.
func (o *Orchestrator) sessionSeen(si int) []string {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return slices.Clone(o.run.Stories[si].SessionSeen)
}

// withSession makes req keep the story's conversation, resuming it with
// resumePrompt when there is one.
func (o *Orchestrator) withSession(ss *session, st *storyState, req *provider.Request, resumePrompt string) {
	if !ss.policy.SessionsOn() {
		return
	}
	req.KeepSession = true
	o.mu.RLock()
	kept := o.run.Stories[st.si].Session
	o.mu.RUnlock()
	if kept != nil {
		ref := *kept
		req.Session, req.ResumePrompt = &ref, resumePrompt
	}
}

// keepSession records the conversation a call kept and the step it added.
// A call that started over (another provider, a lost conversation) holds
// only its own step.
func (o *Orchestrator) keepSession(st *storyState, stepID string, resp *provider.Response) {
	if resp == nil || resp.SessionID == "" {
		return
	}
	o.updateStory(st.si, func(r *StoryRun) {
		seen := slices.Clone(r.SessionSeen)
		if !resp.Resumed {
			seen = nil
		}
		r.Session = &provider.SessionRef{Provider: resp.Provider, ID: resp.SessionID}
		r.SessionSeen = append(seen, stepID)
	})
}

// resumeHeader opens every resumed prompt.
const resumeHeader = "Continuação da mesma US: o contexto, a US e as etapas anteriores desta conversa continuam valendo; " +
	"não releia arquivo que não mudou.\n\n"

// buildResumePrompt is buildPrompt for a stage that resumes the story's
// conversation: no shared context, only the earlier outputs the
// conversation has not seen, then the task.
func buildResumePrompt(stage Stage, sc storyContext, previous []Step, seen []string) string {
	var b strings.Builder
	b.WriteString(resumeHeader)
	previous = slices.DeleteFunc(stageInputs(stage, previous), func(s Step) bool { return slices.Contains(seen, s.ID) })
	if len(previous) > 0 {
		b.WriteString("## Etapas anteriores (fora desta conversa)\n\n")
		for _, s := range previous {
			fmt.Fprintf(&b, "### %s (%s)\n\n%s\n\n", s.Title, s.Role, sc.clipStep(s))
		}
	}
	writeChanged(&b, sc.Changed)
	b.WriteString(sc.Evidence)
	writeSkillsFor(&b, stage.Skills, sc)
	b.WriteString("## Sua tarefa\n\n")
	b.WriteString(stage.Task)
	b.WriteString(stageInstructions(stage))
	return b.String()
}

// buildFixResumePrompt is buildFixPrompt for the implementer that resumes
// its own conversation: the plan is left out when the conversation made it.
func buildFixResumePrompt(task string, gate Stage, sc storyContext, plan string, planSeen bool, report, brief string, issues []Issue, round int) string {
	var b strings.Builder
	b.WriteString(resumeHeader)
	if plan != "" && !planSeen {
		fmt.Fprintf(&b, "## Plano do arquiteto\n\n%s\n\n", clip(plan, maxArtifactBytes))
	}
	if report = strings.TrimSpace(stripJSONBlocks(report)); report != "" {
		fmt.Fprintf(&b, "## Relatório de %s (rodada %d)\n\n%s\n\n", gate.Title, round, clip(report, sc.artifactBytes()))
	}
	writeSkillsFor(&b, fixSkills, sc)
	b.WriteString(brief)
	b.WriteString("## Correções obrigatórias atribuídas a você\n\n")
	writeIssues(&b, issues)
	fmt.Fprintf(&b, "\nCausas: %s.\n\n## Sua tarefa\n\n%s", causeIDs(issues), task)
	b.WriteString(fixInstructions)
	return b.String()
}
