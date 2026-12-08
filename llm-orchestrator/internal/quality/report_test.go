package quality

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const goJSON = `{"Action":"start","Package":"shop/cart"}
{"Action":"run","Package":"shop/cart","Test":"TestCart"}
{"Action":"run","Package":"shop/cart","Test":"TestCart/UT-CART-01_adds"}
{"Action":"pass","Package":"shop/cart","Test":"TestCart/UT-CART-01_adds","Elapsed":0.01}
{"Action":"skip","Package":"shop/cart","Test":"TestUT_CART_02","Elapsed":0}
{"Action":"fail","Package":"shop/cart","Test":"TestCart","Elapsed":0.2}
# shop/cart [build failed]
`

const junitXML = `<?xml version="1.0"?>
<testsuites>
  <testsuite name="cart" file="src/cart.spec.ts">
    <testcase name="IT-CART-03 persists" classname="cart" time="0.5"/>
    <testcase name="IT-CART-04 rejects" classname="cart"><failure message="boom"/></testcase>
    <testcase name="IT-CART-05 later"><skipped/></testcase>
  </testsuite>
</testsuites>`

const playwrightJSON = `{"suites":[{"title":"cart.spec.ts","file":"e2e/cart.spec.ts","specs":[],
 "suites":[{"title":"Carrinho","specs":[{"title":"E2E-CART-01 checkout","tests":[
   {"projectName":"chromium","status":"expected","results":[{"duration":1200,"attachments":[{"name":"screenshot","path":"test-results/a.png"}]}]},
   {"projectName":"webkit","status":"unexpected","results":[{"duration":900,"attachments":[]}]}]}]}]}]}`

// jestJSON is the shape `jest --json --outputFile` writes.
const jestJSON = `{"numTotalTests": 3, "testResults": [
 {"name": "/repo/apps/api/test/reports.e2e-spec.ts", "status": "failed", "message": "", "assertionResults": [
  {"ancestorTitles": ["Relatórios"], "title": "US101-API-01 rota do painel responde 404", "status": "passed", "duration": 12},
  {"ancestorTitles": ["Relatórios", "visualizar"], "title": "não expõe valores", "status": "failed", "duration": 3},
  {"ancestorTitles": [], "title": "pendente", "status": "pending", "duration": null}]},
 {"name": "/repo/apps/api/test/broken.e2e-spec.ts", "status": "failed", "message": "Test suite failed to run", "assertionResults": []}]}`

func TestParseReports(t *testing.T) {
	cases, err := ParseReport(ReportGoJSON, []byte(goJSON))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range cases {
		got[c.Name] = c.Status
	}
	want := map[string]string{"TestCart": CaseFailed, "TestCart/UT-CART-01_adds": CasePassed, "TestUT_CART_02": CaseSkipped}
	for name, status := range want {
		if got[name] != status {
			t.Errorf("go %s = %q, want %q (all %v)", name, got[name], status, got)
		}
	}

	cases, err = ParseReport(ReportJUnit, []byte(junitXML))
	if err != nil || len(cases) != 3 {
		t.Fatalf("junit = %+v, %v", cases, err)
	}
	if cases[0].Status != CasePassed || cases[1].Status != CaseFailed || cases[2].Status != CaseSkipped || cases[0].File != "src/cart.spec.ts" {
		t.Errorf("junit cases = %+v", cases)
	}

	cases, err = ParseReport(ReportPlaywright, []byte(playwrightJSON))
	if err != nil || len(cases) != 2 {
		t.Fatalf("playwright = %+v, %v", cases, err)
	}
	if cases[0].Name != "Carrinho › E2E-CART-01 checkout" || cases[0].Status != CasePassed || cases[1].Status != CaseFailed {
		t.Errorf("playwright cases = %+v", cases)
	}
	if len(cases[0].Attachments) != 1 || cases[0].File != "e2e/cart.spec.ts" {
		t.Errorf("playwright attachments/file = %+v", cases[0])
	}

	cases, err = ParseReport(ReportJest, []byte(jestJSON))
	if err != nil || len(cases) != 4 {
		t.Fatalf("jest = %+v, %v", cases, err)
	}
	if cases[0].Name != "Relatórios › US101-API-01 rota do painel responde 404" || cases[0].Status != CasePassed ||
		cases[0].Suite != "Relatórios" || cases[0].DurationMS != 12 || !strings.HasSuffix(cases[0].File, "reports.e2e-spec.ts") {
		t.Errorf("jest case = %+v", cases[0])
	}
	if cases[1].Status != CaseFailed || cases[2].Status != CaseSkipped {
		t.Errorf("jest statuses = %+v", cases)
	}
	if cases[3].Name != "Test suite failed to run" || cases[3].Status != CaseFailed || !strings.HasSuffix(cases[3].File, "broken.e2e-spec.ts") {
		t.Errorf("a file that never ran must be a failed case: %+v", cases[3])
	}

	for format, data := range map[string]string{ReportGoJSON: "ok shop 0.1s\n", ReportJUnit: "<testsuites/>", ReportPlaywright: "{]",
		ReportJest: `{"testResults": []}`} {
		if _, err := ParseReport(format, []byte(data)); err == nil {
			t.Errorf("%s accepted a report without cases: %q", format, data)
		}
	}
}

func TestRunReadsTheReportOrSaysWhyNot(t *testing.T) {
	dir := t.TempDir()
	run := func(c Command) Result { return Run(context.Background(), dir, c, 30*time.Second) }

	res := run(Command{Name: "go", Run: "cat " + shellQuote(writeTemp(t, goJSON)), Report: &ReportSpec{Format: ReportGoJSON}})
	if !res.Report.Read() || len(res.Cases) != 3 || res.Report.Failed != 1 || res.Report.Skipped != 1 {
		t.Fatalf("go-json from stdout: report %+v, cases %d", res.Report, len(res.Cases))
	}

	res = run(Command{Name: "web", Run: "mkdir -p out && cat > out/junit.xml <<'X'\n" + junitXML + "\nX", Report: &ReportSpec{Format: ReportJUnit, Path: "out/junit.xml"}})
	if !res.Report.Read() || len(res.Cases) != 3 {
		t.Fatalf("junit file: %+v (%s)", res.Report, res.Output)
	}

	res = run(Command{Name: "api", Run: "mkdir -p out && cat > out/jest.json <<'X'\n" + jestJSON + "\nX", Report: &ReportSpec{Format: ReportJest, Path: "out/jest.json"}})
	if !res.Report.Read() || len(res.Cases) != 4 || res.Report.Passed != 1 || res.Report.Failed != 2 || res.Report.Skipped != 1 {
		t.Fatalf("jest file: %+v (%s)", res.Report, res.Output)
	}

	// The file from the last command is older than this one: not its report.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "out/junit.xml"), old, old); err != nil {
		t.Fatal(err)
	}
	res = run(Command{Name: "web", Run: "true", Report: &ReportSpec{Format: ReportJUnit, Path: "out/junit.xml"}})
	if res.Report.Status != ReportMissing || len(res.Cases) != 0 {
		t.Errorf("stale report = %+v", res.Report)
	}
	res = run(Command{Name: "web", Run: "true", Report: &ReportSpec{Format: ReportJUnit, Path: "nada.xml"}})
	if res.Report.Status != ReportMissing {
		t.Errorf("missing report = %+v", res.Report)
	}
	res = run(Command{Name: "web", Run: "echo '<x'> bad.xml", Report: &ReportSpec{Format: ReportJUnit, Path: "bad.xml"}})
	if res.Report.Status != ReportInvalid {
		t.Errorf("unreadable report = %+v", res.Report)
	}
	res = run(Command{Name: "web", Run: "true", Report: &ReportSpec{Format: "tap"}})
	if res.Report.Status != ReportUnknown {
		t.Errorf("unknown format = %+v", res.Report)
	}
	res = run(Command{Name: "web", Run: "true", Report: &ReportSpec{Format: ReportJUnit, Path: "../fora.xml"}})
	if res.Report.Status != ReportMissing || !strings.Contains(res.Report.Detail, "fora do repositório") {
		t.Errorf("report outside the repository = %+v", res.Report)
	}
	if res := run(Command{Name: "plain", Run: "true"}); res.Report != nil {
		t.Errorf("a command without report got %+v", res.Report)
	}
}

// fakeRunner puts on PATH a package manager that writes report to the file
// named by the flag after its "flag" prefix, but only when it gets the
// arguments in the form want expects: npm needs "--", pnpm must not get it.
func fakeRunner(t *testing.T, bin, name, wantArgs, flag, report string) {
	t.Helper()
	script := fmt.Sprintf(`#!/bin/sh
[ "$*" = %s ] || { echo "argumentos inesperados: $*" >&2; exit 2; }
for a; do case $a in %s*) out=${a#%s};; esac; done
cat > "$out" <<'X'
%s
X
`, shellQuote(wantArgs), flag, flag, report)
	if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// The commands Suggest builds write their report where Run looks for it, in
// a folder that does not exist yet, and the report never shows up as a
// changed file.
func TestSuggestedReportsAreReadWhereTheyAreWritten(t *testing.T) {
	bin := t.TempDir()
	fakeRunner(t, bin, "npm", "run test -- --json --outputFile=.faztudo/reports/test.json", "--outputFile=", jestJSON)
	fakeRunner(t, bin, "pnpm", "run test --reporter=default --reporter=junit --outputFile.junit=.faztudo/reports/test.xml", "--outputFile.junit=", junitXML)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	root := t.TempDir()
	write(t, root, "miseos-api/package.json", `{"scripts":{"test":"jest"}}`)
	write(t, root, "miseos-front/package.json", `{"scripts":{"test":"vitest run"}}`)
	write(t, root, "miseos-front/pnpm-lock.yaml", "")
	before := FileClock(root)

	checks := Suggest(root)
	if len(checks) != 2 {
		t.Fatalf("checks = %+v", checks)
	}
	for _, c := range checks {
		res := Run(context.Background(), root, c, 30*time.Second)
		if !res.Passed || !res.Report.Read() || len(res.Cases) == 0 {
			t.Errorf("%s: passed %v, report %+v (%s)", c.Name, res.Passed, res.Report, res.Output)
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(c.Report.Path))); err != nil {
			t.Errorf("%s: report not at %s", c.Name, c.Report.Path)
		}
	}
	if changed := ChangedSince(root, before); len(changed) != 0 {
		t.Errorf("reports listed as changes: %v", changed)
	}
}

// Go test's events are the report; the output people and the failure parser
// read is the text the tests printed.
func TestGoJSONOutputReadsAsPlainText(t *testing.T) {
	events := `{"Action":"run","Package":"shop/cart","Test":"TestCart"}
{"Action":"output","Package":"shop/cart","Test":"TestCart","Output":"    cart_test.go:12: total = 3, want 4\n"}
{"Action":"output","Package":"shop/cart","Test":"TestCart","Output":"--- FAIL: TestCart (0.00s)\n"}
{"Action":"fail","Package":"shop/cart","Test":"TestCart","Elapsed":0.01}
FAIL`
	res := Run(context.Background(), t.TempDir(), Command{Name: "go", Run: "cat " + shellQuote(writeTemp(t, events)) + "; exit 1", Report: &ReportSpec{Format: ReportGoJSON}}, 30*time.Second)
	if !res.Report.Read() || len(res.Cases) != 1 || res.Cases[0].Status != CaseFailed {
		t.Fatalf("report %+v, cases %+v", res.Report, res.Cases)
	}
	if strings.Contains(res.Output, `"Action"`) || !strings.Contains(res.Output, "--- FAIL: TestCart") || !strings.HasSuffix(res.Output, "FAIL") {
		t.Errorf("output = %q", res.Output)
	}
	if !slices.ContainsFunc(res.Failures, func(f Failure) bool { return f.Test == "TestCart" }) {
		t.Errorf("failures = %+v", res.Failures)
	}
}

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLinkResultsProvesOnlyWhatRan(t *testing.T) {
	traces := []Trace{
		{Requirement: Requirement{ID: "UT-CART-01"}, Files: []string{"cart_test.go"}},
		{Requirement: Requirement{ID: "UT-CART-02"}, Files: []string{"cart_test.go"}},
		{Requirement: Requirement{ID: "IT-CART-04"}, Files: []string{"cart.spec.ts"}},
		{Requirement: Requirement{ID: "UT-CART-09"}, Files: []string{"cart_test.go"}}, // named in a comment only
		{Requirement: Requirement{ID: "UT-CART-10"}},
	}
	goCases, _ := ParseReport(ReportGoJSON, []byte(goJSON))
	junit, _ := ParseReport(ReportJUnit, []byte(junitXML))
	results := []Result{
		{Name: "go", Passed: false, Report: &ReportOutcome{Status: ReportRead}, Cases: goCases},
		{Name: "web", Passed: false, Report: &ReportOutcome{Status: ReportRead}, Cases: junit},
	}
	want := []string{TraceProven, TraceSkipped, TraceFailed, TraceNotRun, TraceMissing}
	for i, tr := range LinkResults(traces, results) {
		if tr.Status != want[i] {
			t.Errorf("%s = %q, want %q (cases %+v)", tr.ID, tr.Status, want[i], tr.Cases)
		}
	}

	// A passing command without a report proves the command, not the case.
	plain := LinkResults(traces[:1], []Result{{Name: "go", Passed: true}})
	if plain[0].Status != TraceExitOnly || plain[0].Proven() {
		t.Errorf("exit code only = %+v", plain[0])
	}
	// A configured report that could not be read is said so.
	broken := LinkResults(traces[:1], []Result{{Name: "go", Passed: true, Report: &ReportOutcome{Status: ReportMissing}}})
	if broken[0].Status != TraceNoReport {
		t.Errorf("missing report = %+v", broken[0])
	}
}

func TestCasesThatPassedBeforeTheStoryProveNothing(t *testing.T) {
	traces := []Trace{
		{Requirement: Requirement{ID: "UT-TASK-01"}, Files: []string{"t_test.go"}, Status: TraceProven, Cases: []CaseRef{
			{Command: "go", Name: "TestComplete/UT-TASK-01_marks", Status: CasePassed},
			{Command: "go", Name: "TestRemove/UT-TASK-01_removes", Status: CasePassed},
		}},
		{Requirement: Requirement{ID: "UT-TASK-02"}, Files: []string{"t_test.go"}, Status: TraceProven, Cases: []CaseRef{
			{Command: "go", Name: "TestComplete/UT-TASK-02_unknown", Status: CasePassed},
		}},
		{Requirement: Requirement{ID: "UT-TASK-09"}, Files: []string{"t_test.go"}, Status: TraceProven, Cases: []CaseRef{
			{Command: "go", Name: "TestRename/UT-TASK-09_unknown", Status: CasePassed},
		}},
	}
	before := map[string]bool{"TestComplete/UT-TASK-01_marks": true, "TestComplete/UT-TASK-02_unknown": true}
	out := DiscountPreexisting(traces, []string{"UT-TASK-01", "UT-TASK-02"}, func(c CaseRef) bool { return before[c.Name] })
	if out[0].Status != TraceProven || len(out[0].Cases) != 1 || out[0].Cases[0].Name != "TestRemove/UT-TASK-01_removes" {
		t.Errorf("a new case still proves a reused ID: %+v", out[0])
	}
	if out[1].Status != TraceReused || len(out[1].Cases) != 0 {
		t.Errorf("only an old case carries the ID: %+v", out[1])
	}
	if out[2].Status != TraceProven || len(out[2].Cases) != 1 {
		t.Errorf("a new ID is untouched: %+v", out[2])
	}
	if traces[1].Status != TraceProven || len(traces[1].Cases) != 1 {
		t.Error("the input traces were changed")
	}
}
