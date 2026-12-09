package runrecord

import (
	"path/filepath"
	"strings"
)

// CanRecoverWithoutForce reports whether a Run is an eligible ticket-based Recovery target.
func CanRecoverWithoutForce(records []Record, target Record, status ObservedStatus) bool {
	if !target.HasState || target.Metadata.Kind != Implement || !recoverableObservedStatus(status) {
		return false
	}
	ticketRef := recordTicketReference(target)
	if ticketRef == "" {
		return false
	}
	if RecoveryForRun(records, target) != "" {
		return false
	}
	return !HasNewerRunForTicket(records, target)
}

// RecoveryForRun returns the Run ID of target's Recovery, if one exists.
func RecoveryForRun(records []Record, target Record) string {
	name := filepath.Base(target.Directory)
	for _, record := range records {
		if record.Metadata.Predecessor == name {
			return filepath.Base(record.Directory)
		}
	}
	return ""
}

// HasNewerRunForTicket reports whether a later implement Run matches target's ticket.
func HasNewerRunForTicket(records []Record, target Record) bool {
	targetName := filepath.Base(target.Directory)
	ticketRef := recordTicketReference(target)
	if ticketRef == "" {
		return false
	}
	for _, record := range records {
		if filepath.Base(record.Directory) > targetName && record.Metadata.Kind == Implement && MatchesTicketReference(record, ticketRef) {
			return true
		}
	}
	return false
}

func recoverableObservedStatus(status ObservedStatus) bool {
	switch status {
	case ObservedFailed, ObservedCancelled, ObservedInterrupted:
		return true
	default:
		return false
	}
}

// MatchesTicketReference reports whether record has ticketRef, including legacy Run names.
func MatchesTicketReference(record Record, ticketRef string) bool {
	if record.Metadata.TicketRef != "" {
		return record.Metadata.TicketRef == ticketRef
	}
	if record.State.TicketRef != "" {
		return record.State.TicketRef == ticketRef
	}
	return strings.HasSuffix(filepath.Base(record.Directory), "-"+strings.TrimPrefix(ticketRef, "#"))
}

// FormatRecoveryCommand returns the command for continuing a ticket's broken implement Run.
func FormatRecoveryCommand(ticketRef string) string {
	if strings.TrimSpace(ticketRef) == "" {
		return ""
	}
	return "syl recover " + ticketRef
}

func recordTicketReference(record Record) string {
	if record.Metadata.TicketRef != "" {
		return record.Metadata.TicketRef
	}
	if record.State.TicketRef != "" {
		return record.State.TicketRef
	}
	if number := LegacyTicketNumber(filepath.Base(record.Directory)); number != "" {
		return "#" + number
	}
	return ""
}
