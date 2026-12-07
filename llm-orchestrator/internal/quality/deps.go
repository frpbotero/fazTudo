package quality

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// DependencyDirs are the git-ignored folders package managers install into.
// A fresh worktree has none of them.
var DependencyDirs = []string{"node_modules", ".venv", "venv"}

// nodeLocks pin a Node package's dependencies; two checkouts with the same
// bytes in all of them install the same tree.
var nodeLocks = []string{"package-lock.json", "npm-shrinkwrap.json", "pnpm-lock.yaml", "yarn.lock", "bun.lockb", "bun.lock"}

// PackageDirs lists where a repository keeps packages, relative to root: the
// root itself, its first-level directories and the nested repositories. They
// are the folders Suggest builds commands for, so the commands and the
// dependencies they need always agree on where packages live.
func PackageDirs(root string, nested ...string) []string {
	dirs := []string{"."}
	if entries, err := os.ReadDir(root); err == nil {
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") && !skipDirs[e.Name()] {
				dirs = append(dirs, e.Name())
			}
		}
	}
	for _, n := range nested {
		if !slices.Contains(dirs, n) {
			dirs = append(dirs, n)
		}
	}
	return dirs
}

// Provisioning outcomes.
const (
	DepLinked    = "linked"
	DepInstalled = "installed"
)

// DepStep is what Provision did for one dependency folder.
type DepStep struct {
	// Dir is the dependency folder, relative to the work tree.
	Dir    string
	Action string
	Detail string
}

// DepProblem is a package whose dependencies could not be made available.
type DepProblem struct {
	// Dir is the package folder, relative to the work tree.
	Dir    string
	Reason string
}

func (p DepProblem) String() string { return p.Dir + ": " + p.Reason }

// Provision makes the dependencies of every package in dirs available in
// work, the way the project commands will look for them:
//
//  1. already there: kept;
//  2. installed in base with the same lockfiles: linked, which costs nothing;
//  3. otherwise installed from the lockfile, without lifecycle scripts, since
//     a postinstall is code the branch may have changed;
//  4. otherwise reported.
//
// A link whose lockfile no longer matches base (the story added a package)
// is replaced by an install. A package that declares no dependencies needs
// nothing, and one without a lockfile of its own is covered by the root's
// node_modules (npm, yarn and pnpm workspaces hoist there). base may be work
// itself: then nothing is linked and only what is missing is installed.
func Provision(ctx context.Context, base, work string, dirs []string, timeout time.Duration) ([]DepStep, []DepProblem) {
	var steps []DepStep
	var problems []DepProblem
	rootReady := false
	for _, dir := range dirs {
		step, problem, ready := provisionNode(ctx, base, work, dir, rootReady, timeout)
		if dir == "." {
			rootReady = ready
		}
		if step != nil {
			steps = append(steps, *step)
		}
		if problem != nil {
			problems = append(problems, *problem)
		}
		for _, name := range []string{".venv", "venv"} {
			step, problem := provisionPython(ctx, base, work, dir, name, timeout)
			if step != nil {
				steps = append(steps, *step)
			}
			if problem != nil {
				problems = append(problems, *problem)
			}
		}
	}
	return steps, problems
}

// MissingDeps reports, without changing anything, the Node packages of dirs
// that declare dependencies but have none installed in root. installable
// tells whether a lockfile lets Provision install them.
func MissingDeps(root string, dirs []string) (missing []DepProblem, installable []bool) {
	rootReady := false
	for _, dir := range dirs {
		pkg := filepath.Join(root, dir)
		if !exists(filepath.Join(pkg, "package.json")) {
			continue
		}
		has := isDir(filepath.Join(pkg, "node_modules"))
		if dir == "." {
			rootReady = has
		}
		if has || !declaresDeps(filepath.Join(pkg, "package.json")) || dir != "." && rootReady && nodeInstall(pkg) == "" {
			continue
		}
		reason := "dependências não instaladas (sem node_modules)"
		if nodeInstall(pkg) == "" {
			reason = "sem node_modules e sem lockfile para instalar"
		}
		missing = append(missing, DepProblem{Dir: dir, Reason: reason})
		installable = append(installable, nodeInstall(pkg) != "")
	}
	return missing, installable
}

// provisionNode handles a package's node_modules. ready reports that the
// package has its dependencies, which covers the packages below the root.
func provisionNode(ctx context.Context, base, work, dir string, rootReady bool, timeout time.Duration) (*DepStep, *DepProblem, bool) {
	pkg := filepath.Join(work, dir)
	if !exists(filepath.Join(pkg, "package.json")) {
		return nil, nil, false
	}
	rel := slashJoin(dir, "node_modules")
	target := filepath.Join(pkg, "node_modules")
	from := filepath.Join(base, dir)
	src := filepath.Join(from, "node_modules")
	shared := !samePath(base, work)
	detail := ""
	if fi, err := os.Lstat(target); err == nil {
		if fi.Mode()&os.ModeSymlink == 0 {
			return nil, nil, true
		}
		_, broken := os.Stat(target)
		link, _ := os.Readlink(target)
		stale := shared && link == src && !sameFiles(from, pkg, nodeLocks)
		if broken == nil && !stale {
			return nil, nil, true
		}
		if err := os.Remove(target); err != nil {
			return nil, &DepProblem{Dir: dir, Reason: "não foi possível trocar o link de node_modules: " + err.Error()}, false
		}
		if stale {
			detail = "o lockfile mudou em relação à base"
		}
	}
	if !declaresDeps(filepath.Join(pkg, "package.json")) {
		return nil, nil, false
	}
	install := nodeInstall(pkg)
	if dir != "." && rootReady && install == "" {
		return nil, nil, true
	}
	if shared && isDir(src) && sameFiles(from, pkg, nodeLocks) {
		if err := os.Symlink(src, target); err == nil {
			return &DepStep{Dir: rel, Action: DepLinked}, nil, true
		}
	}
	if install == "" {
		return nil, &DepProblem{Dir: dir, Reason: "sem node_modules na base e sem lockfile para instalar"}, false
	}
	if problem := runInstall(ctx, pkg, install, target, timeout); problem != "" {
		return nil, &DepProblem{Dir: dir, Reason: problem}, false
	}
	return &DepStep{Dir: rel, Action: DepInstalled, Detail: joinDetail(install, detail)}, nil, true
}

// provisionPython links a virtual environment base has, and creates a
// missing .venv with uv when the package pins one with uv.lock. A missing
// one is never a problem: the interpreter may live elsewhere.
func provisionPython(ctx context.Context, base, work, dir, name string, timeout time.Duration) (*DepStep, *DepProblem) {
	target := filepath.Join(work, dir, name)
	if _, err := os.Lstat(target); err == nil {
		return nil, nil
	}
	rel := slashJoin(dir, name)
	src := filepath.Join(base, dir, name)
	if !samePath(base, work) && isDir(src) {
		if err := os.Symlink(src, target); err == nil {
			return &DepStep{Dir: rel, Action: DepLinked}, nil
		}
	}
	pkg := filepath.Join(work, dir)
	if name != ".venv" || !exists(filepath.Join(pkg, "uv.lock")) {
		return nil, nil
	}
	const install = "uv sync --frozen"
	if problem := runInstall(ctx, pkg, install, target, timeout); problem != "" {
		return nil, &DepProblem{Dir: dir, Reason: problem}
	}
	return &DepStep{Dir: rel, Action: DepInstalled, Detail: install}, nil
}

// runInstall runs a fixed install command in pkg and returns why it failed,
// or "". A failed install leaves a partial tree that the next run would take
// for a complete one, so it is removed.
func runInstall(ctx context.Context, pkg, install, target string, timeout time.Duration) string {
	r := Run(ctx, pkg, Command{Name: "dependências", Run: install}, timeout)
	if r.Passed {
		return ""
	}
	_ = os.RemoveAll(target)
	switch {
	case r.TimedOut:
		return "`" + install + "` excedeu o tempo limite"
	case MissingTool(r) != "":
		return "`" + install + "` não pôde rodar: " + MissingTool(r)
	}
	return "`" + install + "` falhou: " + lastLine(r.Output)
}

// nodeInstall is the install command a package's lockfile calls for, or ""
// without a lockfile. The lockfile is never rewritten.
func nodeInstall(pkg string) string {
	has := func(name string) bool { return exists(filepath.Join(pkg, name)) }
	switch {
	case has("pnpm-lock.yaml"):
		return "pnpm install --frozen-lockfile --ignore-scripts"
	case has("yarn.lock"):
		return "yarn install --frozen-lockfile --ignore-scripts"
	case has("bun.lockb") || has("bun.lock"):
		return "bun install --frozen-lockfile --ignore-scripts"
	case has("package-lock.json") || has("npm-shrinkwrap.json"):
		return "npm ci --ignore-scripts --no-audit --no-fund"
	}
	return ""
}

// declaresDeps reports whether a package.json lists any dependency.
func declaresDeps(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var pkg struct {
		Deps     map[string]any `json:"dependencies"`
		Dev      map[string]any `json:"devDependencies"`
		Optional map[string]any `json:"optionalDependencies"`
	}
	if json.Unmarshal(data, &pkg) != nil {
		return true // unreadable: assume it needs them, as npm would
	}
	return len(pkg.Deps)+len(pkg.Dev)+len(pkg.Optional) > 0
}

// sameFiles reports whether each named file has the same bytes in both
// folders, or is missing from both.
func sameFiles(a, b string, names []string) bool {
	for _, name := range names {
		x, errA := os.ReadFile(filepath.Join(a, name))
		y, errB := os.ReadFile(filepath.Join(b, name))
		if (errA == nil) != (errB == nil) || !bytes.Equal(x, y) {
			return false
		}
	}
	return true
}

func samePath(a, b string) bool {
	if x, err := filepath.EvalSymlinks(a); err == nil {
		a = x
	}
	if y, err := filepath.EvalSymlinks(b); err == nil {
		b = y
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func slashJoin(dir, name string) string {
	if dir == "." {
		return name
	}
	return filepath.ToSlash(filepath.Join(dir, name))
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return clipLine(strings.TrimSpace(lines[len(lines)-1]), 160)
}

func joinDetail(a, b string) string {
	if b == "" {
		return a
	}
	return a + "; " + b
}
