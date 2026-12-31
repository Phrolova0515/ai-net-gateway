package main

import "testing"

func TestX11Primary(t *testing.T) {
	one := "DP-1 connected 1920x1080+0+0 (normal)\n"
	two := "HDMI-1 connected 1280x720-1280+0 (normal)\n"
	for text, want := range map[string]displaySize{one: {1920, 1080}, one + two: {}, two + "DP-1 connected primary 2560x1440+0+0": {2560, 1440}, "DP-1 disconnected": {}} {
		if got := x11Display([]byte(text)); got != want {
			t.Fatal(text, got, want)
		}
	}
}
