package hadevice

import (
	"encoding/json"
	"testing"
)

func TestDiscovery(t *testing.T) {
	d := &Device{o: Options{DiscoveryPrefix: "homeassistant", DeviceID: "kindle", DeviceName: "Kindle"}, base: "kindle"}
	topics := d.discovery()
	want := []string{
		"homeassistant/sensor/kindle/battery/config",
		"homeassistant/binary_sensor/kindle/charging/config",
		"homeassistant/sensor/kindle/status/config",
		"homeassistant/light/kindle/frontlight/config",
		"homeassistant/button/kindle/sleep/config",
		"homeassistant/button/kindle/wake/config",
		"homeassistant/number/kindle/refresh/config",
	}
	if len(topics) != len(want) {
		t.Fatalf("%d topics", len(topics))
	}
	for _, topic := range want {
		var cfg map[string]any
		if err := json.Unmarshal(topics[topic], &cfg); err != nil {
			t.Fatalf("%s: %v", topic, err)
		}
		if cfg["availability_topic"] != "kindle/availability" || cfg["unique_id"] == "" {
			t.Fatalf("%s: %v", topic, cfg)
		}
	}
	var light map[string]any
	json.Unmarshal(topics["homeassistant/light/kindle/frontlight/config"], &light)
	if light["brightness_scale"] != float64(100) || light["brightness_command_topic"] != "kindle/light/brightness/set" {
		t.Fatalf("light: %v", light)
	}
}
