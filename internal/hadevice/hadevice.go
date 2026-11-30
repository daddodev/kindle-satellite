// Package hadevice makes the Kindle a Home Assistant device through MQTT
// discovery: battery, charging, status, the front light, the refresh
// interval, and Sleep and Wake buttons.
package hadevice

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"kindle-satellite/internal/render"
)

type Options struct {
	URL, Username, Password string
	DiscoveryPrefix         string
	DeviceID, DeviceName    string
	Commands                chan<- render.Command
	Log                     *slog.Logger
}

// Device publishes the Kindle's status and passes Home Assistant's
// commands on.
type Device struct {
	o      Options
	client mqtt.Client
	base   string

	mu        sync.Mutex
	last      *render.Status
	lastLight int
	// pending wakes publisher; done stops it.
	pending chan struct{}
	done    chan struct{}
}

// state is the JSON on <base>/state that every entity reads.
type state struct {
	Status   string `json:"status"`
	Battery  *int   `json:"battery"`
	Charging bool   `json:"charging"`
	Light    *int   `json:"light"`
	// RefreshEvery is in minutes.
	RefreshEvery int `json:"refresh_every"`
}

func Connect(o Options) (*Device, error) {
	d := &Device{o: o, base: o.DeviceID, lastLight: 50, pending: make(chan struct{}, 1), done: make(chan struct{})}
	opts := mqtt.NewClientOptions().
		AddBroker(o.URL).
		SetClientID(o.DeviceID+"-renderer").
		SetUsername(o.Username).
		SetPassword(o.Password).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(10*time.Second).
		SetWill(d.base+"/availability", "offline", 1, true).
		SetOnConnectHandler(d.onConnect).
		SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			o.Log.Warn("mqtt connection lost", "err", err)
		})
	d.client = mqtt.NewClient(opts)
	go d.publisher()
	// With SetConnectRetry the token completes once the first attempt is
	// made; later attempts run in the background.
	if t := d.client.Connect(); t.WaitTimeout(15*time.Second) && t.Error() != nil {
		return nil, t.Error()
	}
	return d, nil
}

func (d *Device) onConnect(c mqtt.Client) {
	d.o.Log.Info("mqtt connected", "broker", d.o.URL)
	for topic, payload := range d.discovery() {
		c.Publish(topic, 1, true, payload)
	}
	c.Publish(d.base+"/availability", 1, true, "online")
	d.wake()
	subs := map[string]mqtt.MessageHandler{
		d.base + "/light/set":            d.onLight,
		d.base + "/light/brightness/set": d.onBrightness,
		d.base + "/sleep/press":          d.onButton("sleep"),
		d.base + "/wake/press":           d.onButton("wake"),
		d.base + "/refresh/set":          d.onRefresh,
	}
	for topic, h := range subs {
		if t := c.Subscribe(topic, 1, h); t.Wait() && t.Error() != nil {
			d.o.Log.Warn("mqtt subscribe", "topic", topic, "err", t.Error())
		}
	}
}

// Publish records the Kindle's status; publisher sends it as retained
// state. It never blocks, so a stuck broker cannot hold up the frames.
func (d *Device) Publish(s render.Status) {
	d.mu.Lock()
	d.last = &s
	if s.Known && s.Device.Light > 0 {
		d.lastLight = s.Device.Light
	}
	d.mu.Unlock()
	d.wake()
}

func (d *Device) wake() {
	select {
	case d.pending <- struct{}{}:
	default:
	}
}

// publisher sends the newest status, after each change and each
// reconnect.
func (d *Device) publisher() {
	for {
		select {
		case <-d.done:
			return
		case <-d.pending:
		}
		d.mu.Lock()
		last := d.last
		d.mu.Unlock()
		if last == nil || !d.client.IsConnectionOpen() {
			continue
		}
		d.publish(*last)
	}
}

func (d *Device) publish(s render.Status) {
	st := state{Status: s.State, Charging: s.Device.Charging, RefreshEvery: int(s.Refresh / time.Minute)}
	if s.Known {
		light := s.Device.Light
		st.Light = &light
		if s.Device.Battery >= 0 {
			battery := s.Device.Battery
			st.Battery = &battery
		}
	}
	b, _ := json.Marshal(st)
	d.client.Publish(d.base+"/state", 1, true, b).WaitTimeout(10 * time.Second)
}

func (d *Device) onLight(_ mqtt.Client, m mqtt.Message) {
	switch strings.ToUpper(strings.TrimSpace(string(m.Payload()))) {
	case "ON":
		d.mu.Lock()
		light := d.lastLight
		d.mu.Unlock()
		d.send(render.Command{Type: "light", Light: light})
	case "OFF":
		d.send(render.Command{Type: "light", Light: 0})
	}
}

func (d *Device) onBrightness(_ mqtt.Client, m mqtt.Message) {
	n, err := strconv.Atoi(strings.TrimSpace(string(m.Payload())))
	if err != nil {
		d.o.Log.Warn("mqtt brightness", "payload", string(m.Payload()))
		return
	}
	d.send(render.Command{Type: "light", Light: n})
}

// onRefresh takes the refresh interval in minutes. Home Assistant
// publishes it retained, so the renderer gets it back after a restart.
func (d *Device) onRefresh(_ mqtt.Client, m mqtt.Message) {
	n, err := strconv.ParseFloat(strings.TrimSpace(string(m.Payload())), 64)
	if err != nil || n < 0 {
		d.o.Log.Warn("mqtt refresh", "payload", string(m.Payload()))
		return
	}
	d.send(render.Command{Type: "refresh", Refresh: time.Duration(n * float64(time.Minute))})
}

// SetRefresh sets the refresh interval as Home Assistant would: retained on
// the command topic, so a reconnect brings back this value, not an older
// one. The renderer hears it through onRefresh.
func (d *Device) SetRefresh(every time.Duration) error {
	payload := strconv.FormatFloat(every.Minutes(), 'f', -1, 64)
	t := d.client.Publish(d.base+"/refresh/set", 1, true, payload)
	if !t.WaitTimeout(10 * time.Second) {
		return fmt.Errorf("mqtt: publish timed out")
	}
	return t.Error()
}

func (d *Device) onButton(kind string) mqtt.MessageHandler {
	return func(mqtt.Client, mqtt.Message) { d.send(render.Command{Type: kind}) }
}

func (d *Device) send(c render.Command) {
	// Paho calls handlers on its own goroutine; a full channel would stall
	// every subscription, so a command that cannot queue is dropped.
	select {
	case d.o.Commands <- c:
	default:
		d.o.Log.Warn("command dropped", "type", c.Type)
	}
}

func (d *Device) Close() {
	close(d.done)
	d.client.Publish(d.base+"/availability", 1, true, "offline").WaitTimeout(2 * time.Second)
	d.client.Disconnect(500)
}

// discovery returns Home Assistant's discovery topics and their payloads.
func (d *Device) discovery() map[string][]byte {
	device := map[string]any{
		"identifiers":  []string{d.o.DeviceID},
		"name":         d.o.DeviceName,
		"manufacturer": "Amazon",
		"model":        "Kindle (kindle-satellite)",
	}
	common := func(id, name string) map[string]any {
		return map[string]any{
			"unique_id":          d.o.DeviceID + "_" + id,
			"object_id":          d.o.DeviceID + "_" + id,
			"name":               name,
			"device":             device,
			"availability_topic": d.base + "/availability",
		}
	}
	with := func(m map[string]any, kv ...any) map[string]any {
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	stateTopic := d.base + "/state"
	entities := map[string]map[string]any{
		"sensor/battery": with(common("battery", "Batteria"),
			"state_topic", stateTopic,
			"value_template", "{{ value_json.battery }}",
			"device_class", "battery",
			"unit_of_measurement", "%",
			"state_class", "measurement"),
		"binary_sensor/charging": with(common("charging", "In carica"),
			"state_topic", stateTopic,
			"value_template", "{{ 'ON' if value_json.charging else 'OFF' }}",
			"device_class", "battery_charging"),
		"sensor/status": with(common("status", "Stato"),
			"state_topic", stateTopic,
			"value_template", "{{ value_json.status }}",
			"device_class", "enum",
			"options", []string{"awake", "asleep", "offline"}),
		"light/frontlight": with(common("frontlight", "Luce frontale"),
			"state_topic", stateTopic,
			"state_value_template", "{{ 'ON' if (value_json.light or 0) > 0 else 'OFF' }}",
			"command_topic", d.base+"/light/set",
			"brightness_state_topic", stateTopic,
			"brightness_value_template", "{{ value_json.light or 0 }}",
			"brightness_command_topic", d.base+"/light/brightness/set",
			"brightness_scale", 100,
			"on_command_type", "brightness"),
		"number/refresh": with(common("refresh", "Intervallo di aggiornamento"),
			"state_topic", stateTopic,
			"value_template", "{{ value_json.refresh_every }}",
			"command_topic", d.base+"/refresh/set",
			"retain", true,
			"min", 0,
			"max", 1440,
			"step", 1,
			"mode", "box",
			"unit_of_measurement", "min",
			"entity_category", "config",
			"icon", "mdi:timer-refresh"),
		"button/sleep": with(common("sleep", "Metti in pausa"),
			"command_topic", d.base+"/sleep/press",
			"icon", "mdi:sleep"),
		"button/wake": with(common("wake", "Riattiva"),
			"command_topic", d.base+"/wake/press",
			"icon", "mdi:power"),
	}
	out := map[string][]byte{}
	for path, cfg := range entities {
		b, err := json.Marshal(cfg)
		if err != nil {
			panic(fmt.Sprintf("discovery %s: %v", path, err))
		}
		component, id, _ := strings.Cut(path, "/")
		out[fmt.Sprintf("%s/%s/%s/%s/config", d.o.DiscoveryPrefix, component, d.o.DeviceID, id)] = b
	}
	return out
}
