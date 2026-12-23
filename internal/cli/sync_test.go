package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

type testSkillsLock struct {
	Version int               `json:"version"`
	Skills  map[string]string `json:"skills"`
}

type unreadableInput struct{}

func (unreadableInput) Read([]byte) (int, error) {
	return 0, fmt.Errorf("stdin must not be read")
}

func TestSyncCheckExitStatusAndReadOnlyBehavior(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		wantCode   int
		prepare    func(*testing.T, string)
		wantReport string
	}{
		{name: "unchanged", wantReport: "unchanged"},
		{
			name:     "missing optional and extra",
			wantCode: 0,
			prepare: func(t *testing.T, root string) {
				if err := os.RemoveAll(filepath.Join(root, ".agents", "skills", "go-style")); err != nil {
					t.Fatal(err)
				}
				extraPath := filepath.Join(root, ".agents", "skills", "project-only", "SKILL.md")
				if err := os.MkdirAll(filepath.Dir(extraPath), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(extraPath, []byte("project skill\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantReport: "missing optional",
		},
		{
			name:     "missing core",
			wantCode: 1,
			prepare: func(t *testing.T, root string) {
				if err := os.RemoveAll(filepath.Join(root, ".agents", "skills", "implement")); err != nil {
					t.Fatal(err)
				}
			},
			wantReport: "safe updates",
		},
		{
			name:     "vendored moved forward",
			wantCode: 1,
			prepare: func(t *testing.T, root string) {
				path := filepath.Join(root, ".agents", "skills", "tdd", "SKILL.md")
				contents, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, append(contents, []byte("\nprevious vendored content\n")...), 0o644); err != nil {
					t.Fatal(err)
				}
				lock := readTestSkillsLock(t, root)
				lock.Skills["tdd"] = hashTestSkill(t, root, "tdd")
				writeTestSkillsLock(t, root, lock)
			},
			wantReport: "safe updates",
		},
		{
			name:     "locally modified",
			wantCode: 1,
			prepare: func(t *testing.T, root string) {
				if err := os.WriteFile(filepath.Join(root, ".agents", "skills", "implement", "SKILL.md"), []byte("local edit\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantReport: "locally modified",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := initProjectForSync(t, defaultInitInput())
			if test.prepare != nil {
				test.prepare(t, root)
			}
			before := snapshotProject(t, root)
			app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
			var stdout, stderr strings.Builder
			code := app.Run(context.Background(), []string{"sync", "--check"}, &stdout, &stderr)
			if code != test.wantCode {
				t.Fatalf("sync --check code = %d, want %d; stdout = %q; stderr = %q", code, test.wantCode, stdout.String(), stderr.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("sync --check stderr = %q, want empty", stderr.String())
			}
			if !strings.Contains(stdout.String(), test.wantReport) {
				t.Fatalf("sync --check report = %q, want %q", stdout.String(), test.wantReport)
			}
			if after := snapshotProject(t, root); !bytes.Equal(before, after) {
				t.Fatal("sync --check changed project files")
			}
		})
	}
}

func TestSyncCheckPreservesLockErrorsAndRejectsAll(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	if err := os.Remove(sylLockPath(root)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sylLockPath(root), 0o755); err != nil {
		t.Fatal(err)
	}
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--check"}, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), ".syl/skills-lock.json") {
		t.Fatalf("unreadable lock check code = %d, stderr = %q", code, stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := app.Run(context.Background(), []string{"sync", "--check", "--all"}, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "were all set") {
		t.Fatalf("sync --check --all code = %d, stderr = %q", code, stderr.String())
	}
}

func TestSyncImportsLegacySylHashesWithoutExternalRecords(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	legacyPath := filepath.Join(root, "skills-lock.json")
	lockPath := sylLockPath(root)
	installedPath := filepath.Join(root, ".agents", "skills", "tdd", "SKILL.md")
	if err := os.WriteFile(installedPath, []byte("previous vendored content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyHash := hashTestSkill(t, root, "tdd")
	legacy := fmt.Sprintf(`{"version":2,"skills":{"tdd":%q,"unselected-legacy":"retained-hash","code-review":{"source":"microsoft/playwright-cli","sourceType":"github","computedHash":"external-hash"}}}`+"\n", legacyHash)
	if err := os.WriteFile(legacyPath, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--check"}, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), "safe updates") || strings.Contains(stdout.String(), "locally modified") {
		t.Fatalf("sync --check code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := app.Run(context.Background(), []string{"sync", "--all", "--only", "tdd"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync --all --only code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	lock := readTestSkillsLock(t, root)
	if lock.Skills["tdd"] == "" || lock.Skills["unselected-legacy"] != "retained-hash" {
		t.Fatalf("syl lock records = %#v, want tdd and retained unselected legacy record", lock.Skills)
	}
	if _, ok := lock.Skills["code-review"]; ok {
		t.Fatalf("syl lock contains external record: %#v", lock.Skills)
	}
	legacyAfter, err := os.ReadFile(legacyPath)
	if err != nil || !bytes.Contains(legacyAfter, []byte(`"code-review"`)) || bytes.Contains(legacyAfter, []byte(`"tdd"`)) || bytes.Contains(legacyAfter, []byte(`"unselected-legacy"`)) {
		t.Fatalf("root skills-lock.json = %q, %v, want only the external record", legacyAfter, err)
	}
}

func TestSyncAllWritesSylLockWhenSkillsAreAlreadyUpToDate(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	lock := readTestSkillsLock(t, root)
	records := make(map[string]any, len(lock.Skills)+1)
	for name, hash := range lock.Skills {
		records[name] = hash
	}
	records["playwright-cli"] = map[string]string{
		"source": "microsoft/playwright-cli", "sourceType": "github", "computedHash": "external-hash",
	}
	rootLock, err := json.Marshal(map[string]any{"version": 2, "skills": records})
	if err != nil {
		t.Fatal(err)
	}
	rootLock = append(rootLock, '\n')
	writeLegacyLockBytes(t, root, rootLock)
	if err := os.Remove(sylLockPath(root)); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runSyncCommand(t, root, []string{"sync", "--all"})
	if code != 0 || stderr != "" || !strings.Contains(stdout, "Skills are up to date.") {
		t.Fatalf("sync --all code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if lock := readTestSkillsLock(t, root); lock.Version != 1 || lock.Skills["implement"] == "" {
		t.Fatalf("created syl lock = %#v, want version 1 records for installed skills", lock)
	}
	if _, ok := readTestSkillsLock(t, root).Skills["playwright-cli"]; ok {
		t.Fatal("created syl lock contains an external record")
	}
	if after, err := os.ReadFile(filepath.Join(root, "skills-lock.json")); err != nil || bytes.Contains(after, []byte(`"implement"`)) || !bytes.Contains(after, []byte(`"playwright-cli"`)) {
		t.Fatalf("root skills-lock.json = %q, %v, want only the external record", after, err)
	}
}

func TestSyncAllCleansLegacyRootLockAndReportsOnce(t *testing.T) {
	t.Parallel()
	message := "Moved syl skill records from skills-lock.json to .syl/skills-lock.json."
	root := initProjectForSync(t, defaultInitInput())
	path := filepath.Join(root, "skills-lock.json")
	legacy := []byte(`{"version":7,"skills":{"implement":"old-hash","external":{"source":"vendor","nested":[1,true]}},"metadata":{"keep":true}}`)
	writeLegacyLockBytes(t, root, legacy)
	code, stdout, stderr := runSyncCommand(t, root, []string{"sync", "--all"})
	if code != 0 || stderr != "" || strings.Count(stdout, message) != 1 {
		t.Fatalf("first sync code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	var got, want any
	cleaned, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(cleaned, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"version":7,"skills":{"external":{"source":"vendor","nested":[1,true]}},"metadata":{"keep":true}}`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cleaned root lock = %#v, want %#v", got, want)
	}
	code, stdout, stderr = runSyncCommand(t, root, []string{"sync", "--all"})
	if code != 0 || stderr != "" || strings.Contains(stdout, message) {
		t.Fatalf("second sync code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}

func TestSyncAllDeletesSylOnlyRootLock(t *testing.T) {
	t.Parallel()
	message := "Moved syl skill records from skills-lock.json to .syl/skills-lock.json."
	root := initProjectForSync(t, defaultInitInput())
	path := filepath.Join(root, "skills-lock.json")
	writeLegacyLockBytes(t, root, []byte(`{"skills":{"tdd":"old-hash"}}`))
	code, stdout, stderr := runSyncCommand(t, root, []string{"sync", "--all"})
	if code != 0 || stderr != "" || !strings.Contains(stdout, message) {
		t.Fatalf("sync code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("root lock stat error = %v, want not-exist", err)
	}
}

func TestSyncAllLeavesRootLockUnchangedWhenSylLockCannotBeWritten(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	path := filepath.Join(root, "skills-lock.json")
	before := []byte(`{"version":2,"skills":{"tdd":"old-hash"}}`)
	writeLegacyLockBytes(t, root, before)
	if err := os.Remove(sylLockPath(root)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sylLockPath(root), 0o755); err != nil {
		t.Fatal(err)
	}
	code, _, _ := runSyncCommand(t, root, []string{"sync", "--all"})
	if code == 0 {
		t.Fatal("sync succeeded with a directory at .syl/skills-lock.json")
	}
	if !fileBytesEqual(t, path, before) {
		t.Fatal("root skills-lock.json changed after syl lock write failure")
	}
}

func TestSyncAllLeavesInvalidAndNonRegularRootLockAlone(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"invalid", "directory", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			root := initProjectForSync(t, defaultInitInput())
			path := filepath.Join(root, "skills-lock.json")
			var before []byte
			switch kind {
			case "invalid":
				before = []byte("{broken\n")
				if err := os.WriteFile(path, before, 0o644); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				target := filepath.Join(root, "target")
				before = []byte("untouched")
				if err := os.WriteFile(target, before, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}
			code, _, stderr := runSyncCommand(t, root, []string{"sync", "--all"})
			if code != 0 || stderr != "" {
				t.Fatalf("sync code = %d, stderr = %q", code, stderr)
			}
			if kind == "symlink" && !fileBytesEqual(t, filepath.Join(root, "target"), before) {
				t.Fatal("symlink target changed")
			}
			if kind == "invalid" && !fileBytesEqual(t, path, before) {
				t.Fatal("invalid root lock changed")
			}
			if kind == "directory" {
				if info, err := os.Stat(path); err != nil || !info.IsDir() {
					t.Fatalf("root lock = %v, %v", info, err)
				}
			}
		})
	}
}

func fileBytesEqual(t *testing.T, path string, want []byte) bool {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(got, want)
}

func TestSyncAllOverwriteLocalRecordsSameNameExternalSkill(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	if err := os.Remove(sylLockPath(root)); err != nil {
		t.Fatal(err)
	}
	rootLock := legacySkillsLock(t, 2, `{"code-review":{"source":"external/source","computedHash":"external-hash"}}`)
	writeLegacyLockBytes(t, root, rootLock)
	codeReviewPath := filepath.Join(root, ".agents", "skills", "code-review", "SKILL.md")
	vendoredContents, err := os.ReadFile(codeReviewPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codeReviewPath, []byte("local code review edits\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runSyncCommand(t, root, []string{"sync", "--all", "--overwrite-local"})
	if code != 0 || stderr != "" || !strings.Contains(stdout, "Updated skill code-review to the vendored version.") {
		t.Fatalf("sync --all --overwrite-local code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if contents, err := os.ReadFile(codeReviewPath); err != nil || !bytes.Equal(contents, vendoredContents) {
		t.Fatalf("code-review contents = %q, %v, want vendored bytes", contents, err)
	}
	if got := readTestSkillsLock(t, root).Skills["code-review"]; got != hashTestSkill(t, root, "code-review") {
		t.Fatalf("code-review lock hash = %q, want installed hash %q", got, hashTestSkill(t, root, "code-review"))
	}
	if after, err := os.ReadFile(filepath.Join(root, "skills-lock.json")); err != nil || !bytes.Equal(after, rootLock) {
		t.Fatalf("root skills-lock.json = %q, %v, want unchanged %q", after, err, rootLock)
	}
}

func TestSyncCommandsIgnoreExternalRootRecordsAtBothVersions(t *testing.T) {
	t.Parallel()
	commands := []struct {
		args     []string
		wantCode int
	}{
		{args: []string{"sync", "--all"}},
		{args: []string{"sync", "--check"}, wantCode: 1},
		{args: []string{"sync", "--dry-run"}},
		{args: []string{"sync", "--diff", "implement"}},
	}
	for _, version := range []int{1, 2} {
		for _, command := range commands {
			t.Run(fmt.Sprintf("version-%d/%s", version, strings.Join(command.args[1:], "-")), func(t *testing.T) {
				baseline := projectForLockComparison(t, nil)
				external := legacySkillsLock(t, version, `{"playwright-cli":{"source":"microsoft/playwright-cli","sourceType":"github","computedHash":"external-hash"}}`)
				withExternal := projectForLockComparison(t, external)
				baseCode, baseOutput, baseError := runSyncCommand(t, baseline, command.args)
				code, output, stderr := runSyncCommand(t, withExternal, command.args)
				if code != command.wantCode || baseCode != command.wantCode {
					t.Fatalf("command exit codes = %d with external, %d without; want %d", code, baseCode, command.wantCode)
				}
				if code != baseCode || output != baseOutput || stderr != baseError {
					t.Fatalf("command result = (%d, %q, %q), without external record = (%d, %q, %q)", code, output, stderr, baseCode, baseOutput, baseError)
				}
				if after, err := os.ReadFile(filepath.Join(withExternal, "skills-lock.json")); err != nil || !bytes.Equal(after, external) {
					t.Fatalf("root skills-lock.json = %q, %v, want unchanged %q", after, err, external)
				}
			})
		}
	}
}

func TestSyncReadOnlyModesDoNotCreateSylLockFromLegacyFile(t *testing.T) {
	t.Parallel()
	for _, command := range [][]string{{"sync", "--check"}, {"sync", "--dry-run"}, {"sync", "--diff", "implement"}} {
		t.Run(strings.Join(command[1:], "-"), func(t *testing.T) {
			legacy := legacySkillsLock(t, 2, `{"tdd":"legacy-hash","playwright-cli":{"source":"microsoft/playwright-cli"}}`)
			root := projectForLockComparison(t, legacy)
			before := snapshotProject(t, root)
			code, _, stderr := runSyncCommand(t, root, command)
			wantCode := 0
			if command[1] == "--check" {
				wantCode = 1
			}
			if code != wantCode || stderr != "" {
				t.Fatalf("command result = (%d, %q), want (%d, empty)", code, stderr, wantCode)
			}
			if after := snapshotProject(t, root); !bytes.Equal(before, after) {
				t.Fatal("read-only sync mode changed project files")
			}
		})
	}
}

func TestSyncUsesSylLockWithoutReadingRootFile(t *testing.T) {
	t.Parallel()
	rootFiles := []struct {
		name     string
		contents []byte
	}{
		{name: "absent"},
		{name: "different", contents: legacySkillsLock(t, 2, `{"implement":"different-hash"}`)},
		{name: "invalid", contents: []byte("not json\n")},
	}
	var wantCode int
	var wantOutput, wantError string
	for _, rootFile := range rootFiles {
		name, rootContents := rootFile.name, rootFile.contents
		t.Run(name, func(t *testing.T) {
			root := initProjectForSync(t, defaultInitInput())
			path := filepath.Join(root, ".agents", "skills", "implement", "SKILL.md")
			if err := os.WriteFile(path, []byte("local edit\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if rootContents != nil {
				if err := os.WriteFile(filepath.Join(root, "skills-lock.json"), rootContents, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			before := snapshotProject(t, root)
			code, output, stderr := runSyncCommand(t, root, []string{"sync", "--check"})
			if name == "absent" {
				wantCode, wantOutput, wantError = code, output, stderr
			} else if code != wantCode || output != wantOutput || stderr != wantError {
				t.Fatalf("sync --check = (%d, %q, %q), without root file = (%d, %q, %q)", code, output, stderr, wantCode, wantOutput, wantError)
			}
			if after := snapshotProject(t, root); !bytes.Equal(before, after) {
				t.Fatal("sync --check changed project files")
			}
		})
	}
}

func TestSyncCreatesSylLockWhenSylDirectoryDoesNotExist(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--all"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync --all code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(sylLockPath(root)); err != nil {
		t.Fatalf("sync did not create .syl/skills-lock.json: %v", err)
	}
}

func TestSyncRejectsInvalidSylLockWithItsPath(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		prepare func(*testing.T, string)
	}{
		{name: "invalid json", prepare: func(t *testing.T, root string) { writeSylLockFile(t, root, []byte("not json\n")) }},
		{name: "unsupported version", prepare: func(t *testing.T, root string) { writeSylLockFile(t, root, []byte(`{"version":2,"skills":{}}`)) }},
		{name: "external record", prepare: func(t *testing.T, root string) {
			writeSylLockFile(t, root, []byte(`{"version":1,"skills":{"tdd":{"source":"external"}}}`))
		}},
		{name: "symlink", prepare: func(t *testing.T, root string) {
			path := sylLockPath(root)
			if err := os.Symlink("target", path); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "directory", prepare: func(t *testing.T, root string) {
			if err := os.Mkdir(sylLockPath(root), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := initProjectForSync(t, defaultInitInput())
			if err := os.Remove(sylLockPath(root)); err != nil {
				t.Fatal(err)
			}
			test.prepare(t, root)
			code, _, stderr := runSyncCommand(t, root, []string{"sync", "--check"})
			if code == 0 || !strings.Contains(stderr, ".syl/skills-lock.json") {
				t.Fatalf("sync --check code = %d, stderr = %q, want failure naming .syl/skills-lock.json", code, stderr)
			}
		})
	}
}

func TestSyncRejectsInvalidRootLockOnlyUntilSylLockExists(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		prepare func(*testing.T, string)
	}{
		{name: "invalid json", prepare: func(t *testing.T, root string) { writeLegacyLockBytes(t, root, []byte("not json\n")) }},
		{name: "symlink", prepare: func(t *testing.T, root string) {
			if err := os.Symlink("target", filepath.Join(root, "skills-lock.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "directory", prepare: func(t *testing.T, root string) {
			if err := os.Mkdir(filepath.Join(root, "skills-lock.json"), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			test.prepare(t, root)
			code, _, stderr := runSyncCommand(t, root, []string{"sync", "--check"})
			if code == 0 || !strings.Contains(stderr, "skills-lock.json") {
				t.Fatalf("sync --check code = %d, stderr = %q, want failure naming skills-lock.json", code, stderr)
			}
		})
	}
}

func TestSyncKeepsEditedSkillWithExternalSameName(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	lockPath := sylLockPath(root)
	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}
	legacy := legacySkillsLock(t, 2, `{"code-review":{"source":"external/source","computedHash":"external-hash"}}`)
	writeLegacyLockBytes(t, root, legacy)
	codeReview := filepath.Join(root, ".agents", "skills", "code-review", "SKILL.md")
	if err := os.WriteFile(codeReview, []byte("local code review edits\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runSyncCommand(t, root, []string{"sync", "--all"})
	if code != 0 || stderr != "" || !strings.Contains(stdout, "Kept local edits in code-review") {
		t.Fatalf("sync --all code = %d, stdout = %q, stderr = %q, want kept code-review line", code, stdout, stderr)
	}
	contents, err := os.ReadFile(codeReview)
	if err != nil || string(contents) != "local code review edits\n" {
		t.Fatalf("code-review contents = %q, %v, want local edit", contents, err)
	}
	if after, err := os.ReadFile(filepath.Join(root, "skills-lock.json")); err != nil || !bytes.Equal(after, legacy) {
		t.Fatalf("root skills-lock.json = %q, %v, want unchanged %q", after, err, legacy)
	}
	if _, ok := readTestSkillsLock(t, root).Skills["code-review"]; ok {
		t.Fatal("external same-name record was imported as a syl hash")
	}
}

func TestSyncReportsEveryDriftClassAtTheTopSeam(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())

	localPath := filepath.Join(root, ".agents", "skills", "implement", "SKILL.md")
	localContents, err := os.ReadFile(localPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localPath, append(localContents, []byte("\nlocal edit\n")...), 0o644); err != nil {
		t.Fatal(err)
	}

	movedPath := filepath.Join(root, ".agents", "skills", "tdd", "SKILL.md")
	movedContents, err := os.ReadFile(movedPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(movedPath, append(movedContents, []byte("\nprevious vendored content\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	lock := readTestSkillsLock(t, root)
	lock.Skills["tdd"] = hashTestSkill(t, root, "tdd")
	writeTestSkillsLock(t, root, lock)

	missingPath := filepath.Join(root, ".agents", "skills", "close-issue")
	if err := os.RemoveAll(missingPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".agents", "skills", "project-only"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents", "skills", "project-only", "SKILL.md"), []byte("project skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: strings.NewReader("k\nk\n")})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--dry-run"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync --dry-run code = %d, stderr = %q", code, stderr.String())
	}
	output := stdout.String()
	countLine := strings.SplitN(output, "\n", 2)[0]
	for _, want := range []string{
		"Skills: ",
		"unchanged",
		"safe updates",
		"locally modified",
		"missing optional (not installed)",
		"extra (untouched)",
	} {
		if !strings.Contains(countLine, want) {
			t.Errorf("sync report counts = %q, want %q", countLine, want)
		}
	}
	for _, count := range strings.Split(strings.TrimPrefix(countLine, "Skills: "), " · ") {
		if strings.HasPrefix(count, "0 ") {
			t.Fatalf("sync report counts = %q, want zero-count statuses omitted", countLine)
		}
	}
	for _, want := range []string{
		"Safe updates (vendored moved forward)",
		"close-issue",
		"tdd",
		"Locally modified (your edits would be overwritten)",
		"implement",
		"SKILL.md (+",
	} {
		if !strings.Contains(output, want) {
			t.Errorf("sync report = %q, want %q", output, want)
		}
	}
	if strings.Contains(output, "grilling") || strings.Contains(output, "content diff") {
		t.Fatalf("sync report = %q, want unchanged names and inline diffs omitted", output)
	}
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "-") || strings.HasPrefix(line, "+") {
			t.Fatalf("sync report contains diff content line %q", line)
		}
	}
}

func TestSyncDryRunChangesZeroBytes(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	path := filepath.Join(root, ".agents", "skills", "implement", "SKILL.md")
	if err := os.WriteFile(path, []byte("local edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshotProject(t, root)

	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: strings.NewReader("k\n")})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--dry-run"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync --dry-run code = %d, stderr = %q", code, stderr.String())
	}
	after := snapshotProject(t, root)
	if !bytes.Equal(before, after) {
		t.Fatalf("sync --dry-run changed bytes\nbefore: %q\nafter: %q", before, after)
	}
}

func TestSyncDiffPrintsUnifiedDiffWithoutChangingProject(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	path := filepath.Join(root, ".agents", "skills", "implement", "SKILL.md")
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(contents, []byte("\nlocal change for diff\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	otherPath := filepath.Join(root, ".agents", "skills", "tdd", "SKILL.md")
	otherContents, err := os.ReadFile(otherPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherPath, append(otherContents, []byte("\nsecond local change\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshotProject(t, root)
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--diff", "implement"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync --diff code = %d, stderr = %q", code, stderr.String())
	}
	plain := strings.ReplaceAll(stdout.String(), "\x1b[1m", "")
	plain = strings.ReplaceAll(plain, "\x1b[m", "")
	plain = strings.ReplaceAll(plain, "\x1b[36m", "")
	plain = strings.ReplaceAll(plain, "\x1b[31m", "")
	plain = strings.ReplaceAll(plain, "\x1b[32m", "")
	for _, want := range []string{"diff --git a/implement/SKILL.md b/implement/SKILL.md", "@@", "-local change for diff"} {
		if !strings.Contains(plain, want) {
			t.Errorf("sync --diff output = %q, want %q", stdout.String(), want)
		}
	}
	if strings.Contains(stdout.String(), "syl-sync-") || strings.Contains(stdout.String(), root) {
		t.Fatalf("sync --diff output contains a temporary or project path: %q", stdout.String())
	}
	if strings.Contains(stdout.String(), "second local change") {
		t.Fatalf("named sync --diff included another skill: %q", stdout.String())
	}
	stdout.Reset()
	if code := app.Run(context.Background(), []string{"sync", "--diff"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync --diff all code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "diff --git a/implement/SKILL.md") || !strings.Contains(stdout.String(), "diff --git a/tdd/SKILL.md") || strings.Contains(stdout.String(), "go-style") || !strings.Contains(stdout.String(), "second local change") {
		t.Fatalf("sync --diff all output omitted a differing skill: %q", stdout.String())
	}
	if after := snapshotProject(t, root); !bytes.Equal(before, after) {
		t.Fatal("sync --diff changed project files")
	}
}

func TestSyncDiffHandlesUnchangedUnknownAndMissingGit(t *testing.T) {
	root := initProjectForSync(t, defaultInitInput())
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--diff", "implement"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync --diff unchanged code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "implement is unchanged") {
		t.Fatalf("sync --diff unchanged output = %q", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := app.Run(context.Background(), []string{"sync", "--diff", "does-not-exist"}, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "does-not-exist") {
		t.Fatalf("unknown skill code = %d, stderr = %q", code, stderr.String())
	}

	t.Setenv("PATH", t.TempDir())
	stdout.Reset()
	stderr.Reset()
	if code := app.Run(context.Background(), []string{"sync", "--diff"}, &stdout, &stderr); code == 0 || strings.Count(stdout.String()+stderr.String(), "git not found; diffs unavailable") != 1 {
		t.Fatalf("missing git code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("missing git stdout = %q, want no duplicate message", stdout.String())
	}
}

func TestSyncDiffCannotCombineWithUpdateFlags(t *testing.T) {
	t.Parallel()
	app := New(t.TempDir(), t.TempDir(), testSylHome(t, t.TempDir()), Dependencies{})
	for _, args := range [][]string{
		{"sync", "--diff", "--dry-run"},
		{"sync", "--diff", "--all"},
		{"sync", "--diff", "--only", "implement"},
		{"sync", "--check", "--diff"},
	} {
		var stdout, stderr strings.Builder
		if code := app.Run(context.Background(), args, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "were all set") {
			t.Errorf("args %v: code = %d, stderr = %q", args, code, stderr.String())
		}
	}
}

func TestSyncDryRunAndAllRemainCombinable(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	before := snapshotProject(t, root)
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--dry-run", "--all"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync --dry-run --all code = %d, stderr = %q", code, stderr.String())
	}
	if after := snapshotProject(t, root); !bytes.Equal(before, after) {
		t.Fatal("sync --dry-run --all changed project files")
	}
}

func TestSyncOnUpToDateProjectSaysSo(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, strings.NewReader("go-style\n"+strings.Repeat("\n", defaultInitPromptCount)))
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync code = %d, stderr = %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Skills are up to date.") {
		t.Fatalf("sync output = %q, want up-to-date message", stdout.String())
	}
}

func TestSyncNeedsTerminalAndLeavesFilesUnchanged(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	path := filepath.Join(root, ".agents", "skills", "implement", "SKILL.md")
	if err := os.WriteFile(path, []byte("local modification\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before := snapshotProject(t, root)
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: strings.NewReader("")})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync"}, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "sync needs a terminal; use --check or --all") {
		t.Fatalf("sync code = %d, stderr = %q, want terminal guidance", code, stderr.String())
	}
	if after := snapshotProject(t, root); !bytes.Equal(before, after) {
		t.Fatal("non-terminal sync changed project files")
	}
}

func TestSyncAllKeepsLocallyModifiedSkillWithoutReadingInput(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	path := filepath.Join(root, ".agents", "skills", "implement", "SKILL.md")
	if err := os.WriteFile(path, []byte("do not overwrite\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	beforeLock := readTestSkillsLock(t, root)

	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--all"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync --all code = %d, stderr = %q", code, stderr.String())
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "do not overwrite\n" {
		t.Fatalf("locally modified skill overwritten by --all: %q", contents)
	}
	if got := readTestSkillsLock(t, root).Skills["implement"]; got != beforeLock.Skills["implement"] {
		t.Fatalf("locally modified lock hash = %q, want %q", got, beforeLock.Skills["implement"])
	}
	if !strings.Contains(stdout.String(), "Kept local edits in implement (use --overwrite-local to replace)") {
		t.Fatalf("sync --all output = %q, want kept line", stdout.String())
	}
	if strings.Contains(stdout.String(), "Decision for implement") {
		t.Fatalf("sync --all output = %q, want no prompt", stdout.String())
	}
}

func TestSyncAllUpdatesSafeSkillsAndKeepsMissingOptional(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	vendoredContents := make(map[string][]byte)
	for _, name := range []string{"implement", "tdd"} {
		contents, err := os.ReadFile(filepath.Join(root, ".agents", "skills", name, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		vendoredContents[name] = contents
	}
	if err := os.RemoveAll(filepath.Join(root, ".agents", "skills", "go-style")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(root, ".agents", "skills", "implement")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents", "skills", "tdd", "SKILL.md"), []byte("old vendored content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lock := readTestSkillsLock(t, root)
	vendoredHashes := map[string]string{"implement": lock.Skills["implement"], "tdd": lock.Skills["tdd"]}
	lock.Skills["tdd"] = hashTestSkill(t, root, "tdd")
	writeTestSkillsLock(t, root, lock)

	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: strings.NewReader("")})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--all"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync --all code = %d, stderr = %q", code, stderr.String())
	}
	for _, name := range []string{"implement", "tdd"} {
		contents, err := os.ReadFile(filepath.Join(root, ".agents", "skills", name, "SKILL.md"))
		if err != nil {
			t.Fatalf("read updated %s: %v", name, err)
		}
		if !bytes.Equal(contents, vendoredContents[name]) {
			t.Errorf("%s contents differ from vendored version", name)
		}
		if got := readTestSkillsLock(t, root).Skills[name]; got != vendoredHashes[name] {
			t.Errorf("%s lock hash = %q, want vendored hash %q", name, got, vendoredHashes[name])
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".agents", "skills", "go-style")); !os.IsNotExist(err) {
		t.Fatalf("missing optional skill was installed: err = %v", err)
	}
}

func TestSyncOnlyAllUpdatesOnlyNamedSkill(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	if err := os.RemoveAll(filepath.Join(root, ".agents", "skills", "implement")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".agents", "skills", "tdd", "SKILL.md"), []byte("old vendored content\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lock := readTestSkillsLock(t, root)
	lock.Skills["tdd"] = hashTestSkill(t, root, "tdd")
	writeTestSkillsLock(t, root, lock)

	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--all", "--only", "implement"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync --all --only implement code = %d, stderr = %q", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(root, ".agents", "skills", "implement", "SKILL.md")); err != nil {
		t.Fatalf("named missing skill was not installed: %v", err)
	}
	contents, err := os.ReadFile(filepath.Join(root, ".agents", "skills", "tdd", "SKILL.md"))
	if err != nil || string(contents) != "old vendored content\n" {
		t.Fatalf("unnamed tdd skill = %q, %v; want unchanged old contents", contents, err)
	}
	if strings.Contains(stdout.String(), "tdd") {
		t.Fatalf("sync report included unnamed skill: %q", stdout.String())
	}
}

func TestSyncCheckOnlyIgnoresDriftInOtherSkills(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	if err := os.RemoveAll(filepath.Join(root, ".agents", "skills", "implement")); err != nil {
		t.Fatal(err)
	}
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--check", "--only", "grilling"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync --check --only grilling code = %d, stderr = %q", code, stderr.String())
	}
	if strings.Contains(stdout.String(), "implement") {
		t.Fatalf("filtered check report included drifting implement skill: %q", stdout.String())
	}
}

func TestSyncOnlyUnknownSkillFailsBeforeChangingFiles(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	before := snapshotProject(t, root)
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--only", "does-not-exist"}, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "does-not-exist") {
		t.Fatalf("sync --only does-not-exist code = %d, stderr = %q", code, stderr.String())
	}
	if after := snapshotProject(t, root); !bytes.Equal(before, after) {
		t.Fatal("unknown --only skill changed project files")
	}
	stdout.Reset()
	stderr.Reset()
	if code := app.Run(context.Background(), []string{"sync", "--only=grilling,,tdd"}, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "skill name cannot be empty") {
		t.Fatalf("sync with an empty --only entry code = %d, stderr = %q", code, stderr.String())
	}
	if after := snapshotProject(t, root); !bytes.Equal(before, after) {
		t.Fatal("empty --only entry changed project files")
	}
}

func TestSyncOnlyCombinesWithDryRunAndOverwriteLocal(t *testing.T) {
	t.Parallel()
	t.Run("dry run", func(t *testing.T) {
		root := initProjectForSync(t, defaultInitInput())
		for _, name := range []string{"grilling", "tdd"} {
			if err := os.RemoveAll(filepath.Join(root, ".agents", "skills", name)); err != nil {
				t.Fatal(err)
			}
		}
		before := snapshotProject(t, root)
		app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{})
		var stdout, stderr strings.Builder
		if code := app.Run(context.Background(), []string{"sync", "--dry-run", "--only", "grilling,tdd"}, &stdout, &stderr); code != 0 {
			t.Fatalf("sync --dry-run --only grilling,tdd code = %d, stderr = %q", code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "grilling") || !strings.Contains(stdout.String(), "tdd") || strings.Contains(stdout.String(), "implement") {
			t.Fatalf("filtered dry-run report = %q", stdout.String())
		}
		if after := snapshotProject(t, root); !bytes.Equal(before, after) {
			t.Fatal("sync --dry-run --only grilling,tdd changed project files")
		}
	})

	t.Run("overwrite local", func(t *testing.T) {
		root := initProjectForSync(t, defaultInitInput())
		grillingPath := filepath.Join(root, ".agents", "skills", "grilling", "SKILL.md")
		vendoredGrilling, err := os.ReadFile(grillingPath)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"grilling", "tdd"} {
			path := filepath.Join(root, ".agents", "skills", name, "SKILL.md")
			if err := os.WriteFile(path, []byte("local edit\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
		var stdout, stderr strings.Builder
		args := []string{"sync", "--all", "--overwrite-local", "--only", "grilling"}
		if code := app.Run(context.Background(), args, &stdout, &stderr); code != 0 {
			t.Fatalf("sync --all --overwrite-local --only grilling code = %d, stderr = %q", code, stderr.String())
		}
		gotGrilling, err := os.ReadFile(grillingPath)
		if err != nil || !bytes.Equal(gotGrilling, vendoredGrilling) {
			t.Fatalf("grilling contents = %q, %v; want vendored contents", gotGrilling, err)
		}
		gotTDD, err := os.ReadFile(filepath.Join(root, ".agents", "skills", "tdd", "SKILL.md"))
		if err != nil || string(gotTDD) != "local edit\n" {
			t.Fatalf("unnamed tdd contents = %q, %v; want local edit preserved", gotTDD, err)
		}
	})
}

func TestSyncAllOverwriteLocalReplacesEditsAndRecordsHash(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	lockBefore := readTestSkillsLock(t, root)
	vendoredContents := make(map[string][]byte)
	for _, name := range []string{"implement", "tdd"} {
		path := filepath.Join(root, ".agents", "skills", name, "SKILL.md")
		contents, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		vendoredContents[name] = contents
		if err := os.WriteFile(path, []byte("local edit\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--all", "--overwrite-local"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sync --all --overwrite-local code = %d, stderr = %q", code, stderr.String())
	}
	for _, name := range []string{"implement", "tdd"} {
		contents, err := os.ReadFile(filepath.Join(root, ".agents", "skills", name, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(contents, vendoredContents[name]) {
			t.Errorf("%s contents differ from vendored version", name)
		}
		if got := readTestSkillsLock(t, root).Skills[name]; got != lockBefore.Skills[name] {
			t.Errorf("%s lock hash = %q, want vendored hash %q", name, got, lockBefore.Skills[name])
		}
	}
	if strings.Contains(stdout.String(), "Kept local edits in implement") || strings.Contains(stdout.String(), "Kept local edits in tdd") {
		t.Fatalf("sync output = %q, wanted overwrite", stdout.String())
	}
}

func TestSyncOverwriteLocalRequiresAllAndChangesNoFiles(t *testing.T) {
	t.Parallel()
	root := initProjectForSync(t, defaultInitInput())
	before := snapshotProject(t, root)
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"sync", "--overwrite-local"}, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), "--overwrite-local requires --all") {
		t.Fatalf("sync --overwrite-local code = %d, stderr = %q", code, stderr.String())
	}
	if after := snapshotProject(t, root); !bytes.Equal(before, after) {
		t.Fatal("invalid sync command changed project files")
	}
}

func sylLockPath(root string) string {
	return filepath.Join(root, ".syl", "skills-lock.json")
}

func initProjectForSync(t *testing.T, input *strings.Reader) string {
	t.Helper()
	root := t.TempDir()
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: input})
	var stdout, stderr strings.Builder
	if code := app.Run(context.Background(), []string{"init"}, &stdout, &stderr); code != 0 {
		t.Fatalf("init code = %d, stderr = %q, stdout = %q", code, stderr.String(), stdout.String())
	}
	return root
}

func readTestSkillsLock(t *testing.T, root string) testSkillsLock {
	t.Helper()
	contents, err := os.ReadFile(sylLockPath(root))
	if err != nil {
		t.Fatalf("read .syl/skills-lock.json: %v", err)
	}
	var lock testSkillsLock
	if err := json.Unmarshal(contents, &lock); err != nil {
		t.Fatalf("parse skills-lock.json: %v", err)
	}
	return lock
}

func writeTestSkillsLock(t *testing.T, root string, lock testSkillsLock) {
	t.Helper()
	contents, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	contents = append(contents, '\n')
	writeSylLockFile(t, root, contents)
}

func writeSylLockFile(t *testing.T, root string, contents []byte) {
	t.Helper()
	if err := os.WriteFile(sylLockPath(root), contents, 0o644); err != nil {
		t.Fatal(err)
	}
}

func projectForLockComparison(t *testing.T, legacy []byte) string {
	t.Helper()
	root := initProjectForSync(t, defaultInitInput())
	if err := os.WriteFile(filepath.Join(root, ".agents", "skills", "implement", "SKILL.md"), []byte("local edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sylLockPath(root)); err != nil {
		t.Fatal(err)
	}
	if legacy != nil {
		writeLegacyLockBytes(t, root, legacy)
	}
	return root
}

func runSyncCommand(t *testing.T, root string, args []string) (int, string, string) {
	t.Helper()
	app := New(root, root, testSylHome(t, t.TempDir()), Dependencies{Input: unreadableInput{}})
	var stdout, stderr strings.Builder
	code := app.Run(context.Background(), args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func legacySkillsLock(t *testing.T, version int, skillsJSON string) []byte {
	t.Helper()
	return []byte(fmt.Sprintf(`{"version":%d,"skills":%s}`+"\n", version, skillsJSON))
}

func writeLegacyLockBytes(t *testing.T, root string, contents []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "skills-lock.json"), contents, 0o644); err != nil {
		t.Fatal(err)
	}
}

func hashTestSkill(t *testing.T, root, name string) string {
	t.Helper()
	var paths []string
	skillRoot := filepath.Join(root, ".agents", "skills", name)
	if err := filepath.WalkDir(skillRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(skillRoot, path)
		if err != nil {
			return err
		}
		paths = append(paths, filepath.ToSlash(relative))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	hash := sha256.New()
	for _, relative := range paths {
		contents, err := os.ReadFile(filepath.Join(skillRoot, filepath.FromSlash(relative)))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(hash, "%s\x00%d\x00", relative, len(contents))
		_, _ = hash.Write(contents)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func snapshotProject(t *testing.T, root string) []byte {
	t.Helper()
	var paths []string
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root || entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		paths = append(paths, filepath.ToSlash(relative))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	var snapshot bytes.Buffer
	for _, relative := range paths {
		path := filepath.Join(root, filepath.FromSlash(relative))
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&snapshot, "%s\x00symlink:%s\x00", relative, target)
			continue
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&snapshot, "%s\x00%d\x00", relative, len(contents))
		_, _ = snapshot.Write(contents)
	}
	return snapshot.Bytes()
}
