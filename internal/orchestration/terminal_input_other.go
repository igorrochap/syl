//go:build !darwin && !linux

package orchestration

func newTerminalFilePoller(uintptr) (terminalFilePoller, error) {
	return nil, errTerminalPollingUnsupported
}
