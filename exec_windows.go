//go:build windows

package main

import (
	"os/exec"
	"strconv"
)

func configureExecProcess(c *exec.Cmd) {
	hideConsole(c)
	c.Cancel = func() error {
		if c.Process == nil {
			return nil
		}
		kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(c.Process.Pid))
		hideConsole(kill)
		if err := kill.Run(); err != nil {
			return c.Process.Kill()
		}
		return nil
	}
}
