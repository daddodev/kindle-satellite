package input

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

const keyPower = 116

// WatchPowerKey sends on presses until ctx ends. While the Kindle UI is
// paused nothing else reacts to the button, so the dashboard has to. It
// reads every device that reports KEY_POWER: on the PW4 the button comes
// from the PMIC (bd71827-power), not from snvs-powerkey.
func WatchPowerKey(ctx context.Context, presses chan<- struct{}) error {
	paths := findPowerKeys()
	if len(paths) == 0 {
		return errors.New("no power key device found")
	}
	errs := make(chan error, len(paths))
	for _, path := range paths {
		go func() { errs <- readPowerKey(ctx, path, presses) }()
	}
	var all []error
	for range paths {
		all = append(all, <-errs)
	}
	return errors.Join(all...)
}

func readPowerKey(ctx context.Context, path string, presses chan<- struct{}) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		f.Close()
	}()
	long := strconv.IntSize / 8
	size := 2*long + 8
	buf := make([]byte, size*16)
	for {
		n, err := f.Read(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) {
				return ctx.Err()
			}
			return err
		}
		for off := 0; off+size <= n; off += size {
			ev := decode(buf[off:off+size], long)
			if ev.Type != evKey || ev.Code != keyPower || ev.Value != 1 {
				continue
			}
			select {
			case presses <- struct{}{}:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

func findPowerKeys() []string {
	caps, _ := filepath.Glob("/sys/class/input/event*/device/capabilities/key")
	var paths []string
	for _, c := range caps {
		b, err := os.ReadFile(c)
		if err != nil || !hasBit(string(b), keyPower) {
			continue
		}
		paths = append(paths, "/dev/input/"+filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(c)))))
	}
	return paths
}
