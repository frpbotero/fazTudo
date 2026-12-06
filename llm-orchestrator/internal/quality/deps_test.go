package quality

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const withDeps = `{"name":"api","scripts":{"lint":"eslint ."},"devDependencies":{"eslint":"9.0.0"}}`

// fakeNpm puts on PATH an npm that "installs" by creating node_modules, and
// fails when the package folder holds a file named fail.
func fakeNpm(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\nmkdir -p node_modules/.bin\necho \"$@\" > node_modules/.args\n[ -f fail ] && { echo 'npm error ERESOLVE' >&2; exit 1; }\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func provision(t *testing.T, base, work string) ([]DepStep, []DepProblem) {
	t.Helper()
	return Provision(context.Background(), base, work, PackageDirs(work), time.Minute)
}

func TestPackageDirsAreTheFoldersSuggestLooksAt(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"api", "front", ".github", "node_modules", "dist"} {
		write(t, root, d+"/x", "")
	}
	got := PackageDirs(root, "libs/core")
	want := []string{".", "api", "front", "libs/core"}
	if !slices.Equal(got, want) {
		t.Fatalf("PackageDirs = %v, want %v", got, want)
	}
}

// The MiseOS case: a monorepo whose packages are plain folders, installed in
// the checkout the run started from. Each worktree links them.
func TestProvisionLinksTheBaseDependenciesOfEveryPackage(t *testing.T) {
	base, work := t.TempDir(), t.TempDir()
	for _, root := range []string{base, work} {
		write(t, root, "api/package.json", withDeps)
		write(t, root, "api/package-lock.json", `{"lockfileVersion":3}`)
		write(t, root, "front/package.json", withDeps)
	}
	write(t, base, "api/node_modules/.bin/eslint", "")
	write(t, base, "front/node_modules/.bin/ng", "")

	steps, problems := provision(t, base, work)

	if len(problems) != 0 || len(steps) != 2 || steps[0].Dir != "api/node_modules" || steps[0].Action != DepLinked {
		t.Fatalf("steps = %+v, problems = %+v", steps, problems)
	}
	if _, err := os.Stat(filepath.Join(work, "api/node_modules/.bin/eslint")); err != nil {
		t.Fatalf("eslint not reachable in the worktree: %v", err)
	}
	if steps, problems := provision(t, base, work); len(steps)+len(problems) != 0 {
		t.Fatalf("a second pass must keep the links: %+v %+v", steps, problems)
	}
}

func TestProvisionInstallsWhenTheLockfileDiffersFromTheBase(t *testing.T) {
	fakeNpm(t)
	base, work := t.TempDir(), t.TempDir()
	write(t, base, "package.json", withDeps)
	write(t, base, "package-lock.json", `{"v":1}`)
	write(t, base, "node_modules/.bin/eslint", "")
	write(t, work, "package.json", withDeps)
	write(t, work, "package-lock.json", `{"v":1}`)
	if steps, _ := provision(t, base, work); len(steps) != 1 || steps[0].Action != DepLinked {
		t.Fatalf("steps = %+v", steps)
	}

	// The story adds a package: the linked tree no longer matches.
	write(t, work, "package-lock.json", `{"v":2}`)
	steps, problems := provision(t, base, work)

	if len(problems) != 0 || len(steps) != 1 || steps[0].Action != DepInstalled || !strings.Contains(steps[0].Detail, "lockfile mudou") {
		t.Fatalf("steps = %+v, problems = %+v", steps, problems)
	}
	fi, err := os.Lstat(filepath.Join(work, "node_modules"))
	if err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("node_modules must be the worktree's own now: %v %v", fi, err)
	}
	args, _ := os.ReadFile(filepath.Join(work, "node_modules/.args"))
	if !strings.Contains(string(args), "ci --ignore-scripts") {
		t.Errorf("npm args = %q", args)
	}
	if _, err := os.Stat(filepath.Join(base, "node_modules/.args")); err == nil {
		t.Error("the install went into the base checkout")
	}
}

func TestProvisionReportsWhatItCannotInstall(t *testing.T) {
	fakeNpm(t)
	base, work := t.TempDir(), t.TempDir()
	write(t, work, "api/package.json", withDeps)                               // no lockfile, nothing in the base
	write(t, work, "front/package.json", withDeps)                             // the install fails
	write(t, work, "front/package-lock.json", `{}`)                            //
	write(t, work, "front/fail", "")                                           //
	write(t, work, "agent/package.json", `{"scripts":{"test":"node --test"}}`) // needs nothing

	steps, problems := provision(t, base, work)

	if len(steps) != 0 || len(problems) != 2 {
		t.Fatalf("steps = %+v, problems = %+v", steps, problems)
	}
	if problems[0].Dir != "api" || !strings.Contains(problems[0].Reason, "sem lockfile") {
		t.Errorf("api: %+v", problems[0])
	}
	if problems[1].Dir != "front" || !strings.Contains(problems[1].Reason, "ERESOLVE") {
		t.Errorf("front: %+v", problems[1])
	}
	if _, err := os.Stat(filepath.Join(work, "front/node_modules")); err == nil {
		t.Error("a failed install must not leave a partial node_modules behind")
	}
}

// npm, yarn and pnpm workspaces install once at the root and hoist there: a
// package without a lockfile of its own is covered by it.
func TestPackagesOfAWorkspaceAreCoveredByTheRoot(t *testing.T) {
	base, work := t.TempDir(), t.TempDir()
	for _, root := range []string{base, work} {
		write(t, root, "package.json", `{"workspaces":["api"],"devDependencies":{"turbo":"2"}}`)
		write(t, root, "package-lock.json", `{}`)
		write(t, root, "api/package.json", withDeps)
	}
	write(t, base, "node_modules/.bin/eslint", "")

	steps, problems := provision(t, base, work)

	if len(problems) != 0 || len(steps) != 1 || steps[0].Dir != "node_modules" {
		t.Fatalf("steps = %+v, problems = %+v", steps, problems)
	}
}

func TestProvisionInPlaceInstallsOnlyWhatIsMissing(t *testing.T) {
	fakeNpm(t)
	repo := t.TempDir()
	write(t, repo, "api/package.json", withDeps)
	write(t, repo, "api/package-lock.json", `{}`)
	write(t, repo, "front/package.json", withDeps)
	write(t, repo, "front/package-lock.json", `{}`)
	write(t, repo, "front/node_modules/.bin/ng", "")

	steps, problems := provision(t, repo, repo)

	if len(problems) != 0 || len(steps) != 1 || steps[0].Dir != "api/node_modules" || steps[0].Action != DepInstalled {
		t.Fatalf("steps = %+v, problems = %+v", steps, problems)
	}
}

func TestMissingDepsChangesNothing(t *testing.T) {
	repo := t.TempDir()
	write(t, repo, "api/package.json", withDeps)
	write(t, repo, "api/package-lock.json", `{}`)
	write(t, repo, "web/package.json", withDeps)
	write(t, repo, "agent/package.json", `{"name":"agent"}`)

	missing, installable := MissingDeps(repo, PackageDirs(repo))

	if len(missing) != 2 || missing[0].Dir != "api" || !installable[0] || missing[1].Dir != "web" || installable[1] {
		t.Fatalf("missing = %+v, installable = %v", missing, installable)
	}
	if _, err := os.Stat(filepath.Join(repo, "api/node_modules")); err == nil {
		t.Fatal("MissingDeps must not install")
	}
}
