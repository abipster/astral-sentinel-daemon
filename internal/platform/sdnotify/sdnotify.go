// Package sdnotify sends systemd service notifications (sd_notify) with the
// standard library only. It is platform code, outside internal/core (Rule 8):
// the daemon's command gives its Default to the loop as a loop.Notifier. Without $NOTIFY_SOCKET, as outside systemd or on a
// platform without unix datagram sockets, every call is a no-op.
package sdnotify

import (
	"os"
	"strconv"
	"time"
)

// The states the daemon sends. They are the same strings as loop's
// NotifyReady, NotifyWatchdog and NotifyStopping.
const (
	Ready    = "READY=1"
	Watchdog = "WATCHDOG=1"
	Stopping = "STOPPING=1"
)

// Notify sends state to the socket named by $NOTIFY_SOCKET. A name that
// starts with "@" is an abstract socket. With the variable unset it returns
// (false, nil); a socket that cannot be reached is an error.
func Notify(state string) (sent bool, err error) {
	addr := os.Getenv("NOTIFY_SOCKET")
	if addr == "" {
		return false, nil
	}
	if err := send(addr, state); err != nil {
		return false, err
	}
	return true, nil
}

// WatchdogInterval returns how often to send WATCHDOG=1: half of
// $WATCHDOG_USEC, as systemd recommends. ok is false when the variable is
// unset or invalid, or when $WATCHDOG_PID names another process.
func WatchdogInterval() (d time.Duration, ok bool) {
	if pid := os.Getenv("WATCHDOG_PID"); pid != "" {
		if n, err := strconv.Atoi(pid); err != nil || n != os.Getpid() {
			return 0, false
		}
	}
	usec, err := strconv.ParseInt(os.Getenv("WATCHDOG_USEC"), 10, 64)
	if err != nil || usec <= 0 {
		return 0, false
	}
	return time.Duration(usec) * time.Microsecond / 2, true
}

// Default sends to $NOTIFY_SOCKET. It is a loop.Notifier.
type Default struct{}

// Notify calls the package Notify.
func (Default) Notify(state string) (bool, error) { return Notify(state) }
