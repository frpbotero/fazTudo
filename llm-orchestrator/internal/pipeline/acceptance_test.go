package pipeline

import (
	"strings"
	"testing"

	"llm-orchestrator/internal/provider"
	"llm-orchestrator/internal/quality"
)

func TestRedactRemovesSensitiveData(t *testing.T) {
	in := `login maria@loja.com senha=hunter2 Authorization: Bearer abc.def-ghi CPF 123.456.789-09 cartão 4111 1111 1111 1111 token "xyz"`
	out := redact(in)
	for _, leak := range []string{"maria@loja.com", "hunter2", "abc.def-ghi", "123.456.789-09", "4111 1111 1111 1111", "xyz"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q survived: %s", leak, out)
		}
	}
	if !strings.Contains(out, "login") || !strings.Contains(out, "cartão") {
		t.Errorf("ordinary words were removed: %s", out)
	}
}

func TestScenarioIsHeldToTheExecutedEvidence(t *testing.T) {
	traces := []quality.Trace{
		{Requirement: quality.Requirement{ID: "UT-CART-01"}, Status: quality.TraceProven,
			Cases: []quality.CaseRef{{Name: "UT-CART-01", Status: quality.CasePassed, Attachments: []string{"shot.png"}}}},
		{Requirement: quality.Requirement{ID: "UT-CART-02"}, Status: quality.TraceFailed},
		{Requirement: quality.Requirement{ID: "UT-CART-03"}, Status: quality.TraceExitOnly},
	}
	cases := []struct {
		in     ScenarioResult
		status string
	}{
		{ScenarioResult{Criterion: "c", Method: "unitário", Status: "aceito", Tests: []string{"UT-CART-01"}}, ScenarioAccepted},
		{ScenarioResult{Criterion: "c", Method: "unitário", Status: "aceito", Tests: []string{"UT-CART-02"}}, ScenarioRejected},
		{ScenarioResult{Criterion: "c", Method: "unitário", Status: "aceito", Tests: []string{"UT-CART-03"}}, ScenarioNoEvidence},
		{ScenarioResult{Criterion: "c", Method: "e2e", Status: "aceito"}, ScenarioNoEvidence},
		{ScenarioResult{Criterion: "c", Method: "inspeção", Status: "aceito", Evidence: "src/cart.ts:42 trata o vazio"}, ScenarioAccepted},
		{ScenarioResult{Criterion: "c", Method: "inspeção", Status: "aceito", Evidence: "parece certo"}, ScenarioNoEvidence},
		{ScenarioResult{Criterion: "c", Status: "talvez"}, ScenarioNoEvidence},
		{ScenarioResult{Criterion: "c", Status: "recusado"}, ScenarioRejected},
	}
	for i, c := range cases {
		got := checkScenario(c.in, traces)
		if got.Status != c.status {
			t.Errorf("%d: %+v = %s (%s), want %s", i, c.in, got.Status, got.Note, c.status)
		}
	}
	if got := checkScenario(cases[0].in, traces); len(got.Artifacts) != 1 {
		t.Errorf("artifacts of the proven case = %v", got.Artifacts)
	}
	if got := checkScenario(cases[4].in, traces); got.Responsible == "" {
		t.Error("an inspection needs someone who vouches for it")
	}
}

var acceptanceStages = []Stage{
	{ID: "spec", Title: "Spec", Role: "spec", Specifier: true},
	{ID: "frontend", Title: "Front", Role: "fe", Implementer: true},
	{ID: "checks", Title: "Checks", Role: "gate", Verifier: true},
	{ID: "acceptance", Title: "QA", Role: "qa", Gate: true, Acceptor: true, ReadOnly: true},
	{ID: "docs", Title: "Docs", Role: "doc"},
}

// newAcceptanceTest has UT-CART-01 proven by a reported case.
func newAcceptanceTest(t *testing.T, qa string) (*Orchestrator, *fakeExecutor, string) {
	t.Helper()
	exec := &fakeExecutor{outputs: map[string][]string{"qa": {qa}}}
	o, repo := newVerifierTest(t, exec, func(int) quality.Result {
		return reported(quality.Case{Name: "TestCart/UT-CART-01", Status: quality.CasePassed})
	})
	o.baseStages = acceptanceStages
	o.stages = o.baseStages
	exec.onCall = func(req provider.Request) {
		if req.Role == "fe" {
			writeFile(t, repo, "tests/cart.test.mjs", "test('UT-CART-01', () => {})\n")
		}
	}
	return o, exec, repo
}

const cartDoc = "Carrinho\n\n## Plano de testes\n| ID | Caso |\n|---|---|\n| UT-CART-01 | adiciona item |\n"

func TestAcceptedScenarioWithAProvenCasePasses(t *testing.T) {
	o, exec, _ := newAcceptanceTest(t, fence(`{"status":"approved","issues":[],"scenarios":[
		{"criterion":"adiciona item","scenario":"dado carrinho vazio","method":"unitário","status":"aceito","tests":["UT-CART-01"],"evidence":"caso passou; cliente ana@x.com"}]}`))
	_ = o.Start(realStory(cartDoc))
	run := waitDone(t, o)
	st := run.Stories[0]
	if st.Validation != ValidationPassed || len(st.Acceptance) != 1 || st.Acceptance[0].Status != ScenarioAccepted {
		t.Fatalf("validation %s, acceptance %+v, logs %+v", st.Validation, st.Acceptance, run.Logs)
	}
	if strings.Contains(st.Acceptance[0].Evidence, "ana@x.com") {
		t.Errorf("evidence kept an e-mail: %q", st.Acceptance[0].Evidence)
	}
	prompt := lastPromptOf(exec, "qa")
	for _, want := range []string{"Evidência executada", "UT-CART-01", quality.TraceProven, "\"scenarios\""} {
		if !strings.Contains(prompt, want) {
			t.Errorf("QA prompt lacks %q", want)
		}
	}
}

func TestApprovalWithoutEvidenceIsInconclusive(t *testing.T) {
	o, _, _ := newAcceptanceTest(t, fence(`{"status":"approved","issues":[],"scenarios":[
		{"criterion":"adiciona item","method":"e2e","status":"aceito","evidence":"a implementação adiciona"}]}`))
	_ = o.Start(realStory(cartDoc))
	run := waitDone(t, o)
	st := run.Stories[0]
	if st.Validation != ValidationInconclusive || st.Status != StepWarning {
		t.Fatalf("validation %s, status %s, acceptance %+v", st.Validation, st.Status, st.Acceptance)
	}
	if st.Acceptance[0].Status != ScenarioNoEvidence {
		t.Errorf("scenario = %+v", st.Acceptance[0])
	}
}

func TestRejectedScenarioGoesBackToTheImplementer(t *testing.T) {
	o, exec, _ := newAcceptanceTest(t, fence(`{"status":"approved","issues":[],"scenarios":[
		{"criterion":"remove item","scenario":"carrinho com 1 item","method":"unitário","status":"recusado","evidence":"não há remoção"}]}`))
	_ = o.Start(realStory(cartDoc))
	run := waitDone(t, o)
	st := run.Stories[0]
	qa := st.Steps[stepIndex(st.Steps, "acceptance")]
	if len(qa.Issues) != 1 || !strings.Contains(qa.Issues[0].Description, "remove item") {
		t.Fatalf("an approval with a rejected scenario must request changes: %+v", qa.Issues)
	}
	if exec.count("fe") < 2 {
		t.Errorf("the implementer was not asked to fix it: %d call(s)", exec.count("fe"))
	}
}

func TestCodeChangedAfterAcceptanceInvalidatesIt(t *testing.T) {
	o, exec, repo := newAcceptanceTest(t, fence(`{"status":"approved","issues":[],"scenarios":[
		{"criterion":"adiciona item","method":"unitário","status":"aceito","tests":["UT-CART-01"]}]}`))
	fe := exec.onCall
	exec.onCall = func(req provider.Request) {
		fe(req)
		if req.Role == "doc" { // a later stage that touches code
			writeFile(t, repo, "src/cart.js", "export const x = 2\n")
		}
	}
	_ = o.Start(realStory(cartDoc))
	run := waitDone(t, o)
	st := run.Stories[0]
	if st.Acceptance[0].Status != ScenarioInvalidated || st.Validation != ValidationInconclusive {
		t.Fatalf("acceptance %+v, validation %s", st.Acceptance, st.Validation)
	}
}

func TestPlannedScenarioQALeftOutHasNoEvidence(t *testing.T) {
	o, exec, _ := newAcceptanceTest(t, fence(`{"status":"approved","issues":[],"scenarios":[
		{"criterion":"adiciona item","method":"unitário","status":"aceito","tests":["UT-CART-01"]}]}`))
	o.baseStages = append([]Stage{{ID: "arch", Title: "Arq", Role: "arch", Planner: true}}, acceptanceStages...)
	o.stages = o.baseStages
	exec.outputs["arch"] = []string{fence(`{"agents":["frontend"],"acceptance":[
		{"criterion":"adiciona item","scenario":"dado carrinho vazio","method":"unitário"},
		{"criterion":"recusa quantidade zero","scenario":"quantidade 0","method":"unitário","negative":true}]}`)}
	_ = o.Start(realStory(cartDoc))
	run := waitDone(t, o)
	st := run.Stories[0]
	if len(st.Acceptance) != 2 || st.Acceptance[1].Status != ScenarioNoEvidence || !st.Acceptance[1].Negative {
		t.Fatalf("acceptance = %+v", st.Acceptance)
	}
	if st.Validation != ValidationInconclusive {
		t.Errorf("validation = %s", st.Validation)
	}
}

func TestRedactRemovesOnlyCardShapedNumbers(t *testing.T) {
	for _, card := range []string{"4111 1111 1111 1111", "4111-1111-1111-1111", "4111111111111111", "3782 822463 10005"} {
		if out := redact("cartão " + card); strings.Contains(out, card) {
			t.Errorf("%q survived: %s", card, out)
		}
	}
	// Branch names, run IDs and timestamps carry long digit runs that are not
	// cards, even when the digits happen to pass the Luhn check.
	for _, keep := range []string{"faztudo/us-1-20261127-071408", "20261127T071345-b9c3ee27", "pedido 4111 1111 1111 1112", "1-2026-1127-0714-08"} {
		if out := redact(keep); out != keep {
			t.Errorf("%q became %q", keep, out)
		}
	}
}

func TestScenarioMayCiteTheExecutedCaseByName(t *testing.T) {
	traces := []quality.Trace{{Requirement: quality.Requirement{ID: "UT-TASK-01"}, Status: quality.TraceProven, Cases: []quality.CaseRef{
		{Name: "TestRemove/UT-TASK-01_removes_middle", Status: quality.CasePassed},
		{Name: "TestRemove/UT-TASK-01_bad_input", Status: quality.CaseFailed},
	}}}
	cited := func(name string) ScenarioResult {
		return checkScenario(ScenarioResult{Criterion: "c", Method: "teste unitário", Status: "aceito", Tests: []string{name}}, traces)
	}
	if got := cited("TestRemove/UT-TASK-01_removes_middle").Status; got != ScenarioAccepted {
		t.Errorf("a passed case cited by name = %s", got)
	}
	if got := cited("TestRemove/UT-TASK-01_bad_input").Status; got != ScenarioRejected {
		t.Errorf("a failed case cited by name = %s", got)
	}
	if got := cited("TestRemove/other").Status; got != ScenarioNoEvidence {
		t.Errorf("an unknown case = %s", got)
	}
}

func TestNumberedCriterionMatchesThePlannedScenario(t *testing.T) {
	if !sameCriterionText("1. Remove tira a tarefa", "Remove tira a tarefa") || !sameCriterionText("2) Remove", "remove") {
		t.Error("the numbering QA adds must not hide the planned scenario")
	}
	if sameCriterionText("10 tarefas no máximo", "tarefas no máximo") {
		t.Error("a number that is part of the criterion must stay")
	}
}

// archWithTwoScenarios plans one positive and one negative scenario.
func archWithTwoScenarios(o *Orchestrator, exec *fakeExecutor) {
	o.baseStages = append([]Stage{{ID: "arch", Title: "Arq", Role: "arch", Planner: true}}, acceptanceStages...)
	o.stages = o.baseStages
	exec.outputs["arch"] = []string{fence(`{"agents":["frontend"],"acceptance":[
		{"id":"X-9","criterion":"adiciona item","scenario":"dado carrinho vazio","method":"unitário"},
		{"criterion":"recusa quantidade zero","scenario":"quantidade 0","method":"unitário","negative":true}]}`)}
}

func TestPlannedScenariosGetTheirIDsFromTheOrchestrator(t *testing.T) {
	plan, ok := parsePlan(fence(`{"agents":["frontend"],"acceptance":[
		{"id":"X-9","criterion":"a","scenario":"s1"},{"criterion":"b","scenario":""},{"criterion":"c","scenario":"s3"}]}`), acceptanceStages)
	if !ok || len(plan.Acceptance) != 2 || plan.Acceptance[0].ID != "AC-1" || plan.Acceptance[1].ID != "AC-2" {
		t.Fatalf("acceptance = %+v", plan.Acceptance)
	}
}

func TestQAAnswerMatchesThePlannedScenarioByID(t *testing.T) {
	// QA rewrote both criteria; the IDs still tie them to the plan.
	o, exec, _ := newAcceptanceTest(t, fence(`{"status":"approved","issues":[],"scenarios":[
		{"id":"AC-1","criterion":"1. Adicionar um item ao carrinho vazio","method":"unitário","status":"aceito","tests":["UT-CART-01"]},
		{"id":"ac-2","criterion":"Quantidade zero é recusada","method":"unitário","negative":true,"status":"aceito","tests":["UT-CART-01"]},
		{"id":"AC-7","criterion":"cenário que o QA inventou","method":"inspeção","status":"aceito","evidence":"src/cart.ts:10"}]}`))
	archWithTwoScenarios(o, exec)
	_ = o.Start(realStory(cartDoc))
	run := waitDone(t, o)
	st := run.Stories[0]
	if len(st.Acceptance) != 3 || st.Validation != ValidationPassed {
		t.Fatalf("validation %s, acceptance %+v", st.Validation, st.Acceptance)
	}
	if st.Acceptance[0].ID != "AC-1" || st.Acceptance[1].ID != "AC-2" {
		t.Errorf("ids = %q, %q", st.Acceptance[0].ID, st.Acceptance[1].ID)
	}
	if extra := st.Acceptance[2]; !extra.Extra || extra.ID != "" || !strings.Contains(extra.Note, "fora do plano") {
		t.Errorf("a scenario outside the plan must say so: %+v", extra)
	}
	if exec.count("qa") != 1 {
		t.Errorf("QA was asked %d times; every planned scenario was answered", exec.count("qa"))
	}
	if p := exec.promptsFor("qa"); len(p) == 0 || !strings.Contains(p[0], "AC-2") {
		t.Error("the QA prompt must list the planned scenarios with their IDs")
	}
}

// QA's own scenarios, outside the plan, are advisory: once 12 of 12 planned
// scenarios were accepted and 5 extra ones without evidence held the story
// inconclusive.
func TestExtraScenarioWithoutEvidenceDoesNotHoldTheAcceptance(t *testing.T) {
	o, exec, _ := newAcceptanceTest(t, fence(`{"status":"approved","issues":[],"scenarios":[
		{"id":"AC-1","criterion":"adiciona item","method":"unitário","status":"aceito","tests":["UT-CART-01"]},
		{"id":"AC-2","criterion":"recusa quantidade zero","method":"unitário","negative":true,"status":"aceito","tests":["UT-CART-01"]},
		{"criterion":"remove item","method":"e2e","status":"sem evidência"},
		{"id":"AC-9","criterion":"esvazia o carrinho","method":"e2e","status":"aceito","evidence":"a implementação esvazia"}]}`))
	archWithTwoScenarios(o, exec)
	_ = o.Start(realStory(cartDoc))
	run := waitDone(t, o)
	st := run.Stories[0]
	if st.Validation != ValidationPassed || len(st.Acceptance) != 4 {
		t.Fatalf("validation %s, acceptance %+v", st.Validation, st.Acceptance)
	}
	for _, extra := range st.Acceptance[2:] {
		if !extra.Extra || extra.Status != ScenarioNoEvidence || !strings.Contains(extra.Note, "informativo") {
			t.Errorf("an extra scenario stays listed, with its status, as advisory: %+v", extra)
		}
	}
}

func TestPlannedScenarioWithoutEvidenceStillHoldsTheAcceptance(t *testing.T) {
	o, exec, _ := newAcceptanceTest(t, fence(`{"status":"approved","issues":[],"scenarios":[
		{"id":"AC-1","criterion":"adiciona item","method":"unitário","status":"aceito","tests":["UT-CART-01"]},
		{"id":"AC-2","criterion":"recusa quantidade zero","method":"e2e","negative":true,"status":"aceito","evidence":"a implementação recusa"},
		{"criterion":"remove item","method":"inspeção","status":"aceito","evidence":"src/cart.ts:12"}]}`))
	archWithTwoScenarios(o, exec)
	_ = o.Start(realStory(cartDoc))
	run := waitDone(t, o)
	st := run.Stories[0]
	if st.Validation != ValidationInconclusive || st.Acceptance[1].Status != ScenarioNoEvidence || st.Acceptance[1].Extra {
		t.Fatalf("validation %s, acceptance %+v", st.Validation, st.Acceptance)
	}
}

func TestRejectedExtraScenarioStillRequestsChanges(t *testing.T) {
	o, exec, _ := newAcceptanceTest(t, fence(`{"status":"approved","issues":[],"scenarios":[
		{"id":"AC-1","criterion":"adiciona item","method":"unitário","status":"aceito","tests":["UT-CART-01"]},
		{"id":"AC-2","criterion":"recusa quantidade zero","method":"unitário","negative":true,"status":"aceito","tests":["UT-CART-01"]},
		{"criterion":"remove item","scenario":"carrinho com 1 item","method":"unitário","status":"recusado","evidence":"não há remoção"}]}`))
	archWithTwoScenarios(o, exec)
	_ = o.Start(realStory(cartDoc))
	run := waitDone(t, o)
	st := run.Stories[0]
	qa := st.Steps[stepIndex(st.Steps, "acceptance")]
	if len(qa.Issues) != 1 || !strings.Contains(qa.Issues[0].Description, "remove item") {
		t.Fatalf("a rejected extra scenario must request changes: %+v", qa.Issues)
	}
	if exec.count("fe") < 2 {
		t.Errorf("the implementer was not asked to fix it: %d call(s)", exec.count("fe"))
	}
}

// Without planned scenarios QA's are the whole acceptance, judged against
// the Passo 0 criteria: none of them is extra, whatever ID QA gave it.
func TestWithoutAPlanEveryScenarioDecides(t *testing.T) {
	results, _ := judgePlanned(nil, []ScenarioResult{
		{ID: "AC-1", Criterion: "adiciona item", Method: "e2e", Status: "aceito"},
		{Criterion: "remove item", Method: "e2e", Status: "aceito"},
	}, nil, nil)
	for _, r := range results {
		if r.Extra || !r.decides() || r.ID != "" {
			t.Errorf("scenario = %+v", r)
		}
	}
}

func TestQAIsAskedOnlyForTheScenariosItLeftOut(t *testing.T) {
	o, exec, _ := newAcceptanceTest(t, fence(`{"status":"approved","issues":[],"scenarios":[
		{"id":"AC-1","criterion":"adiciona item","method":"unitário","status":"aceito","tests":["UT-CART-01"]}]}`))
	exec.outputs["qa"] = append(exec.outputs["qa"], fence(`{"scenarios":[
		{"id":"AC-2","criterion":"recusa quantidade zero","method":"unitário","negative":true,"status":"aceito","tests":["UT-CART-01"]}]}`))
	archWithTwoScenarios(o, exec)
	_ = o.Start(realStory(cartDoc))
	run := waitDone(t, o)
	st := run.Stories[0]
	if st.Validation != ValidationPassed || len(st.Acceptance) != 2 || st.Acceptance[1].Status != ScenarioAccepted {
		t.Fatalf("validation %s, acceptance %+v", st.Validation, st.Acceptance)
	}
	var recovery provider.Request
	for _, r := range exec.reqs {
		if r.Role == "qa" {
			recovery = r
		}
	}
	if !recovery.ReadOnly || !strings.Contains(recovery.Prompt, "AC-2") || strings.Contains(recovery.Prompt, "AC-1:") {
		t.Errorf("the second QA call must be read-only and ask only for AC-2:\n%s", recovery.Prompt)
	}
	if step(st.Steps, "acceptance-cenarios-1") == nil {
		t.Errorf("the recovery is a step of its own: %+v", st.Steps)
	}
}

func TestQASeesWhichCommandsRanAndHowTheyEnded(t *testing.T) {
	run := StoryRun{Steps: []Step{{ID: "checks", Checks: []quality.Result{
		{Name: "go", Command: "go test -json ./...", Passed: true, DurationMS: 800},
		{Name: "lint", Command: "go vet ./...", Passed: false, ExitCode: 1, DurationMS: 120},
	}}}}
	// The migration commands ran in their own stage, before the last
	// verification: QA sees them apart.
	run.Steps = append([]Step{{ID: "migrations", Checks: []quality.Result{
		{Name: "migrations: aplicar", Command: "npm run migration:run", Passed: true},
		{Name: "migrations: reverter", Command: "npm run migration:revert", Passed: false, ExitCode: 1},
	}}}, run.Steps...)
	got := executedEvidence(run)
	for _, want := range []string{"Comandos do projeto na última verificação", "`go vet ./...` (lint): falhou (código 1)", "`go test -json ./...` (go): passou",
		"Comandos de migration (banco descartável)", "`npm run migration:run` (migrations: aplicar): passou", "`npm run migration:revert` (migrations: reverter): falhou (código 1)"} {
		if !strings.Contains(got, want) {
			t.Errorf("evidence lacks %q:\n%s", want, got)
		}
	}
}

func TestScenarioProvenByAProjectCommand(t *testing.T) {
	checks := []quality.Result{
		{Name: "go", Command: "go test -json ./...", Passed: true},
		{Name: "lint", Command: "go vet ./...", Passed: false, ExitCode: 1},
	}
	judge := func(s ScenarioResult) ScenarioResult { return checkScenarioWith(s, nil, checks) }
	if got := judge(ScenarioResult{Criterion: "c", Method: "comando", Status: "aceito", Commands: []string{"go test -json ./..."}}); got.Status != ScenarioAccepted || got.Responsible == "" {
		t.Errorf("a passed command proves it: %+v", got)
	}
	// QA wrote "inspeção" but cited the commands: the commands decide.
	if got := judge(ScenarioResult{Criterion: "c", Method: "inspeção", Status: "aceito", Commands: []string{"`go`", "lint"}}); got.Status != ScenarioRejected {
		t.Errorf("a failed command rejects it: %+v", got)
	}
	if got := judge(ScenarioResult{Criterion: "c", Method: "comando", Status: "aceito", Commands: []string{"npm test"}}); got.Status != ScenarioNoEvidence {
		t.Errorf("a command that never ran proves nothing: %+v", got)
	}
	if got := judge(ScenarioResult{Criterion: "c", Method: "comando", Status: "aceito"}); got.Status != ScenarioNoEvidence {
		t.Errorf("a command scenario must cite one: %+v", got)
	}
}

// QA cited a proven case and, loosely, the command that ran it: the case
// decides. Before, the loose command matched none and the scenario lost
// its evidence.
func TestScenarioWithCasesIsJudgedByTheCasesNotTheCommand(t *testing.T) {
	traces := []quality.Trace{
		{Requirement: quality.Requirement{ID: "US101-WEB-01"}, Status: quality.TraceProven, Files: []string{"a.spec.ts"},
			Cases: []quality.CaseRef{{Name: "rotas › US101-WEB-01 a raiz leva ao login", Status: quality.CasePassed, Command: "web: test"}}},
		{Requirement: quality.Requirement{ID: "US101-WEB-02"}, Status: quality.TraceFailed, Files: []string{"a.spec.ts"},
			Cases: []quality.CaseRef{{Name: "rotas › US101-WEB-02 rota desconhecida", Status: quality.CaseFailed, Command: "web: test"}}},
	}
	checks := []quality.Result{{Name: "web: test", Command: "cd apps/web && npx ng test mag-web --watch=false --reporters=junit --output-file=x.xml", Passed: true}}
	loose := []string{"cd apps/web && npx ng test mag-web --watch=false"}

	got := checkScenarioWith(ScenarioResult{Criterion: "c", Method: "teste unitário", Status: "aceito", Tests: []string{"US101-WEB-01"}, Commands: loose}, traces, checks)
	if got.Status != ScenarioAccepted {
		t.Errorf("a proven case accepts it: %+v", got)
	}
	got = checkScenarioWith(ScenarioResult{Criterion: "c", Method: "teste unitário", Status: "aceito", Tests: []string{"US101-WEB-02"}, Commands: loose}, traces, checks)
	if got.Status == ScenarioAccepted {
		t.Errorf("a failed case cannot be accepted: %+v", got)
	}
}

// A fixer answers QA with a new test under a new ID, outside the
// specification. Once it runs and passes, QA must see it proven: the IDs the
// story's tests add since the baseline are traced too. An ID the tests had
// before the story is not.
func TestTestIDsTheStoryAddsReachQAAsProven(t *testing.T) {
	exec := &fakeExecutor{}
	reported := func() quality.Result {
		return quality.Result{Passed: true, Report: &quality.ReportOutcome{Format: quality.ReportJest, Status: quality.ReportRead, Passed: 2},
			Cases: []quality.Case{{Name: "Relatórios › UT-NOVO-01 preserva os itens", Status: quality.CasePassed}, {Name: "UT-VELHO-01 total", Status: quality.CasePassed}}}
	}
	o, repo := newVerifierTest(t, exec, func(int) quality.Result { return reported() })
	policy := o.ws.Policy()
	policy.SkipBaseline = false
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	writeOld(t, repo, "tests/velho.test.mjs", "test('UT-VELHO-01 total', () => {})\n")
	exec.onCall = func(req provider.Request) {
		if req.Role == "fe" {
			writeFile(t, repo, "src/itens.js", "export const itens = 1\n")
			// The report number the test writes has an ID's shape: it is data.
			writeFile(t, repo, "tests/novo.test.mjs", "test('UT-NOVO-01 preserva os itens', () => { salvar({numero: 'MAG-2026-01'}) })\n")
		}
	}
	_ = o.Start(realStory("Preservar os itens"))
	run := waitDone(t, o)

	var added *quality.Trace
	for i, tr := range run.Stories[0].Trace {
		switch tr.ID {
		case "UT-NOVO-01":
			added = &run.Stories[0].Trace[i]
		case "UT-VELHO-01":
			t.Errorf("an ID the tests had before the story was traced: %+v", tr)
		case "MAG-2026-01":
			t.Errorf("a value inside a test's body was traced as a test: %+v", tr)
		}
	}
	if added == nil || added.Description != addedTestDescription || !added.Proven() {
		t.Fatalf("trace = %+v", run.Stories[0].Trace)
	}
	if got := executedEvidence(run.Stories[0]); !strings.Contains(got, "UT-NOVO-01 (caso acrescentado durante a US): comprovado") {
		t.Errorf("QA does not see the new case proven:\n%s", got)
	}
}
