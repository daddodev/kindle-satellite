package input

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"kindle-satellite/internal/config"
	"kindle-satellite/internal/protocol"
)

type Device struct {
	Path string
	Name string
	f    *os.File
	tr   *Tracker
}

// input_absinfo from linux/input.h.
type absInfo struct {
	Value, Minimum, Maximum, Fuzz, Flat, Resolution int32
}

const (
	evIOCGRAB     = 0x40044590 // _IOW('E', 0x90, int)
	evIOCGABSBase = 0x80184540 // _IOR('E', 0x40, struct input_absinfo)
)

// Open opens the touch device, reads its coordinate range and grabs it so
// the stopped Kindle UI cannot react to the same touches.
func Open(cfg config.Touch, screen image.Point) (*Device, error) {
	path := cfg.Device
	if path == "" {
		var err error
		if path, err = findTouch(); err != nil {
			return nil, err
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	xi, errX := getAbs(f, absMTPositionX)
	yi, errY := getAbs(f, absMTPositionY)
	if errX != nil || errY != nil || xi.Maximum == 0 {
		xi, errX = getAbs(f, absX)
		yi, errY = getAbs(f, absY)
	}
	if err := errors.Join(errX, errY); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: reading touch range: %w", path, err)
	}
	if err := ioctl(f, evIOCGRAB, 1); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: grab: %w", path, err)
	}
	name, _ := os.ReadFile(filepath.Join("/sys/class/input", filepath.Base(path), "device/name"))
	t := Transform{
		MinX: xi.Minimum, MaxX: xi.Maximum, MinY: yi.Minimum, MaxY: yi.Maximum,
		Width: screen.X, Height: screen.Y,
		SwapXY: cfg.SwapXY, InvertX: cfg.InvertX, InvertY: cfg.InvertY,
	}
	return &Device{Path: path, Name: strings.TrimSpace(string(name)), f: f, tr: NewTracker(t)}, nil
}

func (d *Device) Transform() Transform { return d.tr.T }

// Run sends the fingers down after each change to out until ctx ends or
// the device fails.
func (d *Device) Run(ctx context.Context, out chan<- []protocol.Point) error {
	go func() {
		<-ctx.Done()
		d.f.Close()
	}()
	// input_event is two C longs of timestamp, then u16 type, u16 code and
	// s32 value: 16 bytes on the Kindle's 32-bit ARM, 24 on 64-bit hosts.
	long := strconv.IntSize / 8
	size := 2*long + 8
	buf := make([]byte, size*64)
	for {
		n, err := d.f.Read(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) {
				return ctx.Err()
			}
			return err
		}
		for off := 0; off+size <= n; off += size {
			ev := decode(buf[off:off+size], long)
			if pts, ok := d.tr.Feed(ev); ok {
				select {
				case out <- pts:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
	}
}

func decode(b []byte, long int) Event {
	le := binary.LittleEndian
	var sec, usec int64
	if long == 8 {
		sec, usec = int64(le.Uint64(b)), int64(le.Uint64(b[8:]))
	} else {
		sec, usec = int64(int32(le.Uint32(b))), int64(int32(le.Uint32(b[4:])))
	}
	t := b[2*long:]
	return Event{
		Time:  time.Unix(sec, usec*1000),
		Type:  le.Uint16(t),
		Code:  le.Uint16(t[2:]),
		Value: int32(le.Uint32(t[4:])),
	}
}

// findTouch returns the first event device that reports multi-touch X.
func findTouch() (string, error) {
	caps, _ := filepath.Glob("/sys/class/input/event*/device/capabilities/abs")
	for _, c := range caps {
		b, err := os.ReadFile(c)
		if err != nil {
			continue
		}
		if hasBit(string(b), absMTPositionX) || hasBit(string(b), absX) {
			ev := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(c))))
			return "/dev/input/" + ev, nil
		}
	}
	return "", errors.New("no touch device found; set touch.device")
}

// hasBit reads a sysfs capability bitmap: hex words of C long size, most
// significant first, separated by spaces.
func hasBit(bitmap string, bit uint) bool {
	words := strings.Fields(bitmap)
	n := new(big.Int)
	for _, w := range words {
		v, ok := new(big.Int).SetString(w, 16)
		if !ok {
			return false
		}
		n.Lsh(n, uint(strconv.IntSize))
		n.Or(n, v)
	}
	return n.Bit(int(bit)) == 1
}

func getAbs(f *os.File, code uint) (absInfo, error) {
	var info absInfo
	err := ioctl(f, uintptr(evIOCGABSBase+code), uintptr(unsafe.Pointer(&info)))
	return info, err
}

// ioctl goes through SyscallConn because File.Fd would switch the file to
// blocking mode, and then Close could no longer interrupt Run's Read.
func ioctl(f *os.File, req, arg uintptr) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if err := rc.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, req, arg)
	}); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}
