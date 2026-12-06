// Stage outputs: what Passo 0, the specification and the architect decide
// for the rest of the story.

package pipeline

import (
	"cmp"
	"fmt"
	"llm-orchestrator/internal/provider"
	"llm-orchestrator/internal/quality"
	"slices"
	"strings"
	"time"
)

// assumeDecisions adopts the recommended option of each decision, records
// it beside the user's answers and tells the user to review it.
func (o *Orchestrator) assumeDecisions(st *storyState, decisions []PendingDecision, why string) {
	adopted := assume(decisions, time.Now())
	o.updateStory(st.si, func(sr *StoryRun) { sr.Answers = append(sr.Answers, adopted...) })
	st.sc.Answers = append(st.sc.Answers, adopted...)
	var parts []string
	for _, d := range adopted {
		parts = append(parts, d.Question+" → "+d.Answer)
	}
	o.logf(LevelWarn, "Passo 0 de %s levantou %d decisão(ões) %s; adotada a opção recomendada de cada uma, para revisar na entrega: %s.",
		st.sc.Story.Title, len(adopted), why, strings.Join(parts, " · "))
}

// waitForDecisions stops the story on the product decisions it leaves open.
func (o *Orchestrator) waitForDecisions(st *storyState, ref stepRef, decisions []PendingDecision) {
	var questions []string
	for _, d := range decisions {
		questions = append(questions, d.Question)
	}
	n := len(decisions)
	o.updateStep(ref, func(s *Step) { s.Note = fmt.Sprintf("Aguardando %d decisão(ões) de produto", n) })
	o.skipRemaining(st.si, "Aguardando decisão de produto (Passo 0)")
	st.waiting = n
	o.logf(LevelWarn, "%s aguarda decisão de produto: %s. Responda para retomar; as US independentes seguem.",
		st.sc.Story.Title, strings.Join(questions, " · "))
}

// applyAssessment records the Passo 0 decision. It returns true when the
// story ends here: already implemented (reuse) or blocked.
func (o *Orchestrator) applyAssessment(ss *session, st *storyState, ref stepRef, resp *provider.Response) bool {
	a := parseAssessment(resp.Output)
	r := readiness(a, o.storyRun(st.si).Answers)
	kind, note := changeKind(a.Change, a.ChangeReason, st.sc.Story.Title+"\n"+st.sc.Story.Content)
	if note != "" {
		r.Notes = append(r.Notes, note)
	}
	o.setChange(st, kind, strings.TrimSpace(a.ChangeReason))
	o.updateStory(st.si, func(sr *StoryRun) { rr := r; sr.Readiness = &rr })
	for _, n := range r.Notes {
		o.logf(LevelWarn, "Passo 0 de %s: %s.", st.sc.Story.Title, n)
	}
	reason := cmp.Or(r.Reason, "sem motivo informado")
	run := o.storyRun(st.si)
	answered := run.DecisionRound || slices.ContainsFunc(run.Answers, func(d PendingDecision) bool { return !d.Assumed })
	if len(r.Decisions) > 0 && (answered || ss.policy.AssumeDecisions()) {
		// The policy never stops on a question; or the user already answered
		// a round, or the decision round already asked for this story: new
		// questions are details, and asking again would keep the story from
		// starting.
		why := "depois das respostas"
		if !answered {
			why = "em aberto (a política não para para perguntar)"
		}
		o.assumeDecisions(st, r.Decisions, why)
		if r.Decision == DecisionBlock && ss.policy.AssumeDecisions() {
			// The block came with the open questions it was waiting on: with
			// them assumed, the story is built, and the reviews still judge it.
			r.Decision = DecisionImplement
			r.Notes = append(r.Notes, "bloqueio do Passo 0 desfeito: vinha das decisões em aberto, agora assumidas")
			o.logf(LevelWarn, "Passo 0 de %s: bloqueio desfeito, pois vinha das decisões em aberto, agora assumidas.", st.sc.Story.Title)
		}
		r.Decisions = nil
		o.updateStory(st.si, func(sr *StoryRun) { rr := r; sr.Readiness = &rr })
	}
	if len(r.Decisions) > 0 {
		o.waitForDecisions(st, ref, r.Decisions)
		return true
	}
	switch r.Decision {
	case DecisionReuse:
		o.updateStep(ref, func(s *Step) { s.Note = "Já atendida: " + reason })
		// The claim is checked, not taken: the executable gates still run.
		o.skipRemainingExcept(st.si, "Já atendida pelo código existente (Passo 0)", o.isVerifierStep)
		st.reused = true
		o.logf(LevelSuccess, "%s já está implementada segundo o Passo 0; só os comandos do projeto vão conferir.", st.sc.Story.Title)
		return false
	case DecisionBlock:
		o.updateStep(ref, func(s *Step) { s.Note = "Bloqueada: " + reason })
		o.skipRemaining(st.si, "US bloqueada no Passo 0")
		st.blocked = reason
		return true
	}
	o.updateStep(ref, func(s *Step) { s.Note = "Decisão: " + decisionLabel(r.Decision) + "; " + changeLabel(kind) })
	o.logf(LevelInfo, "Passo 0: %s; %s.", decisionLabel(r.Decision), changeLabel(kind))
	o.tryFastPath(ss, st, a, kind)
	return false
}

func decisionLabel(d string) string {
	switch d {
	case DecisionExtend:
		return "estender (só o delta)"
	case DecisionRefactor:
		return "refatorar"
	}
	return "implementar"
}

// skipRemainingExcept marks the story's pending steps as skipped, but for
// those keep reports.
func (o *Orchestrator) skipRemainingExcept(si int, note string, keep func(Step) bool) {
	o.mu.Lock()
	for j := range o.run.Stories[si].Steps {
		if s := &o.run.Stories[si].Steps[j]; s.Status == StepPending && !keep(*s) {
			s.Status, s.Note = StepSkipped, note
		}
	}
	o.mu.Unlock()
	o.notify()
}

func (o *Orchestrator) isVerifierStep(s Step) bool {
	stage, ok := o.lookupStage(s.ID)
	return ok && stage.Verifier
}

// skipRemaining marks the story's pending steps as skipped.
func (o *Orchestrator) skipRemaining(si int, note string) {
	o.mu.Lock()
	for j := range o.run.Stories[si].Steps {
		if s := &o.run.Stories[si].Steps[j]; s.Status == StepPending {
			s.Status, s.Note = StepSkipped, note
		}
	}
	o.mu.Unlock()
	o.notify()
}

// testList is the spec stage's machine-readable list of required tests.
type testList struct {
	Tests []quality.Requirement `json:"tests"`
}

// applySpec adds the tests listed by the spec stage to the IDs found in the
// story document.
func (o *Orchestrator) applySpec(st *storyState, resp *provider.Response) {
	if listed, ok := lastJSON(resp.Output, func(l testList) bool { return l.Tests != nil }); ok {
		for i := range listed.Tests {
			listed.Tests[i].Kind = strings.ToLower(strings.TrimSpace(listed.Tests[i].Kind))
		}
		st.reqs = quality.MergeRequirements(st.reqs, listed.Tests)
	}
	if len(st.reqs) > 0 {
		o.logf(LevelInfo, "%d caso(s) de teste com ID serão rastreados até os arquivos de teste.", len(st.reqs))
	}
}

// applyPlan parses the planner output and marks unselected agents as omitted.
func (o *Orchestrator) applyPlan(si int, sc storyContext, resp *provider.Response) Plan {
	plan, ok := parsePlan(resp.Output, o.stages)
	switch {
	case ok:
	case resp.Simulated:
		plan = heuristicPlan(sc.Story.Content, o.stages)
	default:
		plan = fullPlan(o.stages, "fallback")
		o.logf(LevelWarn, "O arquiteto não retornou um plano em JSON; todos os agentes serão executados.")
	}

	policy := o.ws.Policy()
	plan.Agents = slices.DeleteFunc(plan.Agents, policy.StageDisabled)
	var names []string
	o.mu.Lock()
	st := &o.run.Stories[si]
	st.Plan = &plan
	for _, stage := range o.stages {
		if !stage.Selectable {
			continue
		}
		if plan.Includes(stage.ID) {
			names = append(names, stage.Title)
			continue
		}
		// A stage that already ran (a specialty before the plan) stays as it ended.
		if i := stepIndex(st.Steps, stage.ID); i >= 0 && !policy.StageDisabled(stage.ID) && st.Steps[i].Status == StepPending {
			st.Steps[i].Status = StepOmitted
			st.Steps[i].Note = "Não selecionado pelo arquiteto"
		}
	}
	o.mu.Unlock()
	o.notify()

	if len(names) == 0 {
		names = append(names, "nenhum agente opcional")
	}
	o.logf(LevelInfo, "Plano do arquiteto: %s.", strings.Join(names, ", "))
	for _, gap := range plan.Gaps {
		o.logf(LevelWarn, "Plano de %s: %s.", sc.Story.Title, gap)
	}
	return plan
}

// testKind is a required test's kind, from the spec or, when it gave none,
// from its ID's prefix (UT-, IT-, E2E-).
func testKind(r quality.Requirement) string {
	if r.Kind != "" {
		return r.Kind
	}
	id := strings.ToUpper(r.ID)
	switch {
	case strings.HasPrefix(id, "UT-"):
		return "unit"
	case strings.HasPrefix(id, "IT-"):
		return "integration"
	case strings.HasPrefix(id, "E2E-"):
		return "e2e"
	}
	return ""
}

// commandRunsKind reports whether some project command can run tests of the
// kind: unit tests need a test command short of a whole stack; integration
// tests may also live in the e2e suite.
func commandRunsKind(checks []quality.Command, kind string) bool {
	return slices.ContainsFunc(checks, func(c quality.Command) bool {
		switch l := quality.Layer(c); kind {
		case "unit":
			return l == 1 || l == 2
		case "integration":
			return l >= 1
		}
		return true
	})
}

// kindLabels name the kinds in the warnings.
var kindLabels = map[string]string{"unit": "unitários", "integration": "de integração"}

// warnUncoveredKinds says, right after the spec, which required tests no
// project command runs: their IDs could only end as "sem teste" or "só
// código de saída", and the person can still add the command.
func (o *Orchestrator) warnUncoveredKinds(ss *session, st *storyState) {
	ids := map[string][]string{}
	for _, r := range st.reqs {
		if k := testKind(r); kindLabels[k] != "" {
			ids[k] = append(ids[k], r.ID)
		}
	}
	for _, kind := range []string{"unit", "integration"} {
		if len(ids[kind]) == 0 || commandRunsKind(ss.checks, kind) {
			continue
		}
		o.logf(LevelWarn, "Nenhum comando do projeto roda testes %s: %d caso(s) da especificação (%s) ficarão sem evidência. Configure o comando em Portões de qualidade.",
			kindLabels[kind], len(ids[kind]), strings.Join(clipList(ids[kind], 4), ", "))
	}
}

// warnMigrationChecks says, as soon as the plan or the risk brings in the
// migration check, that the policy has no command for it.
func (o *Orchestrator) warnMigrationChecks(ss *session, st *storyState) {
	if st.warnedMigrations || len(ss.policy.MigrationChecks) > 0 || ss.dry {
		return
	}
	if !st.plan.Includes("migrations") && !st.requiredByRisk("migrations") {
		return
	}
	st.warnedMigrations = true
	o.logf(LevelWarn, "%s vai alterar migrations, mas a política não tem `migration_checks`: integridade, compatibilidade e recuperação não serão testadas. Configure em Portões de qualidade.", st.sc.Story.Title)
}
