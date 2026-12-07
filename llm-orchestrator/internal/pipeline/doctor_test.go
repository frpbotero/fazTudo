package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"llm-orchestrator/internal/quality"
	"llm-orchestrator/internal/shellenv"
	"llm-orchestrator/internal/workspace"
)

func findingTitled(d Diagnosis, part string) *DiagnosisFinding {
	for i, f := range d.Findings {
		if strings.Contains(f.Title, part) {
			return &d.Findings[i]
		}
	}
	return nil
}

// The diagnosis names, before any agent runs, each gap that made real
// stories fail for reasons that were not theirs.
func TestDiagnosisNamesTheGapsInTheConfiguration(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, repo, "api/src/database/migrations/001-inicial.ts", "export class Inicial {}\n")
	policy := workspace.DefaultPolicy()
	policy.Git = false
	policy.Reservations = workspace.ReservationsBlock // chosen: the doctor says what it costs
	checks := []quality.Command{
		{Name: "lint", Run: "npm run lint"},
		{Name: "api: test:e2e", Run: "cd api && npm run test:e2e"},
	}
	var d Diagnosis
	diagnoseConfig(&d, repo, policy, checks)
	for title, level := range map[string]string{
		"Nenhum comando roda testes unitários":           DiagnosisWarn,
		"api: test:e2e não grava relatório por caso":     DiagnosisWarn,
		"Há migrations e nenhum comando para verificá":   DiagnosisWarn,
		"Os testes usam serviços e o FazTudo não os pre": DiagnosisWarn,
		"O estado de teste não é limpo entre as US":      DiagnosisWarn,
		"Uma US reprovada só na revisão":                 DiagnosisWarn,
	} {
		if f := findingTitled(d, title); f == nil || f.Level != level || f.Fix == "" {
			t.Errorf("%q: finding = %+v", title, f)
		}
	}
	if f := findingTitled(d, "api: test:e2e não grava"); f == nil || !strings.Contains(f.Fix, "jest-json") {
		t.Errorf("the report hint must fit the runner: %+v", f)
	}
	if findingTitled(d, "lint não grava") != nil {
		t.Error("a linter has no cases to report")
	}
	if !d.Ready() {
		t.Error("warnings alone do not block")
	}

	// The same repository, configured: nothing left to say.
	policy.EnvSetup = []quality.Command{{Name: "subir", Run: "docker compose up -d"}}
	policy.EnvReset = []quality.Command{{Name: "limpar", Run: "make db-reset"}}
	policy.MigrationChecks = []quality.Command{{Name: "aplicar", Run: "npm run migration:run"}}
	policy.Reservations = "" // the default stacks
	checks = []quality.Command{
		{Name: "lint", Run: "npm run lint"},
		{Name: "api: test", Run: "cd api && npm test -- --json --outputFile=r.json", Report: &quality.ReportSpec{Format: quality.ReportJest, Path: "r.json"}},
		{Name: "api: test:e2e", Run: "cd api && npm run test:e2e", Report: &quality.ReportSpec{Format: quality.ReportJest, Path: "e.json"}},
	}
	d = Diagnosis{}
	diagnoseConfig(&d, repo, policy, checks)
	if len(d.Findings) != 0 {
		t.Errorf("a configured repository has no finding: %+v", d.Findings)
	}

	d = Diagnosis{}
	diagnoseConfig(&d, repo, policy, nil)
	if d.Ready() || findingTitled(d, "Nenhum comando de verificação") == nil {
		t.Errorf("no command at all blocks: %+v", d.Findings)
	}
}

// The checks auto_checks builds for known runners write a per-case report:
// the doctor warns only about the ones it could not classify.
func TestDiagnosisAcceptsTheReportsOfSuggestedChecks(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, repo, "api/package.json", `{"scripts":{"test":"jest"}}`)
	writeFile(t, repo, "web/package.json", `{"scripts":{"test":"mocha"}}`)
	policy := workspace.DefaultPolicy()
	policy.Git = false
	var d Diagnosis
	diagnoseConfig(&d, repo, policy, quality.Suggest(repo))
	if f := findingTitled(d, "api: test não grava relatório"); f != nil {
		t.Errorf("a Jest check with its report was flagged: %+v", f)
	}
	if findingTitled(d, "web: test não grava relatório") == nil {
		t.Errorf("an unclassified runner must still be flagged: %+v", d.Findings)
	}
}

// With run, the diagnosis executes the commands on the base and tells the
// environment's failures from the code's.
func TestDiagnosisRunsTheCommandsAndTellsEnvironmentFromCode(t *testing.T) {
	o, _ := newVerifierTest(t, &fakeExecutor{}, func(int) quality.Result { return quality.Result{Passed: true} })
	policy := o.ws.Policy()
	policy.EnvSetup = []quality.Command{{Name: "subir serviços", Run: "docker compose up -d"}}
	policy.Checks = []quality.Command{
		{Name: "unit", Run: "npm test", Report: &quality.ReportSpec{Format: quality.ReportJest, Path: "r.json"}},
		{Name: "api: test:e2e", Run: "npm run test:e2e"},
	}
	policy.MigrationChecks = []quality.Command{{Name: "aplicar", Run: "npm run migration:run"}}
	if _, err := o.ws.SetPolicy(policy); err != nil {
		t.Fatal(err)
	}
	results := map[string]quality.Result{
		"subir serviços": {Passed: true},
		"unit":           {Passed: true, Report: &quality.ReportOutcome{Format: quality.ReportJest, Path: "r.json", Status: quality.ReportMissing, Detail: "arquivo não encontrado"}},
		"api: test:e2e":  {ExitCode: 1, Output: missingDatabase},
		"aplicar":        {Passed: true},
	}
	var ran []string
	o.runCheck = func(_ context.Context, _ string, c quality.Command, _ time.Duration) quality.Result {
		ran = append(ran, c.Name)
		r := results[c.Name]
		r.Name, r.Command = c.Name, c.Run
		return r
	}
	d, err := o.Diagnose(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if d.Ready() || !d.Ran {
		t.Fatalf("diagnosis = %+v", d)
	}
	if f := findingTitled(d, "unit passou, mas o relatório por caso não foi lido"); f == nil || f.Level != DiagnosisError || !strings.Contains(f.Detail, "arquivo não encontrado") {
		t.Errorf("unread report: %+v", f)
	}
	if f := findingTitled(d, "api: test:e2e falhou por causa do ambiente"); f == nil || !strings.Contains(f.Detail, `database "mag_test" does not exist`) {
		t.Errorf("environment failure: %+v", f)
	}
	if strings.Join(ran, ",") != "subir serviços,unit,api: test:e2e" {
		t.Errorf("migrations must not run after a failed command: %v", ran)
	}

	results["unit"] = quality.Result{Passed: true, Report: &quality.ReportOutcome{Format: quality.ReportJest, Status: quality.ReportRead, Passed: 12}}
	results["api: test:e2e"] = quality.Result{Passed: true}
	d, err = o.Diagnose(context.Background(), true)
	if err != nil || findingTitled(d, "unit passou") == nil || findingTitled(d, "Migration: aplicar") == nil {
		t.Fatalf("all green: %+v, %v", d.Findings, err)
	}
	if slicesContainsError(d) {
		t.Errorf("no error expected: %+v", d.Findings)
	}
}

func slicesContainsError(d Diagnosis) bool { return !d.Ready() }

// A package the commands run in, with nothing installed: installable from
// its lockfile is a warning; without one every verification would fail on
// "command not found", which blocks.
func TestDiagnosisFindsPackagesWithoutDependencies(t *testing.T) {
	repo := t.TempDir()
	writeFile(t, repo, "api/package.json", `{"devDependencies":{"eslint":"9"}}`)
	writeFile(t, repo, "api/package-lock.json", "{}")
	writeFile(t, repo, "web/package.json", `{"devDependencies":{"vite":"6"}}`)
	writeFile(t, repo, "docs/package.json", `{"devDependencies":{"vitepress":"1"}}`) // no command runs there
	policy := workspace.DefaultPolicy()
	policy.Git = false
	policy.Reservations = workspace.ReservationsBlock // chosen: the doctor says what it costs
	checks := []quality.Command{{Name: "api: lint", Run: "cd api && npm run lint"}, {Name: "web: build", Run: "cd web && npm run build"}}

	var d Diagnosis
	diagnoseConfig(&d, repo, policy, checks)

	if f := findingTitled(d, "Dependências não instaladas em api"); f == nil || f.Level != DiagnosisWarn {
		t.Errorf("api: %+v", f)
	}
	if f := findingTitled(d, "Dependências indisponíveis em web"); f == nil || f.Level != DiagnosisError || !strings.Contains(f.Detail, "sem lockfile") {
		t.Errorf("web: %+v", f)
	}
	if findingTitled(d, "docs") != nil {
		t.Error("a package no command runs in does not matter")
	}
	if d.Ready() {
		t.Error("a package that cannot get its dependencies blocks")
	}
}

// The diagnosis says whether the commands got the login shell's PATH, the
// cause of "command not found" in an app launched from Finder.
func TestDiagnosisReportsTheLoginShellPath(t *testing.T) {
	var d Diagnosis
	diagnoseShell(&d, shellenv.Env{Disabled: true})
	if len(d.Findings) != 0 {
		t.Fatalf("disabled shell must add nothing: %+v", d.Findings)
	}
	diagnoseShell(&d, shellenv.Env{Shell: "/bin/zsh", Added: 4})
	if f := findingTitled(d, "carregado (4 entradas novas)"); f == nil || f.Level != DiagnosisOK {
		t.Fatalf("findings = %+v", d.Findings)
	}
	diagnoseShell(&d, shellenv.Env{Shell: "/bin/zsh", Err: errors.New("/bin/zsh não terminou a tempo")})
	if f := findingTitled(d, "não carregado"); f == nil || f.Level != DiagnosisWarn || !strings.Contains(f.Fix, "/bin/zsh -ilc") {
		t.Fatalf("findings = %+v", d.Findings)
	}
}
