// Command hub creates and kills children from the terminal. Until the parent
// agent exists, you play the parent.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"grove/internal/child"
	"grove/internal/lima"
)

const (
	createCommand = "create"
	killCommand   = "kill"

	usage = `usage, from the grove folder:
  go run ./cmd/hub create ROLE TASK GOAL
  go run ./cmd/hub kill NAME`

	rulesPath   = "rules.md"
	rolesDir    = "roles"
	childrenDir = ".grove/children"

	// timeLimit catches a VM that never finishes booting.
	timeLimit = 5 * time.Minute
)

var errUsage = errors.New(usage)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, timeLimit)
	defer cancel()

	children, err := filepath.Abs(childrenDir)
	if err != nil {
		return err
	}
	manager, err := child.NewManager(lima.Client{}, children, rulesPath, rolesDir)
	if err != nil {
		return err
	}

	switch {
	case len(args) == 4 && args[0] == createCommand:
		started := time.Now()
		name, err := manager.Create(ctx, args[1], args[2], args[3])
		if err != nil {
			return err
		}
		fmt.Printf("%s is running (took %s)\n", name, time.Since(started).Round(time.Second))
		return nil
	case len(args) == 2 && args[0] == killCommand:
		if err := manager.Kill(ctx, args[1]); err != nil {
			return err
		}
		fmt.Printf("%s is gone\n", args[1])
		return nil
	default:
		return errUsage
	}
}
