package quality

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"llm-orchestrator/internal/shellenv"
)

func write(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunReportsExitCodeAndOutputTail(t *testing.T) {
	dir := t.TempDir()
	ok := Run(context.Background(), dir, Command{Name: "ok", Run: "echo $CI"}, 10*time.Second)
	if !ok.Passed || ok.Output != "1" {
		t.Fatalf("ok = %+v (CI must be set)", ok)
	}

	fail := Run(context.Background(), dir, Command{Name: "fail", Run: "echo boom >&2; exit 3"}, 10*time.Second)
	if fail.Passed || fail.ExitCode != 3 || fail.Output != "boom" {
		t.Fatalf("fail = %+v", fail)
	}

	long := Run(context.Background(), dir, Command{Run: "yes x | head -c 20000; echo; echo FIM"}, 10*time.Second)
	if len(long.Output) > maxOutputBytes+64 || !strings.HasSuffix(long.Output, "FIM") || !strings.HasPrefix(long.Output, "[…") {
		t.Fatalf("output must keep only the tail, got %d bytes", len(long.Output))
	}
}

func TestRunTimeoutKillsProcessGroup(t *testing.T) {
	start := time.Now()
	// A background job ignores SIGINT, so only the group's kill ends it.
	r := run(context.Background(), t.TempDir(), Command{Run: "sleep 30 & sleep 30"}, 300*time.Millisecond, 200*time.Millisecond)
	if r.Passed || !r.TimedOut {
		t.Fatalf("expected timeout, got %+v", r)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("timeout did not stop the command promptly")
	}
}

func TestSuggestFromManifests(t *testing.T) {
	root := t.TempDir()
	write(t, root, "package.json", `{"scripts":{"test:unit":"node --test","test:e2e":"playwright test","test":"npm run test:unit","dev":"vite"}}`)
	write(t, root, "api/go.mod", "module api\n")
	write(t, root, "web/package.json", `{"scripts":{"test":"echo \"Error: no test specified\" && exit 1"}}`)
	write(t, root, "web/playwright.config.ts", "")
	write(t, root, "node_modules/x/package.json", `{"scripts":{"test":"x"}}`)
	write(t, root, "front/package.json", `{"scripts":{"dev":"ng serve","build":"ng build"}}`)
	write(t, root, "lib/package.json", `{"scripts":{"build":"tsc","lint":"eslint ."}}`)

	var got []string
	for _, c := range Suggest(root) {
		got = append(got, c.Name+"="+c.Run)
	}
	want := []string{
		"test:unit=npm run test:unit",
		"test:e2e=npm run test:e2e",
		"api: go vet=cd api && go vet ./...",
		"api: go test=cd api && go test -json ./...",
		"front: build=cd front && npm run build",
		"lib: lint=cd lib && npm run lint",
		"web: e2e=cd web && npx playwright test",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Suggest =\n%v\nwant\n%v", got, want)
	}
}

// A workspace whose "test" runs the unit suites beside a test:e2e it does not
// call keeps both: dropping "test" left the unit tests with no command. A
// "test" that calls test:e2e only aggregates it.
func TestSuggestKeepsUnitTestsBesideE2E(t *testing.T) {
	root := t.TempDir()
	write(t, root, "mag/package.json", `{"scripts":{"lint":"eslint .","test":"npm run test -w api && npm run test -w web","test:e2e":"npm run test:e2e -w api"}}`)
	write(t, root, "all/package.json", `{"scripts":{"test":"jest && npm run test:e2e","test:e2e":"playwright test"}}`)

	var got []string
	for _, c := range Suggest(root) {
		got = append(got, c.Name+"="+c.Run)
	}
	want := []string{
		"all: test:e2e=cd all && npm run test:e2e",
		"mag: lint=cd mag && npm run lint",
		"mag: test=cd mag && npm run test",
		"mag: test:e2e=cd mag && npm run test:e2e",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Suggest =\n%v\nwant\n%v", got, want)
	}
}

// A check whose runner Suggest recognizes writes a per-case report, so QA can
// accept a scenario by its test instead of the exit code alone. The report's
// path is relative to the repository root, where Run reads it, while the
// runner's flag names it from the folder the command enters.
func TestSuggestAttachesPerCaseReports(t *testing.T) {
	root := t.TempDir()
	write(t, root, "package.json", `{"scripts":{"lint":"eslint .","test":"jest","test:e2e":"jest --config test/jest-e2e.json"}}`)
	write(t, root, "web/package.json", `{"scripts":{"test":"vitest run"}}`)
	write(t, root, "web/pnpm-lock.yaml", "")
	write(t, root, "front/package.json", `{"scripts":{"test":"ng test"}}`)
	write(t, root, "front/angular.json", `{"projects":{"app":{"architect":{"test":{"builder":"@angular/build:unit-test","options":{}}}}}}`)
	write(t, root, "bunny/package.json", `{"scripts":{"test":"NODE_ENV=test jest"}}`)
	write(t, root, "bunny/bun.lock", "")
	write(t, root, "api/go.mod", "module api\n")
	write(t, root, "py/pyproject.toml", "")
	write(t, root, "py/tests/test_a.py", "")

	type got struct{ run, format, path string }
	cmds := map[string]got{}
	for _, c := range Suggest(root) {
		g := got{run: c.Run}
		if c.Report != nil {
			g.format, g.path = c.Report.Format, c.Report.Path
		}
		cmds[c.Name] = g
	}
	want := map[string]got{
		"lint":     {run: "npm run lint"},
		"test":     {"npm run test -- --json --outputFile=.faztudo/reports/test.json", ReportJest, ".faztudo/reports/test.json"},
		"test:e2e": {"npm run test:e2e -- --json --outputFile=.faztudo/reports/test-e2e.json", ReportJest, ".faztudo/reports/test-e2e.json"},
		"web: test": {"cd web && pnpm run test --reporter=default --reporter=junit --outputFile.junit=.faztudo/reports/test.xml",
			ReportJUnit, "web/.faztudo/reports/test.xml"},
		"front: test": {"cd front && npm run test -- --reporters=junit --reporters=default --output-file=.faztudo/reports/test.xml",
			ReportJUnit, "front/.faztudo/reports/test.xml"},
		"bunny: test":  {"cd bunny && bun run test --json --outputFile=.faztudo/reports/test.json", ReportJest, "bunny/.faztudo/reports/test.json"},
		"api: go vet":  {run: "cd api && go vet ./..."},
		"api: go test": {"cd api && go test -json ./...", ReportGoJSON, ""},
		"py: pytest":   {"cd py && python -m pytest -q --junitxml=.faztudo/reports/pytest.xml", ReportJUnit, "py/.faztudo/reports/pytest.xml"},
	}
	if !maps.Equal(cmds, want) {
		t.Fatalf("Suggest =\n%v\nwant\n%v", cmds, want)
	}
}

// What Suggest cannot classify keeps its command: a flag appended to the
// wrong runner, or to a chain of commands, would break a check that works.
func TestSuggestLeavesUnknownRunnersAlone(t *testing.T) {
	root := t.TempDir()
	write(t, root, "chain/package.json", `{"scripts":{"test":"jest && node check.js"}}`)
	write(t, root, "own/package.json", `{"scripts":{"test":"jest --json --outputFile=out.json"}}`)
	write(t, root, "mocha/package.json", `{"scripts":{"test":"mocha"}}`)
	write(t, root, "karma/package.json", `{"scripts":{"test":"ng test"}}`)
	write(t, root, "karma/angular.json", `{"projects":{"app":{"architect":{"test":{"builder":"@angular-devkit/build-angular:karma"}}}}}`)
	write(t, root, "karmarunner/package.json", `{"scripts":{"test":"ng test"}}`)
	write(t, root, "karmarunner/angular.json", `{"projects":{"app":{"architect":{"test":{"builder":"@angular/build:unit-test","options":{"runner":"karma"}}}}}}`)
	// Two projects would both write the one report file.
	write(t, root, "two/package.json", `{"scripts":{"test":"ng test"}}`)
	write(t, root, "two/angular.json", `{"projects":{"a":{"architect":{"test":{"builder":"@angular/build:unit-test"}}},"b":{"architect":{"test":{"builder":"@angular/build:unit-test"}}}}}`)
	write(t, root, "noangular/package.json", `{"scripts":{"test":"ng test"}}`)
	write(t, root, "watch/package.json", `{"scripts":{"test":"vitest watch"}}`)

	for _, c := range Suggest(root) {
		if c.Report != nil || strings.Contains(c.Run, "faztudo") {
			t.Errorf("%s: %q got report %+v", c.Name, c.Run, c.Report)
		}
	}
}

// The reports folder is skipped in every package; the rest of .faztudo, where
// the project's skill complements live, is still seen by the guard.
func TestScansSkipTheReportsFolderOnly(t *testing.T) {
	root := t.TempDir()
	write(t, root, ".faztudo/reports/test.json", "{}")
	write(t, root, "api/.faztudo/reports/test.xml", "<x/>")
	write(t, root, ".faztudo/skills/spec.md", "complemento")
	write(t, root, "reports/summary.go", "package reports\n")

	if got := ChangedSince(root, time.Time{}); !slices.Equal(got, []string{".faztudo/skills/spec.md", "reports/summary.go"}) {
		t.Fatalf("ChangedSince = %v", got)
	}
	if got := NewGuard(root, []string{".faztudo/*/*"}).Files(); !slices.Equal(got, []string{".faztudo/skills/spec.md"}) {
		t.Fatalf("guard files = %v", got)
	}
}

func TestReadabilityFlagsLongAndMinifiedLines(t *testing.T) {
	root := t.TempDir()
	write(t, root, "ok.js", "const a = 1;\n")
	write(t, root, "packed.js", "const a = 1;\n"+strings.Repeat("x", 900)+"\n")
	write(t, root, "lib.min.js", strings.Repeat("y", 900))
	write(t, root, "README.md", strings.Repeat("z", 900))

	f := Readability(root, []string{"ok.js", "packed.js", "lib.min.js", "README.md"}, 160, nil)
	if len(f) != 1 || f[0].File != "packed.js" || f[0].Line != 2 || !strings.Contains(f[0].Message, "minificado") {
		t.Fatalf("findings = %+v", f)
	}
}

func TestSyntaxFindsBrokenInlineScript(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	root := t.TempDir()
	write(t, root, "app.html", "<!doctype html>\n<script type=\"application/json\">{\"a\":1}</script>\n"+
		"<script src=\"x.js\"></script>\n<script>\nfunction draw(plan) {\n  if (plan) {\n    go();\n  else {\n    stop();\n  }\n}\n</script>\n")
	write(t, root, "ok.mjs", "export const a = 1;\n")
	write(t, root, "bad.js", "function (\n")

	f := Syntax(context.Background(), root, []string{"app.html", "ok.mjs", "bad.js"})
	if len(f) != 2 {
		t.Fatalf("findings = %+v", f)
	}
	slices.SortFunc(f, func(a, b Finding) int { return strings.Compare(a.File, b.File) })
	if f[0].File != "app.html" || f[0].Line != 8 || !strings.Contains(f[0].Message, "SyntaxError") {
		t.Errorf("inline script finding = %+v", f[0])
	}
	if f[1].File != "bad.js" {
		t.Errorf("js finding = %+v", f[1])
	}
}

const edd = `# EDD

## 4. Layout
| ID | Item |
|----|------|
| G-01 | gôndola (não é teste) |

## 10. Plano de testes (TDD)

### 10.4 Testes unitários
| ID | Caso | Automatizado |
|----|------|------|
| UT-GRID-04 | ` + "`accessTiles(G-01)`" + ` inclui (2,1) | sim |
| UT-CART-01 | adiciona item | sim |

### 10.5 Testes de integração e E2E (Playwright)
| ID | Fluxo |
|---|---|
| IT-01 | abre o mapa |
| IT-1 | duplicado curto |

## 11. Definição de pronto
| DOD-01 | não é teste |
`

func TestExtractRequirementsReadsTestTablesOnly(t *testing.T) {
	reqs := ExtractRequirements(edd)
	var ids []string
	for _, r := range reqs {
		ids = append(ids, r.ID)
	}
	if want := []string{"UT-GRID-04", "UT-CART-01", "IT-01", "IT-1"}; !slices.Equal(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	if reqs[0].Kind != "unit" || reqs[2].Kind != "integration" || !strings.HasPrefix(reqs[0].Description, "accessTiles(G-01)") {
		t.Errorf("unexpected requirement: %+v / %+v", reqs[0], reqs[2])
	}
}

func TestTraceTestsMatchesIDsAndShortForms(t *testing.T) {
	root := t.TempDir()
	write(t, root, "tests/unit/grid.test.mjs", "test('GRID-04 accessTiles', () => {})")
	write(t, root, "tests/e2e/flow.spec.mjs", "test('IT-10 checkout', () => {})")
	write(t, root, "src/app.js", "// UT-CART-01 mentioned outside tests")

	traces := TraceTests(root, []Requirement{{ID: "UT-GRID-04"}, {ID: "UT-CART-01"}, {ID: "IT-1"}, {ID: "IT-10"}})
	found := map[string]bool{}
	for _, tr := range traces {
		found[tr.ID] = tr.Found()
	}
	want := map[string]bool{"UT-GRID-04": true, "UT-CART-01": false, "IT-1": false, "IT-10": true}
	for id, w := range want {
		if found[id] != w {
			t.Errorf("%s found = %v, want %v", id, found[id], w)
		}
	}
}

func TestMergeRequirementsKeepsFirstAndFillsDescription(t *testing.T) {
	got := MergeRequirements([]Requirement{{ID: "A-1"}}, []Requirement{{ID: "A-1", Description: "d"}, {ID: "B-1"}, {ID: " "}})
	if len(got) != 2 || got[0].Description != "d" || got[1].ID != "B-1" {
		t.Fatalf("merge = %+v", got)
	}
}

func TestGuardDetectsAndRestoresInputs(t *testing.T) {
	root := t.TempDir()
	write(t, root, "US_loja.md", "# US original")
	write(t, root, "docs/EDD_loja.md", "# EDD")
	write(t, root, "notes.md", "livre")
	write(t, root, "story-from-ui.md", "carregado")

	g := NewGuard(root, append(DefaultProtected, "story-from-ui.md"))
	if want := []string{"US_loja.md", "docs/EDD_loja.md", "story-from-ui.md"}; !slices.Equal(g.Files(), want) {
		t.Fatalf("protected = %v, want %v", g.Files(), want)
	}
	if c := g.Check(); len(c) != 0 {
		t.Fatalf("unexpected changes: %v", c)
	}

	write(t, root, "US_loja.md", "O protótipo está em …")
	os.Remove(filepath.Join(root, "docs/EDD_loja.md"))
	write(t, root, "notes.md", "editado")
	changed := g.Check()
	if want := []string{"US_loja.md", "docs/EDD_loja.md"}; !slices.Equal(changed, want) {
		t.Fatalf("changed = %v, want %v", changed, want)
	}
	if err := g.Restore(changed); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "US_loja.md")); string(data) != "# US original" {
		t.Errorf("restored content = %q", data)
	}
	if len(g.Check()) != 0 {
		t.Error("files must match after restore")
	}
}

func TestChangedSinceSkipsGeneratedDirs(t *testing.T) {
	root := t.TempDir()
	write(t, root, "old.js", "")
	past := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(root, "old.js"), past, past)
	since := time.Now().Add(-time.Minute)
	write(t, root, "src/new.js", "")
	write(t, root, "node_modules/x/index.js", "")
	write(t, root, "test-results/r.json", "")

	if got := ChangedSince(root, since); !slices.Equal(got, []string{"src/new.js"}) {
		t.Fatalf("changed = %v", got)
	}
}

func TestFileClockOrdersFilesWrittenAfterIt(t *testing.T) {
	root := t.TempDir()
	for i := range 50 {
		since := FileClock(root)
		name := fmt.Sprintf("f%d.js", i)
		write(t, root, name, "")
		if got := ChangedSince(root, since); !slices.Contains(got, name) {
			t.Fatalf("a file written right after FileClock must count as changed: %v", got)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	FileClock(root)
	if left, _ := filepath.Glob(filepath.Join(root, ".git", "faztudo-clock-*")); len(left) > 0 {
		t.Errorf("probe files left behind: %v", left)
	}
}

func TestIsTestFile(t *testing.T) {
	for path, want := range map[string]bool{
		"tests/unit/cart.test.mjs": true, "src/cart_test.go": true, "e2e/flow.ts": true,
		"test_api.py": true, "src/app.js": false, "tests/fixtures/data.json": false,
	} {
		if IsTestFile(path) != want {
			t.Errorf("IsTestFile(%q) = %v", path, !want)
		}
	}
}

func TestTraceFindsTestCodeOutsideTestNames(t *testing.T) {
	root := t.TempDir()
	write := func(rel, text string) {
		p := filepath.Join(root, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("scripts/verify-mfa.mjs", "import test from 'node:test';\ntest('E2E-AUTH-01: login', () => {});\n")
	write("src/app.js", "// E2E-AUTH-02 é citado, mas aqui não há teste\n")

	traces := TraceTests(root, []Requirement{{ID: "E2E-AUTH-01"}, {ID: "E2E-AUTH-02"}})
	if !traces[0].Found() || traces[0].Files[0] != "scripts/verify-mfa.mjs" {
		t.Errorf("test code in a script must count: %+v", traces[0])
	}
	if traces[1].Found() {
		t.Errorf("a plain source comment is not a test: %+v", traces[1])
	}
}

func TestTestIDsListCriterionIDsOfTestFiles(t *testing.T) {
	root := t.TempDir()
	write := func(rel, text string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("src/cart.test.ts", "it('UT-CART-01 soma itens', () => {}) // UTF-8, SHA-256\nit(\"IT-CART-PAY-2\", f)")
	write("pkg/cart_test.go", "func TestUT_CART_03(t *testing.T) {} // E2E-CHECKOUT-07")
	write("src/cart.ts", "// UT-CART-99 is not a test file")
	got := TestIDs(root)
	want := []string{"E2E-CHECKOUT-07", "IT-CART-PAY-2", "UT-CART-01"}
	if !slices.Equal(got, want) {
		t.Errorf("TestIDs = %v, want %v", got, want)
	}
}

// A test is named by its title; an ID-shaped value in its body (a report
// number the test writes) names no test.
func TestTestNameIDsReadOnlyTheTitles(t *testing.T) {
	root := t.TempDir()
	write(t, root, "api/test/us101.e2e-spec.ts", `describe('US-101 (e2e)', () => {
  it('E2E-US101-04 US101-API-11: grava a referência da O.S. MAG', async () => {
    const os = await criarOs(app, tecnico, { osMagNumero: 'MAG-2026-01' });
    expect(os.osMagNumero).toBe("MAG-2026-02");
  });
  test.each(['EXECUTADA', 'FATURADA'])('US101-API-16: OS legada %s é somente leitura', async () => {});
  it.only("UT-WEB-03 rota", () => {});
  test(`+"`"+`US101-E2E-01: GET /api/dashboard retorna 404`+"`"+`, () => {});
});`)
	write(t, root, "src/Relatorio.java", `@DisplayName("IT-REL-01 gera o PDF") void gera() { var n = "MAG-2026-03"; }`)
	write(t, root, "src/relatorio_test.java", `@DisplayName("IT-REL-02 duas páginas") void paginas() {}`)
	write(t, root, "src/notatest.ts", `it('UT-FORA-01 não é arquivo de teste', () => {})`)

	got := TestNameIDs(root)
	want := []string{"E2E-US101-04", "IT-REL-02", "US101-API-11", "US101-API-16", "US101-E2E-01", "UT-WEB-03"}
	if !slices.Equal(got, want) {
		t.Errorf("TestNameIDs = %v, want %v", got, want)
	}
	if all := TestIDs(root); !slices.Contains(all, "MAG-2026-01") {
		t.Errorf("TestIDs still sees every ID in test files, for the baseline: %v", all)
	}
}

// A story answers for the lines it wrote: long lines already in a file it
// touched are not its to fix.
func TestReadabilityJudgesOnlyTheAddedLines(t *testing.T) {
	root := t.TempDir()
	long := strings.Repeat("x", 200)
	write(t, root, "legacy.ts", long+"\nconst a = 1;\n"+long+"\n")
	write(t, root, "touched.ts", long+"\n")
	write(t, root, "new.ts", "const b = 2;\n"+long+"\n")

	added := map[string][]int{"legacy.ts": {2, 3}, "new.ts": nil}
	f := Readability(root, []string{"legacy.ts", "touched.ts", "new.ts"}, 160, added)

	if len(f) != 2 || f[0].File != "legacy.ts" || f[0].Line != 3 || !strings.HasPrefix(f[0].Message, "1 linha(s)") || f[1].File != "new.ts" || f[1].Line != 2 {
		t.Fatalf("findings = %+v", f)
	}
}

// A desktop app inherits a minimal PATH: commands must still find tools that
// only the user's login shell puts on it, as nvm and Homebrew do.
func TestRunUsesTheLoginShellPath(t *testing.T) {
	bin := t.TempDir()
	write(t, bin, "faztudo-fake-pnpm", "#!/bin/sh\necho pnpm-ok\n")
	if err := os.Chmod(filepath.Join(bin, "faztudo-fake-pnpm"), 0o755); err != nil {
		t.Fatal(err)
	}
	shellDir := t.TempDir()
	write(t, shellDir, "fakesh", "#!/bin/sh\necho 'rc noise'\nPATH=\""+bin+":$PATH\"; export PATH\neval \"$2\"\n")
	shell := filepath.Join(shellDir, "fakesh")
	if err := os.Chmod(shell, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", shell)
	t.Setenv(shellenv.DisableEnv, "0")
	t.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	shellenv.Reset()
	t.Cleanup(shellenv.Reset)

	r := Run(context.Background(), t.TempDir(), Command{Name: "pnpm", Run: "faztudo-fake-pnpm"}, 10*time.Second)
	if !r.Passed || r.Output != "pnpm-ok" {
		t.Fatalf("Run = %+v, want the tool found on the login shell's PATH", r)
	}
}
