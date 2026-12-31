package main

import (
	"context"
	"unsafe"
)

// EnumDisplaySettingsW returns physical pixels even with DPI virtualization.
// DEVMODEW is 220 bytes with the same layout on Win32 and Win64.
func primaryDisplay(context.Context) displaySize {
	var mode struct {
		DeviceName                                    [32]uint16
		SpecVersion, DriverVersion, Size, DriverExtra uint16
		Fields                                        uint32
		Display                                       [16]byte
		Color, Duplex, YResolution, TTOption, Collate int16
		FormName                                      [32]uint16
		LogPixels                                     uint16
		BitsPerPel, Width, Height                     uint32
		Rest                                          [10]uint32
	}
	mode.Size = uint16(unsafe.Sizeof(mode))
	const currentSettings = 0xffffffff
	ok, _, _ := user32.NewProc("EnumDisplaySettingsW").Call(0, currentSettings, uintptr(unsafe.Pointer(&mode)))
	if ok == 0 {
		return displaySize{}
	}
	return displaySize{int(mode.Width), int(mode.Height)}
}
