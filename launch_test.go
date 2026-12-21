package main

import (
	"github.com/gofrs/flock"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestSecondLaunch(t *testing.T) {
	dir := t.TempDir()
	guard := flock.New(filepath.Join(dir, "session.lock"))
	if err := guard.Lock(); err != nil {
		t.Fatal(err)
	}
	defer guard.Unlock()
	a := &application{wakeKey: "test-wakeup", wake: make(chan struct{}, 1)}
	server := httptest.NewUnstartedServer(a)
	a.addr = server.Listener.Addr().String()
	server.Start()
	defer server.Close()
	path := filepath.Join(dir, "instance.json")
	if err := saveJSON(path, instance{a.addr, a.wakeKey}); err != nil {
		t.Fatal(err)
	}
	if err := launch(dir, path, profile{}, false, false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-a.wake:
	default:
		t.Fatal("second instance didn't request focus")
	}
}
