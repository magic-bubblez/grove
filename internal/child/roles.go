package child

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const roleExtension = ".md"

var roleName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// loadRoles reads every role file in dir. The file name without its extension
// is the role's name: researcher.md is the role "researcher".
func loadRoles(dir string) (map[string]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read roles: %w", err)
	}
	roles := make(map[string]string)
	for _, entry := range entries {
		name, isRole := strings.CutSuffix(entry.Name(), roleExtension)
		if entry.IsDir() || !isRole {
			continue
		}
		if !roleName.MatchString(name) {
			return nil, fmt.Errorf("role file %q: use lowercase letters, digits and hyphens", entry.Name())
		}
		text, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("read roles: %w", err)
		}
		roles[name] = string(text)
	}
	return roles, nil
}
