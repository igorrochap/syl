package web_test

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestLegacyRunPageMatchesGolden(t *testing.T) {
	project := t.TempDir()
	runDir := filepath.Join(project, ".syl", "runs", "20260920T152244.289465000Z-172")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureDirectory := filepath.Join("..", "runrecord", "testdata", "legacy-run")
	entries, err := os.ReadDir(fixtureDirectory)
	if err != nil {
		t.Fatalf("read legacy Run fixture: %v", err)
	}
	for _, entry := range entries {
		contents, err := os.ReadFile(filepath.Join(fixtureDirectory, entry.Name()))
		if err != nil {
			t.Fatalf("read legacy Run fixture file %s: %v", entry.Name(), err)
		}
		writeWebArtifact(t, runDir, entry.Name(), string(contents))
	}
	server, err := newServer(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	body := serveRun(t, server.Handler(), runDir, "/runs")
	body = normalizeLegacyRunPage(body, project, runDir)
	goldenPath := filepath.Join("testdata", "legacy-run-page.html")
	if os.Getenv("UPDATE_RUN_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(goldenPath, []byte(body), 0o644); err != nil {
			t.Fatalf("write legacy Run golden: %v", err)
		}
		return
	}
	expected, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read legacy Run golden: %v", err)
	}
	if string(expected) != body {
		t.Fatalf("legacy Run page differs from its pre-change golden")
	}
}

func normalizeLegacyRunPage(body, project, runDir string) string {
	body = regexp.MustCompile(`name="syl-token" content="[^"]+"`).ReplaceAllString(body, `name="syl-token" content="TEST_TOKEN"`)
	for _, path := range []struct{ value, marker string }{
		{runDir, "RUN_DIRECTORY"},
		{project, "PROJECT_DIRECTORY"},
	} {
		body = strings.ReplaceAll(body, url.QueryEscape(path.value), path.marker)
		if resolved, err := filepath.EvalSymlinks(path.value); err == nil {
			body = normalizeEscapedPath(body, resolved, path.marker)
		}
		body = normalizeEscapedPath(body, path.value, path.marker)
	}
	body = strings.ReplaceAll(body, "%2FprivateRUN_DIRECTORY", "RUN_DIRECTORY")
	body = strings.ReplaceAll(body, "%2FprivatePROJECT_DIRECTORY", "PROJECT_DIRECTORY")
	return regexp.MustCompile(`<span>\d{1,2} [A-Za-z]{3} \d{4}, \d{2}:\d{2} → — \(—\)</span>`).
		ReplaceAllString(body, `<span>RUN_STARTED_AT → — (—)</span>`)
}

func normalizeEscapedPath(body, path, marker string) string {
	if strings.HasPrefix(path, "/private/") {
		body = strings.ReplaceAll(body, "%2Fprivate"+url.QueryEscape(strings.TrimPrefix(path, "/private")), marker)
	} else if strings.HasPrefix(path, "/var/") {
		body = strings.ReplaceAll(body, "%2Fprivate"+url.QueryEscape(path), marker)
	}
	return strings.ReplaceAll(body, url.QueryEscape(path), marker)
}
