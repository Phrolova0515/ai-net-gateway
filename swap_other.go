//go:build !darwin

package main

import "errors"

func swapBundle(string, string) error { return errors.ErrUnsupported }
