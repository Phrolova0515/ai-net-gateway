package main

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"time"
)

var outputMode = regexp.MustCompile(`(?m)^\S+ connected (primary )?([0-9]+)x([0-9]+)[+-][0-9]+[+-][0-9]+`)

func x11Display(out []byte) displaySize {
	matches := outputMode.FindAllSubmatch(out, -1)
	for _, m := range matches {
		if len(matches) > 1 && len(m[1]) == 0 {
			continue
		}
		width, _ := strconv.Atoi(string(m[2]))
		height, _ := strconv.Atoi(string(m[3]))
		return displaySize{width, height}
	}
	return displaySize{}
}

func primaryDisplay(ctx context.Context) displaySize {
	// Xwayland can report logical rather than physical dimensions.
	if os.Getenv("DISPLAY") == "" || os.Getenv("WAYLAND_DISPLAY") != "" {
		return displaySize{}
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(ctx, "xrandr", "--current").Output()
	if err != nil {
		return displaySize{}
	}
	return x11Display(out)
}
