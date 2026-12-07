package orchestration

import (
	"errors"
	"time"
)

var (
	errTerminalReadCanceled       = errors.New("terminal answer read canceled")
	errTerminalPollingUnsupported = errors.New("terminal file polling is unsupported on this platform")
)

type terminalFilePoller interface {
	Wait(time.Duration) (bool, error)
	Close() error
}
