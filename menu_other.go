//go:build !linux

package main

func interactiveLinux() bool { return false }
func linuxMenu(string) error { return nil }
