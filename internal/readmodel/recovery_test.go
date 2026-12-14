package readmodel

import (
	"errors"
	"os"
	"testing"

	"github.com/igorrochap/syl/internal/sylhome"
)

type recoveryIndexFileSystem struct {
	dirErr   error
	dirCalls int
}

func (files *recoveryIndexFileSystem) ReadDir(string) ([]os.DirEntry, error) {
	files.dirCalls++
	return nil, files.dirErr
}

func (*recoveryIndexFileSystem) ReadFile(string) ([]byte, error) {
	return nil, os.ErrNotExist
}

func (*recoveryIndexFileSystem) Stat(string) (os.FileInfo, error) {
	return nil, os.ErrNotExist
}

func (*recoveryIndexFileSystem) EvalSymlinks(path string) (string, error) {
	return path, nil
}

func TestRecoveryIndexUsesInjectedFileSystemAndHandlesMissingRunsDirectory(t *testing.T) {
	files := &recoveryIndexFileSystem{dirErr: os.ErrNotExist}
	reader := NewReaderWithFileSystemAndProcessLiveness(sylhome.Dir{}, files, nil, nil)
	recoveries, err := reader.readRecoveryLinks("/project/.syl/runs")
	if err != nil || len(recoveries) != 0 || files.dirCalls != 1 {
		t.Fatalf("readRecoveryLinks() = %#v, %v after %d injected reads; want empty links without error", recoveries, err, files.dirCalls)
	}
}

func TestProjectRecoveryLinksReturnsReadError(t *testing.T) {
	wantErr := errors.New("Run history is unreadable")
	files := &recoveryIndexFileSystem{dirErr: wantErr}
	reader := NewReaderWithFileSystemAndProcessLiveness(sylhome.Dir{}, files, nil, nil)
	if _, err := reader.projectRecoveryLinks("/project"); !errors.Is(err, wantErr) {
		t.Fatalf("projectRecoveryLinks() error = %v, want %v", err, wantErr)
	}
}
