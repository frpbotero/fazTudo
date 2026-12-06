package pipeline

import (
	"fmt"
	"slices"
	"strings"

	"llm-orchestrator/internal/workspace"
)

// The fast path: a trivial, low-risk story Passo 0 expects to touch few files
// skips the specification, the architect and the extra gates, and runs the
// implementer, the executable verification and one consolidated review. The
// decision is the orchestrator's, from Passo 0's answer and the risk rules;
// the real diff undoes it when it grows past what was expected.

// maxFastFiles is the most files a fast-path story may touch.
const maxFastFiles = 3

const fastNote = "Via rápida (mudança trivial)"

// fastKeeps reports whether a stage runs on the fast path.
func fastKeeps(stage Stage, plan Plan) bool {
	switch {
	case stage.Assessor:
		return true
	case stage.Implementer:
		return plan.Includes(stage.ID)
	case stage.Verifier:
		return !stage.Conditional
	case stage.Gate:
		return len(stage.Lenses) > 0 // the code review
	}
	return false
}

// fastPathReason says why the story qualifies, or "" when it does not.
func fastPathReason(policy workspace.Policy, a Assessment, kind string, risk workspace.Risk) string {
	files := compactFiles(a.Files)
	switch {
	case !policy.FastPathOn(), kind != ChangeTrivial, len(files) == 0, len(files) > maxFastFiles,
		risk.Level != workspace.RiskLow, len(risk.Required) > 0, policy.StageDisabled("arch"):
		return ""
	}
	return fmt.Sprintf("mudança trivial em %d arquivo(s) (%s), risco baixo", len(files), strings.Join(files, ", "))
}

func compactFiles(files []string) []string {
	var out []string
	for _, f := range files {
		if f = strings.TrimSpace(f); f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// fastImplementer picks the implementer from Passo 0's areas, then the
// story's words; backend when nothing says otherwise.
func fastImplementer(stages []Stage, policy workspace.Policy, areas []string, story string) string {
	ok := func(id string) bool { return isImplementer(stages, id) && !policy.StageDisabled(id) }
	for _, a := range normalize(areas) {
		if ok(a) {
			return a
		}
	}
	text := strings.ToLower(story)
	words := func(id string) bool {
		return slices.ContainsFunc(heuristics[id], func(kw string) bool { return strings.Contains(text, kw) })
	}
	if words("frontend") && !words("backend") && ok("frontend") {
		return "frontend"
	}
	if ok("backend") {
		return "backend"
	}
	for _, s := range stages {
		if s.Implementer && ok(s.ID) {
			return s.ID
		}
	}
	return ""
}

// tryFastPath puts the story on the fast path when it qualifies.
func (o *Orchestrator) tryFastPath(ss *session, st *storyState, a Assessment, kind string) {
	reason := fastPathReason(ss.policy, a, kind, st.risk)
	if reason == "" || st.reused {
		return
	}
	impl := fastImplementer(o.stages, ss.policy, a.Areas, st.sc.Story.Title+"\n"+st.sc.Story.Content)
	if impl == "" {
		return
	}
	st.fast = true
	st.plan = Plan{Agents: []string{impl}, Source: "fast", Reason: "Via rápida: " + reason + "."}
	plan := st.plan
	o.mu.Lock()
	sr := &o.run.Stories[st.si]
	sr.Plan, sr.FastPath = &plan, true
	for _, stage := range o.stages {
		if fastKeeps(stage, plan) || st.requiredByRisk(stage.ID) {
			continue
		}
		if i := stepIndex(sr.Steps, stage.ID); i >= 0 && sr.Steps[i].Status == StepPending {
			sr.Steps[i].Status, sr.Steps[i].Note = StepOmitted, fastNote
		}
	}
	o.mu.Unlock()
	o.notify()
	o.logf(LevelInfo, "%s na via rápida: %s; sem especificação nem arquiteto, uma revisão só.", st.sc.Story.Title, reason)
}

// checkFastPath undoes the fast path when the real change is not what Passo
// 0 expected: more files, or a risk above low. The stages still ahead run as
// in the full flow; the ones already passed are not redone.
func (o *Orchestrator) checkFastPath(ss *session, st *storyState, changed []string) {
	if !st.fast {
		return
	}
	var why string
	switch {
	case len(changed) > maxFastFiles:
		why = fmt.Sprintf("o diff tocou %d arquivos (máximo %d)", len(changed), maxFastFiles)
	case st.risk.Level != workspace.RiskLow:
		why = "o risco subiu para " + st.risk.Level
	default:
		return
	}
	st.fast = false
	for _, id := range fullPlan(o.stages, "").Agents {
		if s, ok := o.lookupStage(id); ok && !s.Implementer && !st.plan.Includes(id) && !ss.policy.StageDisabled(id) {
			st.plan.Agents = append(st.plan.Agents, id)
		}
	}
	plan := st.plan
	o.mu.Lock()
	sr := &o.run.Stories[st.si]
	sr.Plan, sr.FastPath = &plan, false
	for i, stage := range o.stages {
		if i < st.stageAt || (stage.Implementer && !plan.Includes(stage.ID)) {
			continue
		}
		if j := stepIndex(sr.Steps, stage.ID); j >= 0 && sr.Steps[j].Status == StepOmitted && sr.Steps[j].Note == fastNote {
			sr.Steps[j].Status, sr.Steps[j].Note = StepPending, ""
		}
	}
	o.mu.Unlock()
	o.notify()
	o.logf(LevelWarn, "Via rápida desfeita em %s: %s; as etapas seguintes rodam como no fluxo completo.", st.sc.Story.Title, why)
}
