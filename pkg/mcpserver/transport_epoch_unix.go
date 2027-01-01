//go:build unix

package mcpserver

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func leasedCommand(ctx context.Context, command string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, command, args...)
	// A launcher can start the connector as a child instead of replacing
	// itself. Give the helper its own group so the lease covers both.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	return cmd
}
