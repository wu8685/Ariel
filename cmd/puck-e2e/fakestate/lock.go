package fakestate

import (
	"os"
	"syscall"
)

// LockPath is the sidecar flock file used by the fake Codex writer (withState).
func LockPath(statePath string) string {
	return statePath + ".lock"
}

// WithLock holds an exclusive flock on statePath+".lock" for the duration of fn.
// The fake Codex writer and the harness must use this same lock file and lock
// type so a reader cannot observe a torn fake-state.json (#109).
func WithLock(statePath string, fn func() error) error {
	if statePath == "" {
		return fn()
	}
	lock, err := os.OpenFile(LockPath(statePath), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	return fn()
}

// ReadFile reads the fake Codex state file while holding the writer's flock.
func ReadFile(statePath string) ([]byte, error) {
	var body []byte
	err := WithLock(statePath, func() error {
		var readErr error
		body, readErr = os.ReadFile(statePath)
		return readErr
	})
	return body, err
}
