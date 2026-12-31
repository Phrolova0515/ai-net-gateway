package main

import (
	"context"
	"sync"

	"github.com/ebitengine/purego"
)

// Go's cross-built macOS binary has CGO disabled. Keep CoreGraphics loaded
// for the process lifetime and release each copied display mode.
var readMacDisplay = sync.OnceValue(func() func() displaySize {
	lib, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return func() displaySize { return displaySize{} }
	}
	var mainDisplay func() uint32
	var copyMode func(uint32) uintptr
	var release func(uintptr)
	var width, height func(uintptr) uintptr
	purego.RegisterLibFunc(&mainDisplay, lib, "CGMainDisplayID")
	purego.RegisterLibFunc(&copyMode, lib, "CGDisplayCopyDisplayMode")
	purego.RegisterLibFunc(&release, lib, "CGDisplayModeRelease")
	purego.RegisterLibFunc(&width, lib, "CGDisplayModeGetPixelWidth")
	purego.RegisterLibFunc(&height, lib, "CGDisplayModeGetPixelHeight")
	return func() displaySize {
		mode := copyMode(mainDisplay())
		if mode == 0 {
			return displaySize{}
		}
		defer release(mode)
		return displaySize{int(width(mode)), int(height(mode))}
	}
})

func primaryDisplay(context.Context) displaySize { return readMacDisplay()() }
