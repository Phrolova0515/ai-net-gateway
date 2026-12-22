//go:build !linux

package main

import "errors"

func serviceGuard(string) error { return errors.New("仅支持 Linux 后台服务") }

func interactiveLinux() bool { return false }
func linuxMenu(string) error { return nil }
