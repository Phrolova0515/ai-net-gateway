package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// The resolution is measured in pixels of the primary desktop, not UI points.
// Sunshine and Moonlight must both be using the primary display.
type displaySize struct{ width, height int }

func (d displaySize) valid() bool {
	return d.width >= 320 && d.width <= 8192 && d.height >= 200 && d.height <= 8192 && d.width%2 == 0 && d.height%2 == 0
}

func (d displaySize) String() string { return fmt.Sprintf("%dx%d", d.width, d.height) }

// GS1 leaves seven reserved bytes after the magic string. Only send a
// display record to clients that requested it. The standard nonce and
// heartbeat follow unchanged. Old hosts skip this record.
const (
	desktopRequestDisplay = 1
	desktopDisplayReply   = 5
)

func writeDisplay(w io.Writer, d displaySize) error {
	if !d.valid() {
		d = displaySize{}
	}
	var msg [5]byte
	msg[0] = desktopDisplayReply
	binary.BigEndian.PutUint16(msg[1:], uint16(d.width))
	binary.BigEndian.PutUint16(msg[3:], uint16(d.height))
	_, err := w.Write(msg[:])
	return err
}

func checkDisplay(r io.Reader, local displaySize) error {
	var msg [4]byte
	if _, err := io.ReadFull(r, msg[:]); err != nil {
		return err
	}
	remote := displaySize{int(binary.BigEndian.Uint16(msg[:2])), int(binary.BigEndian.Uint16(msg[2:]))}
	if !remote.valid() {
		return errors.New("无法确认对端主屏的像素尺寸，请检查显示器或选择固定分辨率")
	}
	if remote != local {
		return fmt.Errorf("原生 1:1 需要两端主屏像素尺寸一致。本机 %s，对端 %s，请调整显示设置或选择固定分辨率", local, remote)
	}
	return nil
}
