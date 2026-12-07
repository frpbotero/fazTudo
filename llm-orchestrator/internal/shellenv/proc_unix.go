//go:build unix

package shellenv

import (
	"bytes"
	"context"
	"os/exec"
	"syscall"
	"time"
)

// runShell runs script in an interactive login shell. The shell gets its own
// session: without a controlling terminal an interactive zsh or bash cannot
// grab the user's terminal or stop on SIGTTOU when FazTudo runs from one, and
// a timeout kills everything the rc files started. Stdin is /dev/null, so a
// prompt in an rc file reads EOF instead of waiting.
func runShell(ctx context.Context, shell, script string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, shell, "-ilc", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// Daemons started by rc files (ssh-agent, gpg-agent) may keep stdout
	// open after the shell exits: the output is complete by then.
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return out.Bytes(), err
}
