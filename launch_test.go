package main

import (
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/gofrs/flock"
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
	if err := saveJSON(path, instance{Addr: a.addr, Wake: a.wakeKey}); err != nil {
		t.Fatal(err)
	}
	if err := launch(dir, path, profile{}, launchOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-a.wake:
	default:
		t.Fatal("second instance didn't request focus")
	}
}
