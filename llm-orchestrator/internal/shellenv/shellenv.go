// Package shellenv recovers the environment the user's login shell sets up,
// so project commands and agent CLIs find the tools installed through nvm,
// pnpm, Homebrew, volta, asdf or mise. A desktop app launched from Finder or
// the Dock inherits launchd's minimal PATH (/usr/bin:/bin:/usr/sbin:/sbin),
// and every check that calls pnpm, tsc or node would fail with "command not
// found" for a reason no agent can fix.
package shellenv

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// DisableEnv names the variable that turns the login shell off ("1") or, in
// tests, forces it on ("0").
const DisableEnv = "FAZTUDO_NO_LOGIN_SHELL"

// timeout bounds the login shell. Heavy rc files (oh-my-zsh, nvm, conda) take
// a few seconds on a cold start, and giving up too early costs every story of
// the run; the shell is read once, in the background where possible.
const timeout = 10 * time.Second

// extraVars are the variables, besides PATH, that version managers set and
// the tools they install read at run time (corepack's pnpm reads PNPM_HOME,
// nvm's shims read NVM_DIR). They are only filled in when the process lacks
// them, never overridden.
var extraVars = []string{
	"NVM_DIR", "NVM_BIN", "PNPM_HOME", "VOLTA_HOME", "ASDF_DIR", "ASDF_DATA_DIR",
	"MISE_DATA_DIR", "BUN_INSTALL", "PYENV_ROOT", "JAVA_HOME",
}

// Env is what reading the login shell found.
type Env struct {
	// Shell is the shell that ran; empty when Disabled.
	Shell string
	// Disabled is true when the login shell is not read: the escape hatch,
	// a test binary or Windows, whose GUI apps already get the user's PATH.
	Disabled bool
	// Err tells why the shell's environment could not be read; the PATH then
	// only gains the usual install folders.
	Err error
	// Added counts the PATH entries the process lacked when it was read.
	Added int
	// login is the shell's PATH and extra the install folders appended
	// after the process's own entries.
	login, extra string
	// vars holds extraVars as the shell set them. Read-only.
	vars map[string]string
}

var (
	mu     sync.Mutex
	cached *Env
)

// Get reads the login shell once and caches the result; concurrent callers
// wait for the first read.
func Get() Env {
	mu.Lock()
	defer mu.Unlock()
	if cached == nil {
		e := load()
		cached = &e
	}
	return *cached
}

// Reset forgets the cached result, so the next Get reads the shell again.
// Tests use it to swap the shell.
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	cached = nil
}

// Path is the PATH commands run with: the login shell's entries first, then
// the process's current ones, then the usual install folders.
func Path() string {
	return Get().pathFor(os.Getenv("PATH"))
}

// Environ is os.Environ with Path as PATH and the version managers'
// variables the process lacks.
func Environ() []string {
	return Get().apply(os.Environ())
}

// LookPath is exec.LookPath over Path.
func LookPath(name string) (string, error) {
	e := Get()
	if e.Disabled || strings.ContainsRune(name, '/') || runtime.GOOS == "windows" {
		return exec.LookPath(name)
	}
	return lookIn(name, e.pathFor(os.Getenv("PATH")))
}

// Command is exec.CommandContext with the binary found on Path and the
// environment of Environ. exec.Command alone would search the process's own
// PATH, whatever the child's Env says.
func Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	if bin, err := LookPath(name); err == nil {
		name = bin
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = Environ()
	return cmd
}

// Log reads the login shell, if not read yet, and reports the outcome
// without the PATH itself, which names the user's folders.
func Log(logger *slog.Logger) {
	e := Get()
	switch {
	case e.Disabled:
		logger.Debug("ambiente do shell de login desativado", "variavel", DisableEnv)
	case e.Err != nil:
		logger.Warn("PATH do shell de login não carregado; comandos usam o PATH atual", "shell", e.Shell, "err", e.Err, "entradas_novas", e.Added)
	default:
		logger.Info("PATH do shell de login carregado", "shell", e.Shell, "entradas_novas", e.Added)
	}
}

func load() Env {
	if disabled() {
		return Env{Disabled: true}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return resolve(ctx, loginShell(), os.Environ(), runShell, installDirs())
}

// disabled honours DisableEnv. A test binary never reads the developer's
// shell unless the test opts in with "0", so results do not depend on rc
// files.
func disabled() bool {
	if runtime.GOOS == "windows" {
		return true
	}
	switch os.Getenv(DisableEnv) {
	case "1", "true":
		return true
	case "0", "false":
		return false
	}
	return testing.Testing()
}

func loginShell() string {
	if s := os.Getenv("SHELL"); s != "" {
		return s
	}
	if runtime.GOOS == "darwin" {
		return "/bin/zsh"
	}
	return "/bin/bash"
}

// installDirs are where installers put binaries without touching rc files
// (Homebrew, npm's prefix, Claude Code's local install): the PATH falls back
// on them when the shell cannot be read.
func installDirs() string {
	home, _ := os.UserHomeDir()
	var dirs []string
	for _, dir := range []string{
		"/opt/homebrew/bin", "/usr/local/bin",
		filepath.Join(home, ".local", "bin"),
		filepath.Join(home, ".npm-global", "bin"),
		filepath.Join(home, ".claude", "local"),
	} {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			dirs = append(dirs, dir)
		}
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

// shellRunner runs script in shell as an interactive login shell and returns
// its standard output, even when it fails.
type shellRunner func(ctx context.Context, shell, script string) ([]byte, error)

// resolve runs the login shell and builds the Env against environ, the
// process's environment.
func resolve(ctx context.Context, shell string, environ []string, run shellRunner, extra string) Env {
	e := Env{Shell: shell, extra: extra}
	// A nonce keeps rc output from ever looking like the markers.
	nonce := rand.Text()
	begin, end := "__FAZTUDO_ENV_"+nonce+"__", "__FAZTUDO_END_"+nonce+"__"
	// /usr/bin/env, not env: rc files may alias or wrap commands. The script
	// is valid in sh, bash, zsh and fish.
	out, err := run(ctx, shell, "echo "+begin+"; /usr/bin/env; echo "+end)
	if vars, ok := parse(out, begin, end); ok {
		e.login = vars["PATH"]
		for _, name := range extraVars {
			if v := vars[name]; v != "" && lookup(environ, name) == "" {
				if e.vars == nil {
					e.vars = map[string]string{}
				}
				e.vars[name] = v
			}
		}
	} else {
		switch {
		case ctx.Err() != nil:
			e.Err = errors.New(shell + " não terminou a tempo")
		case err != nil:
			e.Err = fmt.Errorf("%s: %w", shell, err)
		default:
			e.Err = errors.New(shell + " não imprimiu o ambiente")
		}
	}
	current := lookup(environ, "PATH")
	have := map[string]bool{}
	for _, dir := range filepath.SplitList(current) {
		have[dir] = true
	}
	for _, dir := range filepath.SplitList(e.pathFor(current)) {
		if !have[dir] {
			e.Added++
		}
	}
	return e
}

// parse reads the environment printed between the begin and end lines; rc
// files may print anything before and after it.
func parse(out []byte, begin, end string) (map[string]string, bool) {
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var vars map[string]string
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		switch {
		case vars == nil && line == begin:
			vars = map[string]string{}
		case vars == nil:
		case line == end:
			return vars, true
		default:
			// Lines without "=" continue a multi-line value: skip them. The
			// first definition wins, as continuation lines come after it.
			if name, value, ok := strings.Cut(line, "="); ok {
				if _, seen := vars[name]; !seen {
					vars[name] = value
				}
			}
		}
	}
	return nil, false
}

func (e Env) pathFor(current string) string {
	if e.Disabled {
		return current
	}
	return mergePath(e.login, current, e.extra)
}

// apply rewrites environ with the merged PATH and the missing variables. It
// looks at environ as it is now, so a PATH set after the shell was read
// still counts.
func (e Env) apply(environ []string) []string {
	if e.Disabled {
		return environ
	}
	out := make([]string, 0, len(environ)+len(e.vars)+1)
	for _, kv := range environ {
		if !strings.HasPrefix(kv, "PATH=") {
			out = append(out, kv)
		}
	}
	if path := e.pathFor(lookup(environ, "PATH")); path != "" {
		out = append(out, "PATH="+path)
	}
	names := make([]string, 0, len(e.vars))
	for name := range e.vars {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if lookup(environ, name) == "" {
			out = append(out, name+"="+e.vars[name])
		}
	}
	return out
}

// mergePath joins PATH lists in order, dropping duplicates and empty entries.
func mergePath(lists ...string) string {
	seen := map[string]bool{}
	var dirs []string
	for _, list := range lists {
		for _, dir := range filepath.SplitList(list) {
			if dir == "" || seen[dir] {
				continue
			}
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

// lookup returns the last value of name in environ, as the OS would use it.
func lookup(environ []string, name string) string {
	for i := len(environ) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(environ[i], name+"="); ok {
			return v
		}
	}
	return ""
}

// lookIn finds an executable named name in the absolute directories of path.
// Relative entries are skipped, as exec.LookPath refuses their results.
func lookIn(name, path string) (string, error) {
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		file := filepath.Join(dir, name)
		if info, err := os.Stat(file); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return file, nil
		}
	}
	return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
}
