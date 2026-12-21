package main

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
)

type execute func(context.Context, Device, string, string) (string, error)

var username = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_.-]{0,62}$`)

func command(os, check string) string {
	switch strings.ToLower(os) {
	case "linux", "darwin", "macos", "freebsd", "openbsd":
		return map[string]string{"system": "uname -smr", "uptime": "uptime", "disk": "df -h /"}[check]
	case "windows":
		return map[string]string{
			"system": `powershell.exe -NoProfile -NonInteractive -Command "[Console]::OutputEncoding=[Text.UTF8Encoding]::new(); [System.Environment]::OSVersion.VersionString"`,
			"uptime": `powershell.exe -NoProfile -NonInteractive -Command "[Console]::OutputEncoding=[Text.UTF8Encoding]::new(); New-TimeSpan -Start (Get-CimInstance Win32_OperatingSystem).LastBootUpTime | Select-Object Days,Hours,Minutes"`,
			"disk":   `powershell.exe -NoProfile -NonInteractive -Command "[Console]::OutputEncoding=[Text.UTF8Encoding]::new(); Get-PSDrive -Name ($env:SystemDrive.TrimEnd(':')) | Select-Object Used,Free"`,
		}[check]
	}
	return ""
}

type cappedOutput struct {
	strings.Builder
	truncated bool
}

func (w *cappedOutput) Write(p []byte) (int, error) {
	n := len(p)
	if left := 16384 - w.Len(); n > left {
		p = p[:left]
		w.truncated = true
	}
	_, err := w.Builder.Write(p)
	return n, err
}

func sshArgs(d Device, user, cmd string) []string {
	return []string{"-F", "none", "-n", "-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=6",
		"-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-o", "StrictHostKeyChecking=yes", "-o", "UpdateHostKeys=no",
		"-o", "PreferredAuthentications=publickey", "-l", user, d.IP, cmd}
}

func ssh(ctx context.Context, d Device, user, cmd string) (string, error) {
	c := exec.CommandContext(ctx, "ssh", sshArgs(d, user, cmd)...)
	return capture(c)
}

func localCheck(parent context.Context, check string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	cmd := command(runtime.GOOS, check)
	if cmd == "" {
		return "", fmt.Errorf("不支持该检查项")
	}
	if runtime.GOOS == "windows" {
		_, script, _ := strings.Cut(cmd, "-Command ")
		script = "$ErrorActionPreference='Stop'; " + strings.Trim(script, "\"")
		return capture(exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script))
	}
	parts := strings.Fields(cmd)
	return capture(exec.CommandContext(ctx, parts[0], parts[1:]...))
}

func capture(c *exec.Cmd) (string, error) {
	hideConsole(c)
	var out cappedOutput
	c.Stdout = &out
	c.Stderr = &out
	c.WaitDelay = time.Second
	err := c.Run()
	if out.truncated {
		out.WriteString("\n… 输出已截断")
	}
	return strings.TrimSpace(out.String()), err
}

func simulate(ctx context.Context, d Device, user, cmd string) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(1100 * time.Millisecond):
	}
	if d.OS == "Windows" {
		switch cmd {
		case command(d.OS, "system"):
			return "Microsoft Windows [Version 10.0.26100.1]", nil
		case command(d.OS, "uptime"):
			return "Days Hours Minutes\n   3     4      18", nil
		default:
			return "        Used         Free\n 96636764160 171798691840", nil
		}
	}
	switch cmd {
	case command(d.OS, "system"):
		arch := "aarch64"
		if d.ID == "gpu-server" {
			arch = "x86_64"
		}
		return fmt.Sprintf("Linux 6.1.0 %s", arch), nil
	case command(d.OS, "uptime"):
		return "up 3 days, 04:18, 1 user, load average: 0.12, 0.09, 0.07", nil
	default:
		return "Filesystem Size Used Avail Use% Mount\n/dev/root   58G  12G   46G  21% /", nil
	}
}
