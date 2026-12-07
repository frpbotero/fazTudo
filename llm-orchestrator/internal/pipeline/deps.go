// The project's installed dependencies, which git leaves out of every
// worktree: without them each command fails with "command not found" and no
// agent can fix that by editing code.

package pipeline

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"llm-orchestrator/internal/quality"
	"llm-orchestrator/internal/workspace"
)

// installTimeout bounds one dependency install.
const installTimeout = 10 * time.Minute

// dependencyPaths lists the folders a commit must leave out, for every
// package of the checkout at dir: the installed dependencies and the per-case
// reports of the suggested checks, which are no one's change. Links to the
// base's folders are not covered by a "node_modules/" ignore rule, which only
// matches directories; the reports are left out even where the local exclude
// file could not be written.
func dependencyPaths(dir string, nested []string) []string {
	var paths []string
	for _, pkg := range quality.PackageDirs(dir, nested...) {
		for _, name := range append(slices.Clone(quality.DependencyDirs), quality.ReportDir) {
			if pkg == "." {
				paths = append(paths, name)
			} else {
				paths = append(paths, pkg+"/"+name)
			}
		}
	}
	return paths
}

// reportIgnore is the local exclude rule for the reports of every package.
const reportIgnore = "**/" + quality.ReportDir + "/"

// ignoreReports keeps the suggested checks' reports out of git in repo and
// in the repositories nested in it. A repository's exclude file serves all
// its worktrees, so git never offers a story's report as a change, nor a
// report the base's own runs leave behind.
func ignoreReports(repo string, nested []string) {
	for _, pkg := range quality.PackageDirs(repo, nested...) {
		workspace.ExcludeFromGit(filepath.Join(repo, pkg), reportIgnore)
	}
}

// prepareWorktree makes the project's dependencies available in a new
// worktree, then runs the policy's own preparation. What fails is only
// logged: the baseline then finds the commands unable to start and stops the
// story before any agent is called.
func (o *Orchestrator) prepareWorktree(ctx context.Context, ss *session, work string) {
	if ss.dry {
		return
	}
	o.provisionDeps(ctx, ss, work)
	timeout := time.Duration(ss.policy.CheckTimeoutS) * time.Second
	for _, c := range ss.policy.WorktreeSetup {
		o.logf(LevelInfo, "Preparo da worktree: %s.", c.Name)
		if r := o.runGated(ctx, ss, work, c, timeout); !r.Passed {
			o.logf(LevelWarn, "Preparo da worktree %q falhou (%s): %s.", c.Name, exitLabel(r), clipText(tail(failureText(r), 300), 200))
			return
		}
	}
}

// provisionDeps links or installs what work lacks, from the checkout the run
// started in. Before each verification it also catches a lockfile the story
// changed, which the linked folder no longer matches.
func (o *Orchestrator) provisionDeps(ctx context.Context, ss *session, work string) []quality.DepProblem {
	steps, problems := quality.Provision(ctx, cmp.Or(ss.depsFrom, ss.repo), work, quality.PackageDirs(work, nestedOf(ss)...), installTimeout)
	o.logDeps(steps, problems)
	return problems
}

func (o *Orchestrator) logDeps(steps []quality.DepStep, problems []quality.DepProblem) {
	var linked []string
	for _, s := range steps {
		switch s.Action {
		case quality.DepLinked:
			linked = append(linked, s.Dir)
		case quality.DepInstalled:
			o.logf(LevelInfo, "Dependências instaladas em %s (%s).", s.Dir, s.Detail)
		}
	}
	if len(linked) > 0 {
		o.logf(LevelInfo, "Dependências da base ligadas: %s.", strings.Join(linked, ", "))
	}
	for _, p := range problems {
		o.logf(LevelWarn, "Dependências indisponíveis em %s.", p)
	}
}

// preflightDeps makes sure, before the first story, that every package the
// project commands run in has its dependencies, installing what a lockfile
// allows. Without them the run stops at story si, before any agent: every
// verification would fail on the environment. A policy with its own worktree
// preparation is trusted to provide them.
func (o *Orchestrator) preflightDeps(ctx context.Context, ss *session, si int) bool {
	if ss.dry || len(ss.checks) == 0 {
		return true
	}
	dirs := checkDirs(ss.checks, quality.PackageDirs(ss.repo, nestedOf(ss)...))
	steps, problems := quality.Provision(ctx, ss.repo, ss.repo, dirs, installTimeout)
	o.logDeps(steps, nil)
	if ctx.Err() != nil {
		return false
	}
	if len(problems) == 0 {
		return true
	}
	if len(ss.policy.WorktreeSetup) > 0 {
		o.logDeps(nil, problems)
		return true
	}
	parts := make([]string, len(problems))
	for i, p := range problems {
		parts[i] = p.String()
	}
	o.failStoryStart(si, fmt.Errorf("%w: dependências do projeto indisponíveis (%s). Instale-as no repositório ou defina o preparo da worktree na política, e retome; nenhum agente foi chamado",
		ErrEnvironmentDown, strings.Join(parts, "; ")))
	return false
}

// checkDirs keeps the package folders some check runs in: "." for a command
// run from the root, and the folder a "cd <dir> &&" command enters.
func checkDirs(checks []quality.Command, dirs []string) []string {
	var out []string
	for _, d := range dirs {
		for _, c := range checks {
			run := strings.TrimSpace(c.Run)
			enters := strings.HasPrefix(run, "cd ")
			if d == "." && !enters || d != "." && (strings.HasPrefix(run, "cd "+d+" ") || strings.HasPrefix(run, "cd '"+d+"' ")) {
				out = append(out, d)
				break
			}
		}
	}
	return out
}

func nestedOf(ss *session) []string {
	if ss.git == nil {
		return nil
	}
	return ss.git.Nested()
}
