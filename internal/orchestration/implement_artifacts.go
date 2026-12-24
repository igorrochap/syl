package orchestration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/igorrochap/syl/internal/runrecord"
)

func recordImplementReviewFeedAt(recorder RunRecorder, worktreeArtifactRoot string, iteration, turn int, feed string) (string, error) {
	path, err := recorder.RecordImplementReviewFeed(iteration, turn, feed)
	if err != nil {
		return "", fmt.Errorf("record implementer feed for review: %w", err)
	}
	if worktreeArtifactRoot == "" {
		return path, nil
	}
	writer, err := worktreeRunWriter(worktreeArtifactRoot, filepath.Dir(path))
	if err != nil {
		return "", fmt.Errorf("prepare worktree implementer feed: %w", err)
	}
	return writer.WriteImplementReviewFeed(iteration, turn, feed)
}

func prepareIterationHandoffPath(recorder RunRecorder, worktreeArtifactRoot string, iteration int) (string, error) {
	handoffPath := recorder.ImplementHandoffPath(iteration)
	if worktreeArtifactRoot == "" {
		return handoffPath, nil
	}
	writer, err := worktreeRunWriter(worktreeArtifactRoot, filepath.Dir(handoffPath))
	if err != nil {
		return "", fmt.Errorf("prepare worktree handoff path: %w", err)
	}
	return writer.HandoffPath(iteration), nil
}

func handoffExists(handoffPath string) (bool, error) {
	_, err := os.Stat(handoffPath)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("inspect implementer handoff %s: %w: %w", handoffPath, errHandoffDocumentInspection, err)
}

func recordWorktreeReviewDiff(worktreeRoot, runDir string, iteration int, diff string) (string, error) {
	writer, err := worktreeRunWriter(worktreeRoot, runDir)
	if err != nil {
		return "", fmt.Errorf("record worktree review diff: %w", err)
	}
	return writer.WriteReviewDiff(iteration, diff)
}

func worktreeRunWriter(worktreeRoot, runDir string) (*runrecord.Writer, error) {
	root, err := filepath.Abs(worktreeRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve worktree run artifact root: %w", err)
	}
	runName := filepath.Base(filepath.Clean(runDir))
	if runName == "." || runName == string(filepath.Separator) || runName == "" {
		return nil, errors.New("worktree run artifact directory is required")
	}
	return runrecord.CreateNamedWriter(root, runName)
}
