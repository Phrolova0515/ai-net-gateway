package main

import "golang.org/x/sys/unix"

func swapBundle(staged, installed string) error {
	return unix.RenamexNp(staged, installed, unix.RENAME_SWAP)
}
