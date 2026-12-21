package main

import (
	"fmt"
	"os"
)

func showError(err error) { fmt.Fprintln(os.Stderr, err) }
func desktop(dir, address string, wake, quit <-chan struct{}) error {
	fmt.Println("AI Net · 私人管理链接", address)
	<-quit
	return nil
}
