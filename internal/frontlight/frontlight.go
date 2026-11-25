// Package frontlight reads and sets the Kindle's front light through
// powerd, in percent.
package frontlight

import (
	"context"
	"errors"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Light talks to powerd. Off the Kindle, where lipc is missing, it keeps
// the level in memory, so desktop runs still respond.
type Light struct {
	// max is powerd's highest intensity: 24 on a PW4.
	max     int
	percent int
}

// Read returns the current level.
func (l *Light) Read(ctx context.Context) int {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	l.max = 24
	if m, err := property(ctx, "flMaxIntensity"); err == nil && m > 0 {
		l.max = m
	}
	level, err := property(ctx, "flIntensity")
	if err != nil {
		return l.percent
	}
	l.percent = int(math.Round(float64(level) * 100 / float64(l.max)))
	return l.percent
}

// Set changes the light to percent, 0 to 100, and returns the level set.
func (l *Light) Set(ctx context.Context, percent int) (int, error) {
	percent = min(100, max(0, percent))
	if l.max == 0 {
		l.max = 24
	}
	level := int(math.Round(float64(percent) * float64(l.max) / 100))
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := exec.CommandContext(ctx, "lipc-set-prop", "com.lab126.powerd", "flIntensity", strconv.Itoa(level)).Run()
	if err != nil && !errors.Is(err, exec.ErrNotFound) {
		return l.percent, err
	}
	l.percent = percent
	return percent, nil
}

func property(ctx context.Context, name string) (int, error) {
	b, err := exec.CommandContext(ctx, "lipc-get-prop", "com.lab126.powerd", name).Output()
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(b)))
}
