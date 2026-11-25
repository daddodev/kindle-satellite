// Package battery reads the Kindle's battery level and charging state.
package battery

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Read returns the level, 0 to 100 or -1 when unknown, and whether the
// Kindle is charging.
func Read(ctx context.Context) (level int, charging bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// powerd is available even when the stock Kindle UI is stopped.
	raw := property(ctx, "battLevel")
	charging = property(ctx, "isCharging") == "1"
	paths, _ := filepath.Glob("/sys/class/power_supply/*")
	for _, path := range paths {
		if read(filepath.Join(path, "type")) != "Battery" {
			continue
		}
		if _, ok := parse(raw); !ok {
			raw = read(filepath.Join(path, "capacity"))
		}
		switch strings.ToLower(read(filepath.Join(path, "status"))) {
		case "charging", "full":
			charging = true
		case "discharging":
			charging = false
		}
		break
	}
	if n, ok := parse(raw); ok {
		return n, charging
	}
	return -1, charging
}

func parse(value string) (int, bool) {
	n, err := strconv.Atoi(value)
	return n, err == nil && n >= 0 && n <= 100
}

func property(ctx context.Context, name string) string {
	b, err := exec.CommandContext(ctx, "lipc-get-prop", "com.lab126.powerd", name).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func read(path string) string {
	b, _ := os.ReadFile(path)
	return strings.TrimSpace(string(b))
}
