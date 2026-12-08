package quality

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ReportDir is where the suggested checks write their per-case reports,
// inside the package folder each command runs in. Every worktree has its own
// (never inside node_modules, which may be a link shared with the base), and
// FazTudo keeps it out of git and out of every file scan.
const ReportDir = ".faztudo/reports"

// npmScripts are package.json scripts worth running as checks, in run order:
// cheap static checks first, then unit tests, then browser tests.
var npmScripts = []string{
	"lint", "typecheck", "type-check", "check",
	"test", "test:unit", "test:integration", "test:e2e", "e2e",
}

// Suggest proposes check commands from the manifests at the repository root
// and in its first-level directories. It never runs anything.
func Suggest(root string) []Command {
	var out []Command
	for _, dir := range PackageDirs(root) {
		out = append(out, suggestDir(root, dir)...)
	}
	return out
}

func suggestDir(root, dir string) []Command {
	abs := filepath.Join(root, dir)
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(abs, name))
		return err == nil
	}
	var cmds []Command
	// A report's path is relative to the repository root, where readReport
	// looks for it, while the runner's flag names it from the folder the
	// command is cd'd into.
	addReport := func(name, run string, report *ReportSpec) {
		if dir != "." {
			name = dir + ": " + name
			run = "cd " + shellQuote(dir) + " && " + run
			if report != nil && report.Path != "" {
				report.Path = path.Join(filepath.ToSlash(dir), report.Path)
			}
		}
		cmds = append(cmds, Command{Name: name, Run: run, Report: report})
	}
	add := func(name, run string) { addReport(name, run, nil) }

	if has("package.json") {
		runner := "npm run"
		switch {
		case has("pnpm-lock.yaml"):
			runner = "pnpm run"
		case has("yarn.lock"):
			runner = "yarn run"
		case has("bun.lockb") || has("bun.lock"):
			runner = "bun run"
		}
		scripts := packageScripts(filepath.Join(abs, "package.json"))
		// Without a lint or typecheck script, the build is the only static
		// check available (nest build, ng build and tsc fail on type errors).
		if !slices.ContainsFunc([]string{"lint", "typecheck", "type-check", "check"}, func(n string) bool { return scripts[n] != "" }) &&
			scripts["build"] != "" {
			add("build", runner+" build")
		}
		hasE2E := false
		for _, name := range npmScripts {
			body, ok := scripts[name]
			if !ok || isPlaceholderTest(body) {
				continue
			}
			// "test" is skipped only when another script covers it: test:unit
			// runs the same unit tests, or "test" itself calls test:e2e. A
			// "test" beside a test:e2e it does not call is the unit suite.
			if name == "test" && (scripts["test:unit"] != "" || strings.Contains(body, "test:e2e")) {
				continue
			}
			if strings.Contains(name, "e2e") || strings.Contains(body, "playwright") {
				hasE2E = true
			}
			if args, report := scriptReport(abs, name, body); report != nil {
				addReport(name, withScriptArgs(runner, name, args), report)
				continue
			}
			add(name, runner+" "+name)
		}
		if !hasE2E && hasPlaywrightConfig(abs) {
			add("e2e", "npx playwright test")
		}
	}
	if has("go.mod") {
		add("go vet", "go vet ./...")
		// The events go to stdout, where readReport takes them from.
		addReport("go test", "go test -json ./...", &ReportSpec{Format: ReportGoJSON})
	}
	if has("Cargo.toml") {
		add("cargo test", "cargo test")
	}
	if has("pyproject.toml") || has("requirements.txt") || has("setup.py") || has("pytest.ini") {
		if has("pytest.ini") || has("tests") || has("conftest.py") {
			file := ReportDir + "/pytest.xml"
			addReport("pytest", "python -m pytest -q --junitxml="+file, &ReportSpec{Format: ReportJUnit, Path: file})
		}
	}
	switch {
	case has("pom.xml"):
		add("maven test", "mvn -q test")
	case has("gradlew"):
		add("gradle test", "./gradlew test")
	}
	return cmds
}

func packageScripts(path string) map[string]string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal(data, &pkg) != nil {
		return nil
	}
	return pkg.Scripts
}

// Script runners whose report Suggest knows how to ask for.
const (
	runnerJest    = "jest"
	runnerVitest  = "vitest"
	runnerNgTest  = "ng test"
	angularVitest = "@angular/build:unit-test"
)

// envAssignment is a leading VAR=value in a script body.
var envAssignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// scriptReport returns the arguments that make the script named name write a
// per-case report, and that report, when its body runs a known test runner.
// Without a report every test ID is traced from the exit code alone and QA
// cannot accept a scenario; a body it cannot classify keeps its command as is,
// since a wrong flag would break a check that works.
func scriptReport(dir, name, body string) (string, *ReportSpec) {
	file := ReportDir + "/" + reportSlug(name)
	switch scriptRunner(body) {
	case runnerJest:
		// --json with --outputFile keeps Jest's console reporter, which the
		// failure parser reads.
		file += ".json"
		return "--json --outputFile=" + file, &ReportSpec{Format: ReportJest, Path: file}
	case runnerVitest:
		// A lone junit reporter would silence the console output the failure
		// parser reads: the default one stays beside it.
		file += ".xml"
		return "--reporter=default --reporter=junit --outputFile.junit=" + file, &ReportSpec{Format: ReportJUnit, Path: file}
	case runnerNgTest:
		if !angularUnitTestVitest(dir) {
			return "", nil
		}
		// Some versions of the builder give output-file to the first reporter
		// only: junit goes first, the console reporter after it.
		file += ".xml"
		return "--reporters=junit --reporters=default --output-file=" + file, &ReportSpec{Format: ReportJUnit, Path: file}
	}
	return "", nil
}

// scriptRunner names the test runner a script body runs, or "". Only a body
// that is a single runner invocation qualifies: arguments appended to a chain
// of commands would reach only the last one, and a body that already picks a
// reporter or output file would conflict with the added flags.
func scriptRunner(body string) string {
	if strings.ContainsAny(body, "&|;<>`\n") || strings.Contains(body, "$(") {
		return ""
	}
	f := strings.Fields(body)
	if len(f) > 0 && f[0] == "cross-env" {
		f = f[1:]
	}
	for len(f) > 0 && envAssignment.MatchString(f[0]) {
		f = f[1:]
	}
	if len(f) == 0 {
		return ""
	}
	for _, arg := range f[1:] {
		for _, flag := range []string{"--json", "--outputFile", "--output-file", "--reporter", "--junitxml"} {
			if strings.HasPrefix(arg, flag) {
				return ""
			}
		}
	}
	switch {
	case f[0] == "jest":
		return runnerJest
	case f[0] == "vitest" && (len(f) == 1 || f[1] == "run" || strings.HasPrefix(f[1], "-")):
		return runnerVitest
	case f[0] == "ng" && len(f) > 1 && f[1] == "test":
		return runnerNgTest
	}
	return ""
}

// angularUnitTestVitest reports whether `ng test` in dir runs Angular's
// unit-test builder on Vitest, the only Angular test setup known to take the
// reporter flags. With several projects `ng test` tests each one, and they
// would all write the same file, so it must be exactly one.
func angularUnitTestVitest(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "angular.json"))
	if err != nil {
		return false
	}
	type target struct {
		Builder        string                    `json:"builder"`
		Options        map[string]any            `json:"options"`
		Configurations map[string]map[string]any `json:"configurations"`
	}
	var ws struct {
		Projects map[string]struct {
			Architect map[string]target `json:"architect"`
			Targets   map[string]target `json:"targets"`
		} `json:"projects"`
	}
	if json.Unmarshal(data, &ws) != nil {
		return false
	}
	vitest := func(options map[string]any) bool {
		runner, set := options["runner"]
		return !set || runner == "vitest" // the builder's default runner
	}
	tests, ok := 0, false
	for _, p := range ws.Projects {
		targets := p.Architect
		if targets == nil {
			targets = p.Targets
		}
		t, has := targets["test"]
		if !has {
			continue
		}
		tests++
		ok = t.Builder == angularVitest && vitest(t.Options)
		for _, conf := range t.Configurations {
			ok = ok && vitest(conf)
		}
	}
	return tests == 1 && ok
}

// reportSlug turns a script name into a file name: "test:e2e" → "test-e2e".
func reportSlug(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r == '.' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '-'
	}, name)
}

// withScriptArgs passes args to a package script. npm needs "--" before
// them; pnpm (7+), Yarn and Bun hand everything after the script's name to
// the script, where a "--" may arrive as an argument and end option parsing.
func withScriptArgs(runner, name, args string) string {
	if runner == "npm run" {
		return runner + " " + name + " -- " + args
	}
	return runner + " " + name + " " + args
}

// isPlaceholderTest matches the "test" script npm init writes.
func isPlaceholderTest(body string) bool {
	return strings.Contains(body, "no test specified")
}

func hasPlaywrightConfig(dir string) bool {
	return slices.ContainsFunc([]string{"ts", "js", "mjs", "cjs", "mts"}, func(ext string) bool {
		_, err := os.Stat(filepath.Join(dir, "playwright.config."+ext))
		return err == nil
	})
}

func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '-' || r == '_' || r == '.' || r == '/' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
