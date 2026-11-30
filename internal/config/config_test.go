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
	if k.Power.IdleSleep != 3*time.Minute {
		t.Fatalf("power defaults: %+v", k.Power)
	}
	r, err := LoadRenderer("../../renderer.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if r.Frames.Quiet != 200*time.Millisecond || r.MQTT.DiscoveryPrefix != "homeassistant" || r.Kindle.RefreshEvery != 0 {
		t.Fatalf("renderer defaults: %+v", r)
	}
}

func TestKindleValidation(t *testing.T) {
	_, err := LoadKindle(write(t, "power:\n  idle_sleep: 1m\n"))
	if err == nil || !strings.Contains(err.Error(), "renderer.url") {
		t.Fatalf("err = %v", err)
	}
	_, err = LoadRenderer(write(t, "page:\n  url: http://x\nkindle:\n  refresh_every: 10s\n"))
	if err == nil || !strings.Contains(err.Error(), "refresh_every") {
		t.Fatalf("err = %v", err)
	}
}

func TestUnknownFieldsFail(t *testing.T) {
	_, err := LoadRenderer(write(t, "page:\n  url: http://x\n  heigth: 3\n"))
	if err == nil || !strings.Contains(err.Error(), "heigth") {
		t.Fatalf("err = %v", err)
	}
}

func TestPageStorageAndScale(t *testing.T) {
	dir := t.TempDir()
	login := filepath.Join(dir, "login")
	if err := os.WriteFile(login, []byte("{\"token\":\"t\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := LoadRenderer(write(t, "page:\n  url: https://x/\n  scale: 2\n  local_storage:\n    myass.login: "+login+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	items, err := r.Page.Storage()
	if err != nil || items["myass.login"] != `{"token":"t"}` || r.Page.Scale != 2 {
		t.Fatalf("items %v, scale %v, err %v", items, r.Page.Scale, err)
	}
	_, err = LoadRenderer(write(t, "page:\n  url: file:///x.html\n  scale: 0.5\n  local_storage:\n    k: /f\n"))
	if err == nil || !strings.Contains(err.Error(), "page.scale") || !strings.Contains(err.Error(), "local_storage") {
		t.Fatalf("err = %v", err)
	}
	if tok, err := r.MCP.Token(); tok != "" || err != nil {
		t.Fatalf("mcp without a token file: %q %v", tok, err)
	}
}
