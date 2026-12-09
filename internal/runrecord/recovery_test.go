package runrecord

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCanRecoverWithoutForce(t *testing.T) {
	root := t.TempDir()
	target := Record{
		Directory: filepath.Join(root, "runs", "20261209T190000.000000000Z-42"), HasState: true,
		Metadata: Metadata{Kind: Implement, TicketRef: "#42"},
		State:    State{Status: Failed, Kind: Implement, TicketRef: "#42"},
	}
	for _, test := range []struct {
		name    string
		target  Record
		records []Record
		status  ObservedStatus
		want    bool
	}{
		{name: "failed implement", target: target, records: []Record{target}, status: ObservedFailed, want: true},
		{name: "cancelled implement", target: target, records: []Record{target}, status: ObservedCancelled, want: true},
		{name: "interrupted implement", target: target, records: []Record{target}, status: ObservedInterrupted, want: true},
		{name: "approved", target: target, records: []Record{target}, status: ObservedApproved},
		{name: "exhausted", target: target, records: []Record{target}, status: ObservedExhausted},
		{name: "review", target: reviewRecord(target), records: []Record{reviewRecord(target)}, status: ObservedFailed},
		{name: "recovered", target: target, records: []Record{target, {Metadata: Metadata{Predecessor: filepath.Base(target.Directory)}}}, status: ObservedFailed},
		{name: "newer Run for ticket", target: target, records: []Record{target, newerTicketRun(root, "#42")}, status: ObservedFailed},
		{name: "newer Run for another ticket", target: target, records: []Record{target, newerTicketRun(root, "#43")}, status: ObservedFailed, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := CanRecoverWithoutForce(test.records, test.target, test.status); got != test.want {
				t.Fatalf("CanRecoverWithoutForce() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestCanRecoverWithoutForceRequiresTicketReference(t *testing.T) {
	target := Record{
		Directory: filepath.Join(t.TempDir(), "runs", "unticketed"), HasState: true,
		Metadata: Metadata{Kind: Implement},
		State:    State{Status: Failed, Kind: Implement},
	}
	if CanRecoverWithoutForce([]Record{target}, target, ObservedFailed) {
		t.Fatal("CanRecoverWithoutForce() = true, want false without a ticket reference")
	}
}

func TestReaderReadRecords(t *testing.T) {
	root := t.TempDir()
	validRun := filepath.Join(RunsDirectory(root), "valid")
	invalidRun := filepath.Join(RunsDirectory(root), "invalid")
	for _, runDir := range []string{validRun, invalidRun} {
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(validRun, "metadata.txt"), []byte("Branch: feat/example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Write(Path(validRun), State{Status: Failed, Kind: Implement, TicketRef: "#42"}); err != nil {
		t.Fatal(err)
	}

	reader := NewReader(&readRecordsFileSystem{osFileSystem: osFileSystem{}, unreadableRun: invalidRun})
	records, err := reader.ReadRecords(root)
	if err != nil {
		t.Fatalf("ReadRecords() error = %v", err)
	}
	if len(records) != 1 || filepath.Base(records[0].Directory) != "valid" {
		t.Fatalf("ReadRecords() = %#v, want only the readable Run", records)
	}
	if _, err := NewReader(nil).ReadRecords(filepath.Join(root, "missing")); err == nil {
		t.Fatal("ReadRecords() error = nil, want missing Runs directory error")
	}
}

type readRecordsFileSystem struct {
	osFileSystem
	unreadableRun string
}

func (files *readRecordsFileSystem) ReadDir(name string) ([]os.DirEntry, error) {
	if name == files.unreadableRun {
		return nil, errors.New("Run directory is unreadable")
	}
	return files.osFileSystem.ReadDir(name)
}

func reviewRecord(record Record) Record {
	record.Metadata.Kind = Review
	record.State.Kind = Review
	return record
}

func newerTicketRun(root, ticketRef string) Record {
	return Record{
		Directory: filepath.Join(root, "runs", "20261209T200000.000000000Z-42"), HasState: true,
		Metadata: Metadata{Kind: Implement, TicketRef: ticketRef},
		State:    State{Status: Approved, Kind: Implement, TicketRef: ticketRef},
	}
}
