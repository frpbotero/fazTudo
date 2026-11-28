package quality

import (
	"regexp"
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
