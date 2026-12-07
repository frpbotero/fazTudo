package shellenv

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeShell writes an executable script that stands in for the user's login
// shell: it prints rc noise, prepends dirs to PATH, exports NVM_DIR and runs
// the script it is given, as `$SHELL -ilc script` would.
func fakeShell(t *testing.T, dirs ...string) string {
	t.Helper()
	shell := filepath.Join(t.TempDir(), "fakesh")
	body := "#!/bin/sh\n" +
		"echo 'Bem-vindo! rc barulhento'\n" +
		"echo 'PATH=/noise/before:/marker' \n" +
		`PATH="` + strings.Join(dirs, ":") + `:$PATH"; export PATH` + "\n" +
		"NVM_DIR=/fake/nvm; export NVM_DIR\n" +
		`eval "$2"` + "\n" +
		"echo 'PATH=/noise/after'\n"
	if err := os.WriteFile(shell, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return shell
}

func TestParseIgnoresRCNoiseAroundTheMarkers(t *testing.T) {
	out := "Last login: today\n" +
		"echo __B__; /usr/bin/env; echo __E__\n" + // a shell echoing its input
		"__B__\r\n" +
		"PATH=/login/bin:/usr/bin\n" +
		"MULTI=first line\n" +
		"second line without equals\n" +
		"PATH=/must/not/win\n" +
		"__E__\n" +
		"bye\n"
	vars, ok := parse([]byte(out), "__B__", "__E__")
	if !ok || vars["PATH"] != "/login/bin:/usr/bin" || vars["MULTI"] != "first line" {
		t.Fatalf("parse = %v, %v", vars, ok)
	}
	if _, ok := parse([]byte("__B__\nPATH=/x\n"), "__B__", "__E__"); ok {
		t.Fatal("output cut before the end marker must not be trusted")
	}
}

func TestResolvePutsLoginPathFirstAndKeepsCurrentEntries(t *testing.T) {
	run := func(ctx context.Context, shell, script string) ([]byte, error) {
		fields := strings.Fields(script)
		begin, end := strings.TrimSuffix(fields[1], ";"), fields[len(fields)-1]
		return []byte("noise\n" + begin + "\nPATH=/login/bin:/usr/bin\nNVM_DIR=/nvm\nPNPM_HOME=/shell/pnpm\n" + end + "\n"), nil
	}
	environ := []string{"HOME=/h", "PATH=/usr/bin:/bin:/usr/bin", "PNPM_HOME=/mine"}
	e := resolve(context.Background(), "/bin/fake", environ, run, "/extra:/bin")
	if e.Err != nil {
		t.Fatal(e.Err)
	}
	if got, want := e.pathFor("/usr/bin:/bin"), "/login/bin:/usr/bin:/bin:/extra"; got != want {
		t.Fatalf("path = %q, want %q", got, want)
	}
	if e.Added != 2 {
		t.Fatalf("Added = %d, want 2 (/login/bin and /extra)", e.Added)
	}
	got := e.apply(environ)
	want := []string{"HOME=/h", "PNPM_HOME=/mine", "PATH=/login/bin:/usr/bin:/bin:/extra", "NVM_DIR=/nvm"}
	if !slices.Equal(got, want) {
		t.Fatalf("apply = %q, want %q (existing variables are never overridden)", got, want)
	}
}

func TestResolveRunsTheShellAndSurvivesNoisyRCFiles(t *testing.T) {
	shell := fakeShell(t, "/login/one", "/login/two")
	e := resolve(context.Background(), shell, []string{"PATH=/usr/bin:/bin"}, runShell, "")
	if e.Err != nil {
		t.Fatal(e.Err)
	}
	path := e.pathFor("/usr/bin:/bin")
	if !strings.HasPrefix(path, "/login/one:/login/two:") || strings.Contains(path, "noise") {
		t.Fatalf("path = %q", path)
	}
	if e.vars["NVM_DIR"] != "/fake/nvm" {
		t.Fatalf("vars = %v", e.vars)
	}
}

func TestResolveGivesUpOnAShellThatHangs(t *testing.T) {
	shell := filepath.Join(t.TempDir(), "slowsh")
	// The background child keeps stdout open: only killing the group ends it.
	if err := os.WriteFile(shell, []byte("#!/bin/sh\nsleep 30 &\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	e := resolve(ctx, shell, []string{"PATH=/usr/bin:/bin"}, runShell, "/extra")
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("resolve took %s", elapsed)
	}
	if e.Err == nil || !strings.Contains(e.Err.Error(), "não terminou") {
		t.Fatalf("Err = %v", e.Err)
	}
	// The current PATH still holds, plus the install folders.
	if got := e.pathFor("/usr/bin:/bin"); got != "/usr/bin:/bin:/extra" {
		t.Fatalf("path = %q", got)
	}
}

func TestResolveReportsAShellThatFails(t *testing.T) {
	e := resolve(context.Background(), filepath.Join(t.TempDir(), "missing"), []string{"PATH=/bin"}, runShell, "")
	if e.Err == nil {
		t.Fatal("a missing shell must be reported")
	}
	if got := e.pathFor("/bin"); got != "/bin" {
		t.Fatalf("path = %q", got)
	}
}

func TestDisableEnvTurnsTheShellOff(t *testing.T) {
	t.Setenv("SHELL", fakeShell(t, "/login/bin"))
	t.Setenv(DisableEnv, "1")
	Reset()
	t.Cleanup(Reset)
	if e := Get(); !e.Disabled {
		t.Fatalf("Get = %+v, want disabled", e)
	}
	if got := Path(); got != os.Getenv("PATH") {
		t.Fatalf("Path = %q, want the process PATH", got)
	}
	if !slices.Equal(Environ(), os.Environ()) {
		t.Fatal("Environ must be the process environment when disabled")
	}
}

func TestTestBinariesSkipTheShellUnlessForced(t *testing.T) {
	t.Setenv(DisableEnv, "")
	Reset()
	t.Cleanup(Reset)
	if !Get().Disabled {
		t.Fatal("tests must not read the developer's shell by default")
	}
}

func TestGetUsesTheLoginShellForLookPathAndEnviron(t *testing.T) {
	bin := t.TempDir()
	tool := filepath.Join(bin, "faztudo-fake-tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", fakeShell(t, bin))
	t.Setenv(DisableEnv, "0")
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("NVM_DIR", "")
	Reset()
	t.Cleanup(Reset)

	if e := Get(); e.Err != nil || e.Added < 1 {
		t.Fatalf("Get = %+v", e)
	}
	if got, err := LookPath("faztudo-fake-tool"); err != nil || got != tool {
		t.Fatalf("LookPath = %q, %v", got, err)
	}
	env := Environ()
	if !slices.Contains(env, "NVM_DIR=/fake/nvm") {
		t.Fatalf("Environ lacks NVM_DIR: %q", env)
	}
	out, err := Command(context.Background(), "faztudo-fake-tool").Output()
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("Command = %q, %v", out, err)
	}
	// A PATH set after the shell was read still counts.
	t.Setenv("PATH", "/later")
	if p := Path(); !strings.HasPrefix(p, bin+":") || !strings.Contains(p, ":/later") {
		t.Fatalf("Path = %q", p)
	}
}

func TestMergePathKeepsOrderAndDropsDuplicates(t *testing.T) {
	if got, want := mergePath("/a:/b", "/b::/c", "/a:/d"), "/a:/b:/c:/d"; got != want {
		t.Fatalf("mergePath = %q, want %q", got, want)
	}
}

func TestLookInSkipsRelativeDirsAndNonExecutables(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "plain"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := lookIn("plain", dir); err == nil {
		t.Fatal("a file without the executable bit must not be found")
	}
	if _, err := lookIn("sh", "bin:relative"); err == nil {
		t.Fatal("relative PATH entries must be skipped")
	}
	if got, err := lookIn("sh", "relative:/bin"); err != nil || got != "/bin/sh" {
		t.Fatalf("lookIn = %q, %v", got, err)
	}
}
