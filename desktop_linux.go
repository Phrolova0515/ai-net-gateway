package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
)

func showError(err error) { fmt.Fprintln(os.Stderr, err) }
func desktop(dir, address string, wake, quit <-chan struct{}) error {
	fmt.Println("AI Net · 私人管理链接", address)
	ctx, done := signal.NotifyContext(context.Background(), shutdownSignals()...)
	defer done()
	select {
	case <-ctx.Done():
	case <-quit:
	}
	return nil
}
