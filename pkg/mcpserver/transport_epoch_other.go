//go:build !unix

package mcpserver

import (
	"context"
	"os/exec"
)

func leasedCommand(ctx context.Context, command string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, command, args...)
}
