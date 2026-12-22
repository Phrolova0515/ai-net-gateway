package main

import (
	"errors"
	"path/filepath"

	"github.com/gofrs/flock"
)

// Each task owns a distinct shared lock. A menu update needs exclusive access
// across processes, including while systemd is replacing the running service.
type workGate string

func serviceGate(dir string) workGate { return workGate(filepath.Join(dir, "update.lock")) }

func (gate workGate) enter() (func(), error) {
	if gate == "" {
		return func() {}, nil
	}
	return gate.acquire(false)
}

func (gate workGate) acquire(update bool) (func(), error) {
	lock := flock.New(string(gate))
	try := lock.TryRLock
	if update {
		try = lock.TryLock
	}
	ok, err := try()
	if err != nil {
		return nil, err
	}
	if !ok {
		if update {
			return nil, errors.New("已有更新、任务或终端会话正在运行，请稍后再更新")
		}
		return nil, errors.New("后台服务正在更新，请稍后重试")
	}
	return func() { _ = lock.Unlock() }, nil
}
