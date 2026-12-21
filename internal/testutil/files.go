// Package testutil contains filesystem helpers shared by tests.
package testutil

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ClaudeProjectSlug returns Claude Code's projects directory name for a path.
func ClaudeProjectSlug(path string) string {
	absolute, err := filepath.Abs(path)
	if err == nil {
		path = absolute
	}
	return strings.Map(func(char rune) rune {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' {
			return char
		}
		return '-'
	}, path)
}

// SnapshotFiles reads every file below root and keys the contents by relative path.
func SnapshotFiles(root string) (map[string][]byte, error) {
	snapshot := make(map[string][]byte)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return fmt.Errorf("relative path for %s: %w", path, err)
		}
		snapshot[relative] = contents
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("snapshot files under %s: %w", root, err)
	}
	return snapshot, nil
}
