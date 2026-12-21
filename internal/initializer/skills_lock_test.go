package initializer

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReadSkillsLockImportsOnlyStringRecordsFromLegacyFile(t *testing.T) {
	root := t.TempDir()
	contents := []byte(`{"version":2,"skills":{"kept":"old-hash","empty":"","object":{"source":"external"},"number":3,"boolean":false,"null":null}}`)
	if err := os.WriteFile(filepath.Join(root, legacySkillsLockRelativePath), contents, 0o644); err != nil {
		t.Fatal(err)
	}

	lock, exists, err := readSkillsLock(root)
	if err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("legacy lock was reported as the syl-owned lock")
	}
	want := map[string]string{"kept": "old-hash", "empty": ""}
	if lock.Version != 1 || len(lock.Skills) != len(want) {
		t.Fatalf("legacy lock = %#v, want version 1 and only string records %#v", lock, want)
	}
	for name, hash := range want {
		if lock.Skills[name] != hash {
			t.Errorf("legacy record %q = %q, want %q", name, lock.Skills[name], hash)
		}
	}
}

func TestReadSkillsLockValidatesSylFileAndNamesEachPath(t *testing.T) {
	for _, test := range []struct {
		name        string
		path        string
		prepare     func(*testing.T, string)
		wantInError string
	}{
		{name: "invalid json", path: skillsLockRelativePath, prepare: lockFileWithContents("not json"), wantInError: skillsLockRelativePath},
		{name: "unsupported version", path: skillsLockRelativePath, prepare: lockFileWithContents(`{"version":2,"skills":{}}`), wantInError: skillsLockRelativePath},
		{name: "external record", path: skillsLockRelativePath, prepare: lockFileWithContents(`{"version":1,"skills":{"skill":{"source":"external"}}}`), wantInError: skillsLockRelativePath},
		{name: "directory", path: skillsLockRelativePath, prepare: lockFileAsDirectory, wantInError: skillsLockRelativePath},
		{name: "symlink", path: skillsLockRelativePath, prepare: lockFileAsSymlink, wantInError: skillsLockRelativePath},
		{name: "invalid legacy json", path: legacySkillsLockRelativePath, prepare: lockFileWithContents("not json"), wantInError: legacySkillsLockRelativePath},
		{name: "legacy directory", path: legacySkillsLockRelativePath, prepare: lockFileAsDirectory, wantInError: legacySkillsLockRelativePath},
		{name: "legacy symlink", path: legacySkillsLockRelativePath, prepare: lockFileAsSymlink, wantInError: legacySkillsLockRelativePath},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			test.prepare(t, filepath.Join(root, filepath.FromSlash(test.path)))
			if _, _, err := readSkillsLock(root); err == nil || !strings.Contains(err.Error(), test.wantInError) {
				t.Fatalf("readSkillsLock() error = %v, want path %q", err, test.wantInError)
			}
		})
	}
}

func TestReadSkillsLockIgnoresValidLegacyDocumentsWithoutSkillObjects(t *testing.T) {
	for _, contents := range [][]byte{
		[]byte(`{"version":2,"skills":[]}`),
		[]byte(`[]`),
		[]byte(`null`),
	} {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, legacySkillsLockRelativePath), contents, 0o644); err != nil {
			t.Fatal(err)
		}
		lock, exists, err := readSkillsLock(root)
		if err != nil || exists || lock.Version != 1 || len(lock.Skills) != 0 {
			t.Fatalf("readSkillsLock() = (%#v, %t, %v), want empty version 1 lock", lock, exists, err)
		}
	}
}

func lockFileWithContents(contents string) func(*testing.T, string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func lockFileAsDirectory(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func lockFileAsSymlink(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", path); err != nil {
		t.Fatal(err)
	}
}

func TestReadSkillsLockReportsInvalidProjectRoot(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "project-root")
	if err := os.WriteFile(file, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readSkillsLock(file); err == nil || !strings.Contains(err.Error(), skillsLockRelativePath) {
		t.Fatalf("readSkillsLock() error = %v, want path %q", err, skillsLockRelativePath)
	}
}

func TestReadSkillsLockReportsLegacyReadError(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, legacySkillsLockRelativePath)
	if err := os.WriteFile(path, []byte(`{"version":1,"skills":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	_, _, err := readSkillsLock(root)
	if err == nil {
		t.Skip("the current process can read a mode-zero file")
	}
	if !strings.Contains(err.Error(), legacySkillsLockRelativePath) {
		t.Fatalf("readSkillsLock() error = %v, want path %q", err, legacySkillsLockRelativePath)
	}
}

func TestWriteSkillsLockReportsDirectoryErrors(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(skillsLockPath(root), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeSkillsLock(root, skillsLock{Version: 1, Skills: make(map[string]string)}); err == nil || !strings.Contains(err.Error(), skillsLockRelativePath) {
		t.Fatalf("writeSkillsLock() error = %v, want path %q", err, skillsLockRelativePath)
	}
}

func TestWriteSkillsLockReportsCreateDirectoryErrors(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(parent, 0o755); err != nil {
			t.Errorf("restore parent permissions: %v", err)
		}
	})
	err := writeSkillsLock(root, skillsLock{Version: 1, Skills: make(map[string]string)})
	if err == nil {
		t.Skip("the current process can write through a read-only directory")
	}
	if !strings.Contains(err.Error(), skillsLockRelativePath) {
		t.Fatalf("writeSkillsLock() error = %v, want path %q", err, skillsLockRelativePath)
	}
}

func TestRemoveLegacySkillRecordsPreservesExternalRecordsAndDeletesSylOnlyFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, legacySkillsLockRelativePath)
	contents := []byte(`{"version":2,"skills":{"syl":"hash","external":{"source":"vendor","options":[1,true]}},"other":{"keep":true}}`)
	if err := os.WriteFile(path, contents, 0o644); err != nil {
		t.Fatal(err)
	}
	moved, err := removeLegacySkillRecords(root)
	if err != nil || !moved {
		t.Fatalf("removeLegacySkillRecords() = (%t, %v), want (true, nil)", moved, err)
	}
	var got, want any
	if err := json.Unmarshal(mustReadFile(t, path), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"version":2,"skills":{"external":{"source":"vendor","options":[1,true]}},"other":{"keep":true}}`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cleaned root lock = %#v, want %#v", got, want)
	}
	if err := os.WriteFile(path, []byte(`{"version":2,"skills":{"syl":"hash"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	moved, err = removeLegacySkillRecords(root)
	if err != nil || !moved {
		t.Fatalf("removeLegacySkillRecords(syl-only) = (%t, %v), want (true, nil)", moved, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("root lock stat error = %v, want not-exist", err)
	}
}

func TestRemoveLegacySkillRecordsDeletesSylOnlyFileWithoutVersion(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, legacySkillsLockRelativePath)
	if err := os.WriteFile(path, []byte(`{"skills":{"tdd":"hash"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if moved, err := removeLegacySkillRecords(root); err != nil || !moved {
		t.Fatalf("removeLegacySkillRecords() = (%t, %v), want (true, nil)", moved, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("root lock stat error = %v, want not-exist", err)
	}
}

func TestRemoveLegacySkillRecordsSkipsInvalidAndExternalOnlyFiles(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, legacySkillsLockRelativePath)
	for _, contents := range [][]byte{[]byte("not json"), []byte(`{"skills":{"external":{"source":"vendor"}}}`)} {
		if err := os.WriteFile(path, contents, 0o644); err != nil {
			t.Fatal(err)
		}
		moved, err := removeLegacySkillRecords(root)
		if err != nil || moved {
			t.Fatalf("removeLegacySkillRecords() = (%t, %v), want (false, nil)", moved, err)
		}
		after := mustReadFile(t, path)
		if !reflect.DeepEqual(after, contents) {
			t.Fatalf("root lock changed: got %q, want %q", after, contents)
		}
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return contents
}
