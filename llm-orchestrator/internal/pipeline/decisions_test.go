package pipeline

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"llm-orchestrator/internal/provider"
	"llm-orchestrator/internal/workspace"
)

const openDecision = "Relatório.\n```json\n{\"decision\": \"block\", \"reason\": \"regra de frete indefinida\", " +
	"\"criteria\": [{\"criterion\": \"calcular frete\", \"status\": \"ambiguo\", \"evidence\": \"a US não diz a regra\"}], " +
	"\"pending_decisions\": [{\"question\": \"Frete grátis acima de qual valor?\", \"options\": [\"R$ 100\", \"R$ 200\"], \"impact\": \"regra do carrinho\"}]}\n```"

// newDecisionTest runs assessStages in simulation over threeStories; scout
// answers per story through scout(marker, call).
func newDecisionTest(t *testing.T, scout func(marker string, prompt string) string) (*Orchestrator, *fakeExecutor) {
	t.Helper()
	exec := &fakeExecutor{}
	exec.answer = func(req provider.Request) string {
		switch req.Role {
		case AnalysisStage.Role:
			return independentPair
		case "scout":
			return scout(storyMarker(req.Prompt), req.Prompt)
		}
		return ""
	}
	o, _ := newVerifierTest(t, exec, passing)
	o.baseStages = assessStages
	o.stages = o.baseStages
	return o, exec
}

func dry(opts StartOptions) StartOptions { opts.DryRun = true; return opts }

func TestOpenProductDecisionPausesOnlyTheStoryAndItsDependents(t *testing.T) {
	o, _ := newDecisionTest(t, func(m, _ string) string {
		if m == "um" {
			return openDecision
		}
		return decision(DecisionImplement)
	})
	_ = o.Start(dry(StartOptions{Stories: threeStories, Source: "Markdown"}))
	run := waitDone(t, o)

	one, two, three := run.Stories[0], run.Stories[1], run.Stories[2]
	if one.Status != StepWaiting || one.Readiness == nil || len(one.Readiness.Decisions) != 1 || one.Readiness.Criteria[0].Status != CriterionAmbiguous {
		t.Fatalf("US-1 = %s %+v", one.Status, one.Readiness)
	}
	if two.Status != StepDone {
		t.Errorf("US-2 is independent and goes on: %s", two.Status)
	}
	if three.Status != StepSkipped || !strings.Contains(three.IntegrationNote, "aguarda decisão") {
		t.Errorf("US-3 depends on US-1: %s %q", three.Status, three.IntegrationNote)
	}
	if run.Result != ResultSucceeded || !strings.Contains(run.Logs[len(run.Logs)-1].Message, "Aguardando decisão de produto em: US-1") {
		t.Errorf("result %s, last log %q", run.Result, run.Logs[len(run.Logs)-1].Message)
	}
}

func TestAnsweringResumesTheStoryFromPassoZeroWithTheAnswer(t *testing.T) {
	var asked atomic.Int32
	var lastPrompt atomic.Value
	o, exec := newDecisionTest(t, func(m, prompt string) string {
		if m != "um" {
			return decision(DecisionImplement)
		}
		lastPrompt.Store(prompt)
		if asked.Add(1) == 1 {
			return openDecision
		}
		// Asked again, the agent repeats the answered question: it is not reopened.
		return strings.Replace(openDecision, `"block"`, `"implement"`, 1)
	})
	_ = o.Start(dry(StartOptions{Stories: threeStories, Source: "Markdown"}))
	waitDone(t, o)
	feBefore := exec.count("fe")

	if err := o.AnswerDecisions(0, []string{"  "}); err == nil {
		t.Error("a blank answer must be rejected")
	}
	if err := o.AnswerDecisions(1, []string{"x"}); !errors.Is(err, ErrNotWaiting) {
		t.Errorf("US-2 waits on nothing: %v", err)
	}
	if err := o.AnswerDecisions(0, []string{"R$ 200"}); err != nil {
		t.Fatal(err)
	}
	run := waitDone(t, o)

	prompt, _ := lastPrompt.Load().(string)
	if !strings.Contains(prompt, "Decisões de produto respondidas") || !strings.Contains(prompt, "Frete grátis acima de qual valor? → R$ 200") {
		t.Errorf("the answer must reach the agents:\n%s", prompt)
	}
	if !strings.Contains(prompt, "<<um>>") {
		t.Error("the story text is kept as written")
	}
	one, three := run.Stories[0], run.Stories[2]
	if one.Status != StepDone || len(one.Answers) != 1 || one.Answers[0].AnsweredAt == nil || len(one.Readiness.Decisions) != 0 {
		t.Errorf("US-1 = %s, answers %+v, readiness %+v", one.Status, one.Answers, one.Readiness)
	}
	if three.Status != StepDone {
		t.Errorf("US-3 runs once its dependency is answered: %s", three.Status)
	}
	if got := exec.count("fe") - feBefore; got != 2 {
		t.Errorf("only US-1 and US-3 are developed again, fe calls = %d", got)
	}
	// The resumed run answered decisions; no stage had failed.
	if !hasLog(run, "Pipeline concluído após retomar a US com as decisões de produto respondidas") || hasLog(run, "refazer a etapa com falha") {
		t.Errorf("final message misnames the resume: %+v", run.Logs[len(run.Logs)-1])
	}
}

func TestReadinessNormalizesTheAgentsAnswer(t *testing.T) {
	a := Assessment{
		Decision: DecisionReuse,
		Criteria: []Criterion{{Text: "a", Status: "Existente", Evidence: "x.go:1"}, {Text: "b", Status: "talvez"}, {Text: " "}},
		Decisions: []PendingDecision{
			{Question: "Qual moeda?", Answer: "inventada pelo agente"},
			{Question: "frete  grátis acima de qual valor"},
		},
	}
	r := readiness(a, []PendingDecision{{Question: "Frete grátis acima de qual valor?", Answer: "R$ 200"}})
	if len(r.Criteria) != 2 || r.Criteria[1].Status != CriterionAmbiguous {
		t.Errorf("criteria = %+v", r.Criteria)
	}
	if r.Decision != DecisionExtend {
		t.Error("a reuse with an ambiguous criterion is not a reuse")
	}
	if len(r.Decisions) != 1 || r.Decisions[0].Question != "Qual moeda?" || r.Decisions[0].Answer != "" {
		t.Errorf("decisions = %+v", r.Decisions)
	}
}

func TestAnsweringDropsTheEmptyBranchOfTheWaitingStory(t *testing.T) {
	var asked atomic.Int32
	exec := &fakeExecutor{}
	exec.answer = func(req provider.Request) string {
		if req.Role == "scout" {
			if asked.Add(1) == 1 {
				return openDecision
			}
			return decision(DecisionImplement)
		}
		return ""
	}
	o, repo := newParallelStoryTest(t, exec)
	o.baseStages = assessStages
	o.stages = o.baseStages
	exec.onCall = func(provider.Request) {} // Passo 0 reads; it writes nothing
	_ = o.Start(StartOptions{Stories: threeStories[:1], Source: "Markdown"})
	first := waitDone(t, o).Stories[0]
	if first.Status != StepWaiting || first.Branch == "" {
		t.Fatalf("US-1 = %s on %q", first.Status, first.Branch)
	}
	if err := o.AnswerDecisions(0, []string{"R$ 200"}); err != nil {
		t.Fatal(err)
	}
	run := waitDone(t, o)
	again := run.Stories[0]
	if again.Branch == "" || again.Status != StepDone {
		t.Fatalf("the story must start over on a branch: %s on %q", again.Status, again.Branch)
	}
	// Only the branch of the new attempt is left (same name when it all runs
	// within one second: the old one was removed first).
	if got := strings.Fields(strings.ReplaceAll(gitOut(t, repo, "branch", "--list", "faztudo/*"), "*", "")); len(got) != 1 || got[0] != again.Branch {
		t.Errorf("faztudo branches = %v, want only %s", got, again.Branch)
	}
	if !hasLog(run, "Branch "+first.Branch+" removida") {
		t.Errorf("logs = %+v", run.Logs)
	}
}

// newDetail is what Passo 0 asked after a round was answered: a detail the
// code has a convention for, with its recommended option first.
const newDetail = "Relatório.\n```json\n{\"decision\": \"extend\", \"reason\": \"src/x.ts:10\", " +
	"\"pending_decisions\": [{\"question\": \"Qual o rótulo do campo?\", \"options\": [\"O.S. MAG\", \"Número da O.S.\"]}, {\"question\": \"Tamanho máximo?\"}]}\n```"

// Once the user answered a round, new questions do not stop the story
// again: Passo 0 adopts the recommended option of each, the agents see it
// marked as assumed, and the pending file asks the user to review it.
func TestQuestionsAfterAnAnsweredRoundAreAssumedNotAsked(t *testing.T) {
	var asked atomic.Int32
	o, exec := newDecisionTest(t, func(m, _ string) string {
		if m != "um" {
			return decision(DecisionImplement)
		}
		if asked.Add(1) == 1 {
			return openDecision
		}
		return newDetail
	})
	_ = o.Start(dry(StartOptions{Stories: threeStories, Source: "Markdown"}))
	waitDone(t, o)
	if err := o.AnswerDecisions(0, []string{"R$ 200"}); err != nil {
		t.Fatal(err)
	}
	run := waitDone(t, o)

	one := run.Stories[0]
	if one.Status != StepDone || len(one.Readiness.Decisions) != 0 {
		t.Fatalf("US-1 = %s, readiness %+v", one.Status, one.Readiness)
	}
	if len(one.Answers) != 3 || one.Answers[0].Assumed || !one.Answers[1].Assumed || one.Answers[1].Answer != "O.S. MAG" ||
		one.Answers[2].Answer != assumedDefault || one.Answers[2].AnsweredAt == nil {
		t.Fatalf("answers = %+v", one.Answers)
	}
	if !hasLog(run, "levantou 2 decisão(ões) depois das respostas; adotada a opção recomendada") {
		t.Errorf("no log of the assumed decisions: %+v", run.Logs)
	}
	exec.mu.Lock()
	var fePrompt string
	for i, r := range exec.roles {
		if r == "fe" && strings.Contains(exec.prompts[i], "<<um>>") {
			fePrompt = exec.prompts[i]
		}
	}
	exec.mu.Unlock()
	if !strings.Contains(fePrompt, "Qual o rótulo do campo? → O.S. MAG (assumida pelo Passo 0") ||
		!strings.Contains(fePrompt, "Frete grátis acima de qual valor? → R$ 200\n") {
		t.Errorf("the implementer must see both answers:\n%s", fePrompt)
	}
	if p := renderPendencies(run); !strings.Contains(p, "Decisões assumidas pelo Passo 0 (revise)") || !strings.Contains(p, "Tamanho máximo? → "+assumedDefault) {
		t.Errorf("pending file:\n%s", p)
	}
}

const secondDecision = "Relatório.\n```json\n{\"decision\": \"implement\", \"reason\": \"src/x.ts:10\", " +
	"\"pending_decisions\": [{\"question\": \"O checkout aceita boleto?\", \"options\": [\"Sim\", \"Não\"]}]}\n```"

// With decisions first, Passo 0 runs for every story before any is
// developed: the questions of all of them come at once, the stories with
// none go on, and one batch of answers resumes the rest.
func TestDecisionRoundGathersEveryStorysQuestionsAtOnce(t *testing.T) {
	answered := false
	o, exec := newDecisionTest(t, func(m, _ string) string {
		switch {
		case answered:
			return decision(DecisionImplement)
		case m == "um":
			return openDecision
		case m == "tres":
			return secondDecision
		}
		return decision(DecisionImplement)
	})
	policy := o.ws.Policy()
	policy.DecisionsFirst = true
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	_ = o.Start(dry(StartOptions{Stories: threeStories, Source: "Markdown"}))
	run := waitDone(t, o)

	one, two, three := run.Stories[0], run.Stories[1], run.Stories[2]
	if one.Status != StepWaiting || three.Status != StepWaiting || two.Status != StepDone {
		t.Fatalf("statuses = %s, %s, %s", one.Status, two.Status, three.Status)
	}
	if !one.DecisionRound || !two.DecisionRound || !three.DecisionRound {
		t.Error("every story went through the round")
	}
	// US-3 depends on US-1: without the round its question would only come
	// after US-1 was answered and delivered.
	if three.Readiness == nil || len(three.Readiness.Decisions) != 1 {
		t.Fatalf("US-3 readiness = %+v", three.Readiness)
	}
	if !hasLog(run, "Rodada de decisões: 2 pergunta(s) em 2 US (US-1, US-3)") {
		t.Errorf("logs = %+v", run.Logs)
	}
	if exec.count("fe") != 1 {
		t.Errorf("only US-2 is developed while the others wait: %d implementer call(s)", exec.count("fe"))
	}
	forms := o.OpenDecisions()
	if len(forms) != 2 || forms[0].Story != 0 || forms[1].Story != 2 || len(forms[1].Answers) != 1 ||
		forms[1].Questions[0].Question != "O checkout aceita boleto?" || !strings.Contains(forms[0].String(), "Frete grátis acima de qual valor?") {
		t.Fatalf("forms = %+v", forms)
	}

	if err := o.AnswerAll([]StoryAnswers{{Story: 0, Answers: []string{"R$ 200"}}, {Story: 2, Answers: []string{""}}}); err == nil {
		t.Fatal("a blank answer rejects the whole batch")
	}
	if len(o.Snapshot().Stories[0].Answers) != 0 {
		t.Fatal("nothing is recorded when the batch is invalid")
	}
	if err := o.AnswerAll([]StoryAnswers{{Story: 0, Answers: []string{"R$ 200"}}, {Story: 1, Answers: []string{"x"}}}); !errors.Is(err, ErrNotWaiting) {
		t.Fatalf("US-2 waits on nothing: %v", err)
	}
	answered = true
	if err := o.AnswerAll([]StoryAnswers{{Story: 2, Answers: []string{"Não"}}, {Story: 0, Answers: []string{"R$ 200"}}}); err != nil {
		t.Fatal(err)
	}
	run = waitDone(t, o)
	for i, st := range run.Stories {
		if st.Status != StepDone {
			t.Errorf("US-%d = %s after the answers", i+1, st.Status)
		}
	}
	if run.Stories[2].Answers[0].Answer != "Não" || !run.Stories[2].DecisionRound {
		t.Errorf("US-3 answers = %+v", run.Stories[2].Answers)
	}
	if !hasLog(run, "Decisões de 2 US respondidas") || len(o.OpenDecisions()) != 0 {
		t.Errorf("logs = %+v", run.Logs)
	}
}

// A story the round asked about and that raises a question only when it is
// developed does not stop: the round already asked.
func TestQuestionRaisedAfterTheRoundIsAssumed(t *testing.T) {
	var calls atomic.Int32
	o, _ := newDecisionTest(t, func(m, _ string) string {
		if m == "um" && calls.Add(1) > 1 {
			return newDetail // only at development
		}
		return decision(DecisionImplement)
	})
	policy := o.ws.Policy()
	policy.DecisionsFirst = true
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	_ = o.Start(dry(StartOptions{Stories: threeStories, Source: "Markdown"}))
	run := waitDone(t, o)
	one := run.Stories[0]
	if one.Status != StepDone || len(one.Answers) != 2 || !one.Answers[0].Assumed {
		t.Fatalf("US-1 = %s, answers %+v", one.Status, one.Answers)
	}
	if !hasLog(run, "Rodada de decisões: nenhuma decisão de produto em aberto") {
		t.Errorf("logs = %+v", run.Logs)
	}
}

// With decisions assumed, Passo 0 never stops a story: it adopts each open
// decision's recommended option, the story and the ones depending on it are
// developed in the same run, and the pending file lists what was assumed.
func TestAssumedDecisionsNeverStopTheRun(t *testing.T) {
	o, exec := newDecisionTest(t, func(m, _ string) string {
		if m == "um" {
			return openDecision
		}
		return decision(DecisionImplement)
	})
	policy := o.ws.Policy()
	policy.Decisions = workspace.DecisionsAssume
	policy.DecisionsFirst = true // no round: nothing would wait for it
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	_ = o.Start(dry(StartOptions{Stories: threeStories, Source: "Markdown"}))
	run := waitDone(t, o)
	for i, st := range run.Stories {
		if st.Status != StepDone {
			t.Errorf("US-%d = %s; nothing may wait", i+1, st.Status)
		}
	}
	one := run.Stories[0]
	if len(one.Answers) != 1 || !one.Answers[0].Assumed || one.Answers[0].Answer != "R$ 100" {
		t.Fatalf("US-1 answers = %+v", one.Answers)
	}
	if exec.count("fe") != 3 || hasLog(run, "Rodada de decisões") {
		t.Errorf("implementer ran %d time(s); round logged: %v", exec.count("fe"), hasLog(run, "Rodada de decisões"))
	}
	if !hasLog(run, "em aberto (a política não para para perguntar)") || len(o.OpenDecisions()) != 0 {
		t.Errorf("logs = %+v", run.Logs)
	}
	if p := renderPendencies(run); !strings.Contains(p, "Frete grátis acima de qual valor? → R$ 100") {
		t.Errorf("pending file:\n%s", p)
	}

	bad := o.ws.Policy()
	bad.Decisions = "talvez"
	if _, err := o.ws.SetPolicy(bad); err == nil {
		t.Error("an unknown decisions mode must be refused")
	}
}

// With the review stack on, a story whose product decision Passo 0 assumed
// does not enter the base before a person sees it: it goes to the stack.
func TestAssumedDecisionGoesToTheReviewStack(t *testing.T) {
	o, repo, exec := newReviewedTest(t, func() bool { return true })
	o.baseStages = append([]Stage{{ID: "context", Title: "Passo 0", Role: "scout", Assessor: true}}, reviewedStages...)
	o.stages = o.baseStages
	exec.answer = func(req provider.Request) string {
		if req.Role == "scout" {
			return openDecision
		}
		return ""
	}
	policy := o.ws.Policy()
	policy.Decisions = workspace.DecisionsAssume
	policy.Reservations = workspace.ReservationsStack
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	base := initRepo(t, repo)
	_ = o.Start(StartOptions{Stories: threeStories[:1], Source: "Markdown"})
	run := waitDone(t, o)
	st := run.Stories[0]
	if st.Validation != ValidationReserved || st.Integration != IntegrationStacked || run.Stack == nil {
		t.Fatalf("validation %s, integration %s (%s)", st.Validation, st.Integration, st.IntegrationNote)
	}
	if baseHas(t, repo, base, "um.txt") || !baseHas(t, repo, run.Stack.Branch, "um.txt") {
		t.Error("the story must be in the stack, not in the base")
	}
}
