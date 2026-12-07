package quality

import (
	"strings"
	"testing"
)

func TestUnreachable(t *testing.T) {
	nodeDown := "  ● Backups (e2e) › status\n\n    AggregateError:\n      at internalConnectMultiple (node:net:1139:18)\n    connect ECONNREFUSED 127.0.0.1:5432\n"
	for _, tc := range []struct {
		name string
		r    Result
		want string
	}{
		{"postgres down for node", Result{Output: nodeDown, Failures: []Failure{{Test: "Backups", Message: "AggregateError:"}, {Test: "Auth", Message: "AggregateError"}}}, "connect ECONNREFUSED 127.0.0.1:5432"},
		{"evidence wins over a lost tail", Result{Evidence: "dial tcp 127.0.0.1:6379: connect: connection refused", Output: "FAIL"}, "dial tcp 127.0.0.1:6379: connect: connection refused"},
		{"docker down", Result{Output: "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?"}, "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?"},
		{"psql", Result{Output: "psql: error: could not connect to server: No such file or directory"}, "psql: error: could not connect to server: No such file or directory"},
		{"a real assertion among them", Result{Output: nodeDown, Failures: []Failure{{Message: "AggregateError:"}, {Message: "expected 404, got 200"}}}, ""},
		{"compile error", Result{Output: nodeDown, Failures: []Failure{{Compile: true, Message: "TS2304"}}}, ""},
		{"plain assertion", Result{Output: "expected 2 to equal 3", Failures: []Failure{{Message: "expected 2 to equal 3"}}}, ""},
		{"timed out is reported apart", Result{TimedOut: true, Output: nodeDown}, ""},
		{"passed", Result{Passed: true, Output: nodeDown}, ""},
	} {
		if got := Unreachable(tc.r); got != tc.want {
			t.Errorf("%s: Unreachable = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestUnreachableClipsALongLine(t *testing.T) {
	got := Unreachable(Result{Output: "ECONNREFUSED " + strings.Repeat("x", 400)})
	if n := len([]rune(got)); n != 161 || !strings.HasSuffix(got, "…") {
		t.Errorf("clipped to %d runes: %q", n, got)
	}
}

// missingTestDatabase is what Jest printed for the mag e2e suites while the
// test database had not been created: every case fails on it, and the app
// that never started fails its teardown too.
const missingTestDatabase = `[Nest] 27635  - 11/28/2026, 12:01:57 PM   ERROR [TypeOrmModule] Unable to connect to the database. Retrying (1)...
error: database "mag_test" does not exist
FAIL api-e2e test/health.e2e-spec.ts (27.471 s)
  ● Health (e2e) › GET /api/health é público e informa banco no ar

    error: database "mag_test" does not exist

  ● Health (e2e) › conecta no banco de teste, nunca no mag_app

    error: database "mag_test" does not exist

  ● Health (e2e) › rota inexistente responde 404 no formato do filtro global

    error: database "mag_test" does not exist

  ● Test suite failed to run

    TypeError: Cannot read properties of undefined (reading 'close')

Test Suites: 1 failed, 1 total
Tests:       3 failed, 3 total
`

func TestEnvironmentNotSetUpIsUnreachable(t *testing.T) {
	jest := Command{Name: "api: test:e2e", Run: "cd api && npm run test:e2e"}
	r := Result{Name: jest.Name, ExitCode: 1, Output: missingTestDatabase}
	r.Failures = ParseFailures(jest, r.Output)
	if len(r.Failures) == 0 {
		t.Fatal("no failure parsed from the Jest output")
	}
	if got := UnreachableBefore(r); !strings.Contains(got, `database "mag_test" does not exist`) &&
		!strings.Contains(got, "Unable to connect to the database") {
		t.Errorf("UnreachableBefore = %q", got)
	}
	// After the story changed code, the teardown error may be the story's:
	// the strict rule keeps a failure with any non-environment message.
	if got := Unreachable(r); got != "" {
		t.Errorf("Unreachable = %q; a TypeError among the failures keeps them with the agents", got)
	}

	for _, line := range []string{
		`error: role "mag" does not exist`,
		`FATAL: password authentication failed for user "mag"`,
		`Error: Unknown database 'shop_test'`,
		`Error: Access denied for user 'root'@'localhost'`,
		`error: the database system is starting up`,
		`Error: connect ETIMEDOUT 10.0.0.5:5432`,
	} {
		r := Result{ExitCode: 1, Output: line, Failures: []Failure{{Message: line}}}
		if Unreachable(r) == "" || UnreachableBefore(r) == "" {
			t.Errorf("%q is the environment's", line)
		}
	}
	// A table missing is a migration the code did not run: the code's.
	missingTable := `QueryFailedError: relation "users" does not exist`
	if r := (Result{ExitCode: 1, Output: missingTable, Failures: []Failure{{Message: missingTable}}}); UnreachableBefore(r) != "" {
		t.Error("a missing table is not the environment's")
	}
}

func TestUnreachableBeforeStillNeedsMostFailuresToBeTheEnvironment(t *testing.T) {
	out := "error: database \"mag_test\" does not exist\n"
	for _, tc := range []struct {
		name     string
		failures []Failure
		want     bool
	}{
		{"all environment", []Failure{{Message: `error: database "mag_test" does not exist`}}, true},
		{"one teardown error among two", []Failure{{Message: `error: database "mag_test" does not exist`}, {Message: `error: database "mag_test" does not exist`}, {Message: "TypeError: x"}}, true},
		{"mostly assertions", []Failure{{Message: `error: database "mag_test" does not exist`}, {Message: "expected 1"}, {Message: "expected 2"}}, false},
		{"compile error", []Failure{{Message: `error: database "mag_test" does not exist`}, {Compile: true, Message: "TS2304"}}, false},
		{"no parsed failure", nil, true},
	} {
		got := UnreachableBefore(Result{ExitCode: 1, Output: out, Failures: tc.failures}) != ""
		if got != tc.want {
			t.Errorf("%s: environment = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestFailedCasesReadsTheRunnerSummary(t *testing.T) {
	for _, tc := range []struct {
		name          string
		out           string
		failed, total int
		ok            bool
	}{
		{"jest", "Test Suites: 12 failed, 1 passed, 13 total\nTests:       377 failed, 6 passed, 383 total\nTime: 3.8 s\n", 377, 383, true},
		{"jest all passed", "Tests:       383 passed, 383 total\n", 0, 383, true},
		{"vitest with colors", "\x1b[2m Test Files \x1b[22m 1 failed | 31 passed (32)\n\x1b[2m      Tests \x1b[22m 2 failed | 30 passed (32)\n", 2, 32, true},
		{"pytest", "===== 5 failed, 10 passed, 1 skipped in 1.24s =====\n", 5, 16, true},
		{"no summary", "FAIL cart.test.mjs: expected 2, got 1\n", 0, 0, false},
	} {
		f, total, ok := FailedCases(tc.out)
		if f != tc.failed || total != tc.total || ok != tc.ok {
			t.Errorf("%s: FailedCases = %d of %d (%v), want %d of %d (%v)", tc.name, f, total, ok, tc.failed, tc.total, tc.ok)
		}
	}
}

func TestMissingToolIsTheEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name string
		r    Result
		want string
	}{
		{"sh", Result{ExitCode: 127, Output: "> miseos-api@0.0.1 lint\n> eslint .\n\nsh: eslint: command not found"}, "sh: eslint: command not found"},
		{"dash", Result{ExitCode: 127, Output: "sh: 1: ng: not found"}, "sh: 1: ng: not found"},
		{"zsh", Result{ExitCode: 127, Output: "zsh: command not found: ng"}, "zsh: command not found: ng"},
		{"cmd.exe", Result{ExitCode: 1, Output: "'ng' is not recognized as an internal or external command,"}, "'ng' is not recognized as an internal or external command,"},
		{"bare 127", Result{ExitCode: 127}, "código de saída 127 (comando não encontrado)"},
		{"a lint error", Result{ExitCode: 1, Output: "src/a.ts\n  3:1  error  'x' is not defined  no-undef"}, ""},
		{"a test named after it", Result{ExitCode: 1, Output: "✕ shows command not found message when the slash command is unknown"}, ""},
		{"passed", Result{Passed: true, Output: "sh: eslint: command not found"}, ""},
	} {
		if got := MissingTool(tc.r); got != tc.want {
			t.Errorf("%s: MissingTool = %q, want %q", tc.name, got, tc.want)
		}
	}
}
