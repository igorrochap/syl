//go:build linux

package orchestration

import (
	"errors"
	"fmt"
	"syscall"
	"time"
)

type epollTerminalFilePoller struct {
	fd int
}

func newTerminalFilePoller(fd uintptr) (terminalFilePoller, error) {
	epollFD, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("create terminal input poller: %w", err)
	}
	input := int(fd)
	event := syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(input)}
	if err := syscall.EpollCtl(epollFD, syscall.EPOLL_CTL_ADD, input, &event); err != nil {
		closeErr := syscall.Close(epollFD)
		if errors.Is(err, syscall.EPERM) && closeErr == nil {
			return nil, errTerminalPollingUnsupported
		}
		if closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close terminal input poller: %w", closeErr))
		}
		return nil, fmt.Errorf("register terminal input: %w", err)
	}
	return epollTerminalFilePoller{fd: epollFD}, nil
}

func (poller epollTerminalFilePoller) Wait(timeout time.Duration) (bool, error) {
	var events [1]syscall.EpollEvent
	milliseconds := int(timeout / time.Millisecond)
	count, err := syscall.EpollWait(poller.fd, events[:], milliseconds)
	if errors.Is(err, syscall.EINTR) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("wait for terminal input: %w", err)
	}
	return count > 0, nil
}

func (poller epollTerminalFilePoller) Close() error {
	if err := syscall.Close(poller.fd); err != nil {
		return fmt.Errorf("close terminal input poller: %w", err)
	}
	return nil
}
