//go:build darwin

package orchestration

import (
	"errors"
	"fmt"
	"syscall"
	"time"
)

type selectTerminalFilePoller struct {
	fd int
}

func newTerminalFilePoller(fd uintptr) (terminalFilePoller, error) {
	const bitsPerWord = 32
	if fd >= uintptr(len(syscall.FdSet{}.Bits)*bitsPerWord) {
		return nil, fmt.Errorf("terminal input descriptor %d exceeds select capacity", fd)
	}
	return selectTerminalFilePoller{fd: int(fd)}, nil
}

func (poller selectTerminalFilePoller) Wait(timeout time.Duration) (bool, error) {
	var readable syscall.FdSet
	readable.Bits[poller.fd/32] |= int32(1) << (poller.fd % 32)
	timeoutValue := syscall.NsecToTimeval(timeout.Nanoseconds())
	if err := syscall.Select(poller.fd+1, &readable, nil, nil, &timeoutValue); err != nil {
		if errors.Is(err, syscall.EINTR) {
			return false, nil
		}
		return false, fmt.Errorf("select terminal input: %w", err)
	}
	return readable.Bits[poller.fd/32]&(int32(1)<<(poller.fd%32)) != 0, nil
}

func (selectTerminalFilePoller) Close() error { return nil }
