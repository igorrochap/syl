package scripts

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestComplexityFailsWhenLargeProductionFileGrows(t *testing.T) {
	root := newComplexityFixture(t)
	writeCoverageFixtureFile(t, root, "large.go", physicalLines(710))
	commitCoverageFixture(t, root, "large baseline")
	runGit(t, root, "branch", "file-base")
	writeCoverageFixtureFile(t, root, "large.go", physicalLines(711))

	output, code := runComplexityGate(t, root, "file-base")
	if code == 0 {
		t.Fatalf("complexity gate output = %q; want growth failure", output)
	}
	assertFileGrowthMessage(t, output, "large.go", 710, 711)
}

func TestComplexityPassesWhenLargeProductionFileShrinks(t *testing.T) {
	root := newComplexityFixture(t)
	writeCoverageFixtureFile(t, root, "large.go", physicalLines(900))
	commitCoverageFixture(t, root, "large baseline")
	runGit(t, root, "branch", "file-base")
	writeCoverageFixtureFile(t, root, "large.go", physicalLines(800))

	if output, code := runComplexityGate(t, root, "file-base"); code != 0 {
		t.Fatalf("complexity gate code = %d, output = %q; want shrink to pass", code, output)
	}
}

func TestComplexityPassesWhenFileReachesLimit(t *testing.T) {
	root := newComplexityFixture(t)
	writeCoverageFixtureFile(t, root, "large.go", physicalLines(690))
	commitCoverageFixture(t, root, "large baseline")
	runGit(t, root, "branch", "file-base")
	writeCoverageFixtureFile(t, root, "large.go", physicalLines(700))

	if output, code := runComplexityGate(t, root, "file-base"); code != 0 {
		t.Fatalf("complexity gate code = %d, output = %q; want limit to pass", code, output)
	}
}

func TestComplexityFailsForNewLargeProductionFile(t *testing.T) {
	root := newComplexityFixture(t)
	writeCoverageFixtureFile(t, root, "new.go", physicalLines(701))

	output, code := runComplexityGate(t, root, "main")
	if code == 0 {
		t.Fatalf("complexity gate output = %q; want new file failure", output)
	}
	for _, expected := range []string{"new.go", "grew from 0 to 701", "limit: 700", "Move a separate concern out of the file."} {
		if !strings.Contains(output, expected) {
			t.Errorf("complexity output = %q, want %q", output, expected)
		}
	}
}

func TestComplexityExemptsLargeTestFile(t *testing.T) {
	root := newComplexityFixture(t)
	writeCoverageFixtureFile(t, root, "large_test.go", physicalLines(701))

	if output, code := runComplexityGate(t, root, "main"); code != 0 {
		t.Fatalf("complexity gate code = %d, output = %q; want test file exempt", code, output)
	}
}

func TestComplexityComparesRenamedFileWithPreviousPath(t *testing.T) {
	root := newComplexityFixture(t)
	writeCoverageFixtureFile(t, root, "before.go", physicalLines(710))
	commitCoverageFixture(t, root, "large baseline")
	runGit(t, root, "branch", "file-base")
	if err := os.Rename(filepath.Join(root, "before.go"), filepath.Join(root, "after.go")); err != nil {
		t.Fatal(err)
	}
	writeCoverageFixtureFile(t, root, "after.go", physicalLines(711))

	output, code := runComplexityGate(t, root, "file-base")
	if code == 0 {
		t.Fatalf("complexity gate output = %q; want renamed file growth failure", output)
	}
	assertFileGrowthMessage(t, output, "after.go", 710, 711)
}

func TestComplexityReportsFileGrowthAndFunctionComplexityTogether(t *testing.T) {
	root := newComplexityFixture(t)
	writeCoverageFixtureFile(t, root, "large.go", "package fixture\nfunc Changed() {\n}\n"+strings.Repeat("// line\n", 698))
	writeGocycloStub(t, root, "printf '20 fixture.Changed large.go:2:1\\n'")

	output, code := runComplexityGate(t, root, "main")
	if code == 0 {
		t.Fatalf("complexity gate output = %q; want both violations", output)
	}
	for _, expected := range []string{"large.go grew from 0 to 701", "Functions above complexity limit 10:", "20 fixture.Changed large.go:2:1"} {
		if !strings.Contains(output, expected) {
			t.Errorf("complexity output = %q, want %q", output, expected)
		}
	}
}

func newComplexityFixture(t *testing.T) string {
	t.Helper()
	root := newCoverageFixture(t)
	writeGocycloStub(t, root, "exit 0")
	t.Setenv("PATH", filepath.Join(root, "test-bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	return root
}

func writeGocycloStub(t *testing.T, root, body string) {
	t.Helper()
	path := filepath.Join("test-bin", "gocyclo")
	writeCoverageFixtureFile(t, root, path, "#!/usr/bin/env bash\n"+body+"\n")
	if err := os.Chmod(filepath.Join(root, path), 0o755); err != nil {
		t.Fatal(err)
	}
}

func runComplexityGate(t *testing.T, root, baseRef string) (string, int) {
	t.Helper()
	return runQualityGate(t, root, baseRef, "complexity", t.TempDir())
}

func physicalLines(count int) string {
	return "package fixture\n" + strings.Repeat("// line\n", count-1)
}

func assertFileGrowthMessage(t *testing.T, output, file string, previous, current int) {
	t.Helper()
	for _, expected := range []string{file, fmt.Sprintf("grew from %d to %d", previous, current), "700", "Move a separate concern out of the file."} {
		if !strings.Contains(output, expected) {
			t.Errorf("complexity output = %q, want %q", output, expected)
		}
	}
}
