// Package lima runs Lima's command-line tool, limactl.
package lima

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
)

const (
	program = "limactl"

	// noQuestions stops limactl from opening its interactive menu.
	noQuestions = "--tty=false"
)

// MacHostName is the name a VM uses to reach the Mac it runs on.
const MacHostName = "host.lima.internal"

// Mount makes a folder on the Mac visible in a VM. It is always read-only.
type Mount struct {
	Location   string `json:"location"`   // path on the Mac
	MountPoint string `json:"mountPoint"` // path in the VM
	Writable   bool   `json:"writable"`
}

// Size is how much of the Mac one VM may use.
type Size struct {
	CPUs      int
	MemoryGiB int
}

// Client creates and removes VMs.
type Client struct{}

// Exists reports whether Lima has a VM with this name.
func (Client) Exists(ctx context.Context, name string) (bool, error) {
	out, err := run(ctx, "list", "--quiet")
	if err != nil {
		return false, err
	}
	return slices.Contains(strings.Fields(out), name), nil
}

// Clone copies the stopped VM base to a new VM that sees only the given mount.
func (Client) Clone(ctx context.Context, base, name string, size Size, mount Mount) error {
	mounts, err := json.Marshal([]Mount{mount})
	if err != nil {
		return err
	}
	_, err = run(ctx, "clone", noQuestions,
		"--cpus", strconv.Itoa(size.CPUs),
		"--memory", strconv.Itoa(size.MemoryGiB),
		"--set", ".mounts = "+string(mounts),
		base, name)
	return err
}

// Start boots a VM and returns once Lima reports that it is running.
func (Client) Start(ctx context.Context, name string) error {
	_, err := run(ctx, "start", noQuestions, name)
	return err
}

// Delete stops a VM and removes it. Deleting a VM that does not exist is not an error.
func (Client) Delete(ctx context.Context, name string) error {
	_, err := run(ctx, "delete", "--force", noQuestions, name)
	return err
}

// run executes limactl and returns what it printed. A non-zero exit code
// becomes an error that includes limactl's own explanation.
func run(ctx context.Context, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return "", fmt.Errorf("%s %s: %w\n%s", program, args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
