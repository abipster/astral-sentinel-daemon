//go:build windows

package sdnotify

// send is a no-op where systemd does not run.
func send(string, string) error { return nil }
