package fakestate

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReadFileWaitsForWriterFlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fake-state.json")
	if err := os.WriteFile(path, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(LockPath(path), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		t.Fatal(err)
	}

	done := make(chan []byte, 1)
	errCh := make(chan error, 1)
	go func() {
		body, err := ReadFile(path)
		if err != nil {
			errCh <- err
			return
		}
		done <- body
	}()

	select {
	case body := <-done:
		lock.Close()
		t.Fatalf("reader returned before the writer released the flock: %s", body)
	case err := <-errCh:
		lock.Close()
		t.Fatalf("reader failed while lock was held: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	if err := os.WriteFile(path, []byte(`{"v":2}`), 0o600); err != nil {
		lock.Close()
		t.Fatal(err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		lock.Close()
		t.Fatal(err)
	}
	lock.Close()

	select {
	case body := <-done:
		if string(body) != `{"v":2}` {
			t.Fatalf("flocked reader saw stale or partial state %s", body)
		}
	case err := <-errCh:
		t.Fatal(err)
	case <-time.After(2 * time.Second):
		t.Fatal("reader did not proceed after the writer released the flock")
	}
}
