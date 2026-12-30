// Package briefing defines the folder a child reads when it starts. The hub
// writes it on the Mac, and the runner reads it in the VM.
package briefing

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// MountPoint is where every VM sees its own briefing folder.
const MountPoint = "/briefing"

const (
	rulesFile  = "rules.md"
	roleFile   = "role.md"
	taskFile   = "task.md"
	goalFile   = "goal.md"
	configFile = "config.json"
)

// Config is what the runner needs before it can talk to the hub.
type Config struct {
	Name       string `json:"name"`
	HubAddress string `json:"hub_address"`
	Token      string `json:"token"`
}

// Briefing is everything a child knows when it starts.
type Briefing struct {
	Rules, Role, Task, Goal string
	Config                  Config
}

// Write fills dir, which must exist, with one file per part.
func (b Briefing) Write(dir string) error {
	config, err := json.MarshalIndent(b.Config, "", "  ")
	if err != nil {
		return err
	}
	files := map[string]string{
		rulesFile:  b.Rules,
		roleFile:   b.Role,
		taskFile:   b.Task,
		goalFile:   b.Goal,
		configFile: string(config),
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			return fmt.Errorf("write briefing: %w", err)
		}
	}
	return nil
}

// Read loads a briefing folder.
func Read(dir string) (Briefing, error) {
	var b Briefing
	var config string
	for name, text := range map[string]*string{
		rulesFile:  &b.Rules,
		roleFile:   &b.Role,
		taskFile:   &b.Task,
		goalFile:   &b.Goal,
		configFile: &config,
	} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return Briefing{}, fmt.Errorf("read briefing: %w", err)
		}
		*text = string(data)
	}
	if err := json.Unmarshal([]byte(config), &b.Config); err != nil {
		return Briefing{}, fmt.Errorf("read briefing: %s: %w", configFile, err)
	}
	return b, nil
}
