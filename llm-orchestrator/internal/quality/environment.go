package quality

import (
	"regexp"
	"strconv"
	"strings"
)

// envSignals are what test runners print when a service the tests need (a
// database, a cache, the Docker daemon) is not running or not set up: the
// test database was never created, or the credentials are wrong. The code
// under test never got the chance to fail. A missing table ("relation ...
// does not exist") is left out: migrations are the code's.
const envSignals = `ECONNREFUSED|connection refused|could not connect to server|getaddrinfo (ENOTFOUND|EAI_AGAIN)|` +
	`cannot connect to the docker daemon|is the docker daemon running|no such host|connect: no route to host|connect ETIMEDOUT|` +
	`database "[^"]+" does not exist|role "[^"]+" does not exist|password authentication failed|` +
	`Unknown database '|Access denied for user|Unable to connect to the database|the database system is (starting up|shutting down)`

var reUnreachable = regexp.MustCompile(`(?i)(` + envSignals + `)`)

// reEnvMessage matches a failure message that only reports the environment:
// Node wraps the attempts on ::1 and 127.0.0.1 in a bare AggregateError.
var reEnvMessage = regexp.MustCompile(`(?i)^\s*(AggregateError:?|Error: connect\b.*|.*ENOTFOUND.*|.*docker daemon.*|.*(` + envSignals + `).*)\s*$`)

// Unreachable returns the output line that shows the command failed because
// a service it needs is down, or "" when the failure may be the code's. Every
// failure must be about the connection: one real assertion among them means
// the code is in question and the failure stays with the agents.
func Unreachable(r Result) string {
	if r.Passed || r.TimedOut {
		return ""
	}
	line := unreachableLine(r.Evidence)
	if line == "" {
		line = unreachableLine(r.Output)
	}
	if line == "" {
		return ""
	}
	for _, f := range r.Failures {
		if f.Compile || (f.Message != "" && !reEnvMessage.MatchString(f.Message)) {
			return ""
		}
	}
	return line
}

// UnreachableBefore is Unreachable for code no agent has touched yet, such as
// a baseline: none of its failures can be the story's, so the environment is
// to blame as soon as most failures are about it. A suite whose app never
// started also fails its own teardown, and those errors must not hide the
// cause. A compile error still means the code is in question.
func UnreachableBefore(r Result) string {
	if r.Passed || r.TimedOut {
		return ""
	}
	line := unreachableLine(r.Evidence)
	if line == "" {
		line = unreachableLine(r.Output)
	}
	if line == "" {
		return ""
	}
	env, other := 0, 0
	for _, f := range r.Failures {
		switch {
		case f.Compile:
			return ""
		case f.Message == "":
		case reEnvMessage.MatchString(f.Message):
			env++
		default:
			other++
		}
	}
	if other > env {
		return ""
	}
	return line
}

// reMissingTool matches what a shell prints when the program a command calls
// is not installed: sh and bash ("sh: eslint: command not found", "sh: 1:
// ng: not found"), zsh ("command not found: ng") and cmd.exe.
var reMissingTool = regexp.MustCompile(`(?i)(: command not found\b|\bcommand not found: \S+|^\S*sh: (\d+: )?\S+: not found\s*$|is not recognized as an internal or external command)`)

// MissingTool returns the output line showing the command could not start
// because a program it calls is not installed, or "" otherwise. Exit status
// 127 is the shell's own code for it. Usually the project's dependencies are
// not installed where the command ran: no edit to the code can fix that, so
// the failure is the environment's.
func MissingTool(r Result) string {
	if r.Passed || r.TimedOut {
		return ""
	}
	for _, text := range []string{r.Evidence, r.Output} {
		for _, l := range strings.Split(text, "\n") {
			if l = strings.TrimSpace(l); reMissingTool.MatchString(l) {
				return clipLine(l, 160)
			}
		}
	}
	if r.ExitCode == 127 {
		return "código de saída 127 (comando não encontrado)"
	}
	return ""
}

func unreachableLine(text string) string {
	for _, l := range strings.Split(text, "\n") {
		if reUnreachable.MatchString(l) {
			return clipLine(strings.TrimSpace(l), 160)
		}
	}
	return ""
}

func clipLine(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// Summary lines test runners print at the end: Jest ("Tests: 377 failed, 6
// passed, 383 total"), Vitest ("Tests  2 failed | 30 passed (32)") and
// pytest ("== 5 failed, 10 passed in 1.2s ==").
var (
	reJestSummary   = regexp.MustCompile(`(?m)^\s*Tests:\s+(.+?)\b(\d+) total\s*$`)
	reVitestSummary = regexp.MustCompile(`(?m)^\s*Tests\s+(.+?)\((\d+)\)\s*$`)
	rePytestSummary = regexp.MustCompile(`(?m)^=+ (.*\b(?:failed|passed|error)\b.*) in [\d.]+s.*=+\s*$`)
	reCount         = regexp.MustCompile(`(\d+) (failed|passed|skipped|todo|errors?)\b`)
	reANSI          = regexp.MustCompile("\x1b\\[[0-9;]*m")
)

// FailedCases reads how many cases failed out of how many ran from the
// runner's summary at the end of the output. ok is false when no summary
// was found.
func FailedCases(output string) (failed, total int, ok bool) {
	output = reANSI.ReplaceAllString(output, "")
	count := func(text string) (f, all int) {
		for _, m := range reCount.FindAllStringSubmatch(text, -1) {
			n, _ := strconv.Atoi(m[1])
			if strings.HasPrefix(m[2], "failed") || strings.HasPrefix(m[2], "error") {
				f += n
			}
			all += n
		}
		return f, all
	}
	if m := lastMatch(reJestSummary, output); m != nil {
		f, _ := count(m[1])
		t, _ := strconv.Atoi(m[2])
		return f, t, true
	}
	if m := lastMatch(reVitestSummary, output); m != nil {
		f, _ := count(m[1])
		t, _ := strconv.Atoi(m[2])
		return f, t, true
	}
	if m := lastMatch(rePytestSummary, output); m != nil {
		f, t := count(m[1])
		return f, t, true
	}
	return 0, 0, false
}

func lastMatch(re *regexp.Regexp, s string) []string {
	all := re.FindAllStringSubmatch(s, -1)
	if len(all) == 0 {
		return nil
	}
	return all[len(all)-1]
}
