//go:build !windows

package main

import (
	"os/exec"
	"runtime"
)

func attachConsole()        {}
func hideConsole(*exec.Cmd) {}
func openLogin(url string) error {
	tool := "xdg-open"
	if runtime.GOOS == "darwin" {
		tool = "/usr/bin/open"
	}
	return exec.Command(tool, url).Run()
}
