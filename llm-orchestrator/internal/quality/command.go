// Package quality holds the deterministic checks the pipeline uses to accept
// or reject an agent's work: project commands (tests, lint, build), static
// readability and syntax checks, test traceability and input-file guards.
package quality

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"llm-orchestrator/internal/shellenv"
)

// Command is a shell command that must exit with status 0.
type Command struct {
	Name string `json:"name"`
	Run  string `json:"run"`
	// Report, when set, is the per-test report the command produces; without
	// it only the exit code says anything.
	Report *ReportSpec `json:"report,omitempty"`
	// Resource names what the command holds while it runs (a database, a
	// port): commands that share one never run at the same time.
	Resource string `json:"resource,omitempty"`
}

// Result is the outcome of one check.
type Result struct {
	Name       string `json:"name"`
	Command    string `json:"command,omitempty"`
	Passed     bool   `json:"passed"`
	ExitCode   int    `json:"exit_code"`
	TimedOut   bool   `json:"timed_out,omitempty"`
	Output     string `json:"output,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	// Evidence holds the failure lines of the whole output, which Output, a
	// tail, may have lost. Failures is what they identify.
	Evidence string    `json:"-"`
	Failures []Failure `json:"failures,omitempty"`
	// Report is what came of reading the command's report, and Cases what it
	// recorded; both stay empty for a command without one.
	Report *ReportOutcome `json:"report,omitempty"`
	Cases  []Case         `json:"cases,omitempty"`
}

// maxOutputBytes is how much of a command's output is kept: the tail, where
// test runners print failures and summaries.
const maxOutputBytes = 8 << 10

// stopGrace is how long a canceled command has to run its teardown; removing
// a Docker stack takes tens of seconds.
const stopGrace = 60 * time.Second

// pipeGrace is how long Wait outlasts the group's kill before closing the
// output pipes that an escaped process may still hold.
const pipeGrace = 5 * time.Second

// Run executes c through the shell inside dir. On timeout or cancellation the
// process group gets stopGrace to clean up and is then killed, so test runners
// leave neither Docker stacks nor browsers or dev servers behind.
func Run(ctx context.Context, dir string, c Command, timeout time.Duration) Result {
	return run(ctx, dir, c, timeout, stopGrace)
}

func run(ctx context.Context, dir string, c Command, timeout, grace time.Duration) Result {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", c.Run)
	cmd.Dir = dir
	// The login shell's PATH: a desktop app inherits a minimal one, where
	// pnpm, tsc or node installed through nvm or Homebrew are missing.
	cmd.Env = append(shellenv.Environ(), "CI=1", "NO_COLOR=1", "FORCE_COLOR=0")
	// Teardowns write to the same pipes: Wait must not close them early.
	cmd.WaitDelay = grace + pipeGrace
	finish := isolate(cmd, grace)
	defer finish()
	out := &tailBuffer{max: maxOutputBytes}
	evidence := &evidenceLog{}
	var output io.Writer = io.MultiWriter(out, evidence)
	var stdout *capBuffer
	var text *goJSONText
	if c.Report != nil && c.Report.Format == ReportGoJSON && c.Report.Path == "" {
		// Stdout and stderr now differ, so exec copies them from two
		// goroutines: the shared writers need a lock.
		output = &lockedWriter{w: output}
		stdout = &capBuffer{}
		text = &goJSONText{w: output}
		cmd.Stdout = io.MultiWriter(text, stdout)
	} else {
		cmd.Stdout = output
	}
	cmd.Stderr = output
	if c.Report != nil && c.Report.Path != "" {
		// Not every runner creates the report's folder, and a report it
		// failed to write leaves the run with nothing but the exit code.
		if p, err := reportFile(dir, c.Report.Path); err == nil {
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
		}
	}

	started := time.Now()
	err := cmd.Run()
	if text != nil {
		text.flush()
	}
	res := Result{
		Name:       c.Name,
		Command:    c.Run,
		Passed:     err == nil,
		Output:     strings.TrimSpace(out.String()),
		DurationMS: time.Since(started).Milliseconds(),
	}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.TimedOut, res.ExitCode = true, -1
	case errors.As(err, &exitErr):
		res.ExitCode = exitErr.ExitCode()
	default:
		res.ExitCode = -1
		res.Output = strings.TrimSpace(res.Output + "\n" + err.Error())
	}
	if !res.Passed && !res.TimedOut {
		res.Evidence = evidence.String()
		res.Failures = ParseFailures(c, res.Evidence)
	}
	if res.TimedOut {
		if c.Report != nil {
			res.Report = &ReportOutcome{Format: c.Report.Format, Path: c.Report.Path, Status: ReportMissing, Detail: "o comando excedeu o tempo limite"}
		}
	} else {
		readReport(dir, c, &res, started, stdout)
	}
	return res
}

// lockedWriter serializes writes from several goroutines.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// tailBuffer keeps only the last max bytes written to it.
type tailBuffer struct {
	max       int
	buf       []byte
	truncated bool
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = t.buf[over:]
		t.truncated = true
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	b := t.buf
	for len(b) > 0 && !utf8.RuneStart(b[0]) {
		b = b[1:]
	}
	if t.truncated {
		return "[… início da saída omitido]\n" + string(b)
	}
	return string(b)
}
