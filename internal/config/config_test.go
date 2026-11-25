package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExamplesLoad(t *testing.T) {
	k, err := LoadKindle("../../config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if k.Power.IdleSleep != 3*time.Minute || k.Power.WakeEvery != 15*time.Minute {
		t.Fatalf("power defaults: %+v", k.Power)
	}
	r, err := LoadRenderer("../../renderer.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if r.Frames.Quiet != 200*time.Millisecond || r.MQTT.DiscoveryPrefix != "homeassistant" {
		t.Fatalf("renderer defaults: %+v", r)
	}
}

func TestKindleValidation(t *testing.T) {
	_, err := LoadKindle(write(t, "power:\n  wake_every: 10s\n"))
	if err == nil || !strings.Contains(err.Error(), "renderer.url") || !strings.Contains(err.Error(), "wake_every") {
		t.Fatalf("err = %v", err)
	}
}

func TestUnknownFieldsFail(t *testing.T) {
	_, err := LoadRenderer(write(t, "page:\n  url: http://x\n  heigth: 3\n"))
	if err == nil || !strings.Contains(err.Error(), "heigth") {
		t.Fatalf("err = %v", err)
	}
}
