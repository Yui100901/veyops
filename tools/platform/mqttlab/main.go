// Command mqttlab is an isolated integration fixture. It is never linked
// into the veyops executable. Each broker or client runs in its own process.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Yui100901/veyops/internal/mqttlink"
	"github.com/eclipse/paho.golang/paho"
	mqtt "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/listeners"
	"github.com/mochi-mqtt/server/v2/packets"
)

type acl struct {
	mqtt.HookBase
	config mqttlink.Config
}

func (h *acl) ID() string           { return "per-device" }
func (h *acl) Provides(b byte) bool { return b == mqtt.OnACLCheck || b == mqtt.OnConnectAuthenticate }
func labDevice(name string) bool {
	return name == "lamp-a" || name == "lamp-b" || name == "sensor-a" || name == "sensor-b"
}

func (h *acl) OnConnectAuthenticate(_ *mqtt.Client, p packets.Packet) bool {
	name := string(p.Connect.Username)
	v := os.Getenv("LAB_" + name)
	return (name == "platform" || labDevice(name)) && len(v) > 10 && string(p.Connect.Password) == v
}
func (h *acl) OnACLCheck(c *mqtt.Client, topic string, write bool) bool {
	name := string(c.Properties.Username)
	if strings.HasPrefix(topic, h.config.Prefix+"/+/") && !write && name == "platform" {
		for k := range h.config.Topics {
			if k != "COMMAND" && topic == h.config.Topic("+", k) {
				return true
			}
		}
	}
	id, kind := h.config.Decode(topic)
	if kind == "" || !labDevice(id) {
		return false
	}
	if name == "platform" {
		return write == (kind == "COMMAND")
	}
	return id == name && write != (kind == "COMMAND")
}

type object = map[string]any
type operation struct {
	Op, Topic string
	Body      json.RawMessage
	Retain    bool
}

var output sync.Mutex

func emit(v object) { output.Lock(); defer output.Unlock(); _ = json.NewEncoder(os.Stdout).Encode(v) }
func loop(run func(operation) error) error {
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var cmd operation
		if err := json.Unmarshal(in.Bytes(), &cmd); err != nil {
			return err
		}
		if cmd.Op == "close" {
			return nil
		}
		emit(object{"ok": run(cmd) == nil})
	}
	return in.Err()
}

func broker(e mqttlink.Endpoint) error {
	cert, err := tls.LoadX509KeyPair(os.Getenv("LAB_CERT"), os.Getenv("LAB_KEY"))
	if err != nil {
		return err
	}
	server := mqtt.New(&mqtt.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), InlineClient: true})
	if err = server.AddHook(&acl{config: e.Config}, nil); err != nil {
		return err
	}
	config := listeners.Config{ID: "lab", Address: e.Pinned, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}}
	var listener listeners.Listener
	if e.Transport == "WSS" {
		listener = &wsListener{config: config, path: e.Path}
	} else {
		listener = listeners.NewTCP(config)
	}
	if err = server.AddListener(listener); err != nil {
		return err
	}
	if err = server.Serve(); err != nil {
		return err
	}
	defer server.Close()
	emit(object{"ready": true, "address": listener.Address()})
	// Only the test harness may inject broker-side repeats and expired commands.
	return loop(func(r operation) error { return server.Publish(r.Topic, r.Body, r.Retain, 1) })
}

// Store applied operations before exposing a simulated change of brightness.
// This small example models an idempotent setter. A real actuator should
// persist the effect and operation in the same durable transaction.
type light struct {
	file *os.File
	seen map[string]bool
	name string
}

func (l *light) receive(p *paho.Publish) {
	var c struct {
		Type        string
		ExternalID  string
		OperationID string
		DeadlineAt  int64
		Parameters  struct{ Level *int }
	}
	outcome := "REJECTED"
	if p.QoS == 1 && !p.Retain && json.Unmarshal(p.Payload, &c) == nil && c.Type == "COMMAND" && c.ExternalID == l.name && c.OperationID != "" && c.Parameters.Level != nil && *c.Parameters.Level >= 0 && *c.Parameters.Level <= 100 {
		switch {
		case c.DeadlineAt <= time.Now().UnixMilli():
			outcome = "EXPIRED"
		case l.seen[c.OperationID]:
			outcome = "DUPLICATE"
		default:
			if err := json.NewEncoder(l.file).Encode(object{"operationId": c.OperationID, "level": *c.Parameters.Level}); err == nil && l.file.Sync() == nil {
				l.seen[c.OperationID] = true
				outcome = "APPLIED"
			}
		}
	}
	emit(object{"command": json.RawMessage(p.Payload), "outcome": outcome, "qos": p.QoS, "retained": p.Retain, "effects": len(l.seen)})
}

func device(e mqttlink.Endpoint) error {
	path := os.Getenv("LAB_STORE")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	l := light{file: f, seen: map[string]bool{}, name: e.Username}
	in := bufio.NewScanner(f)
	for in.Scan() {
		var old struct{ OperationID string }
		if json.Unmarshal(in.Bytes(), &old) != nil {
			return errors.New("invalid operation record")
		}
		l.seen[old.OperationID] = true
	}
	if err = in.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	e.Password = os.Getenv("LAB_PASSWORD")
	c, err := mqttlink.Connect(ctx, e, "device-"+e.Username, l.receive)
	if err != nil {
		return err
	}
	defer c.Close()
	if err = c.SubscribeTopics(ctx, []string{e.Topic(e.Username, "COMMAND")}); err != nil {
		return err
	}
	emit(object{"ready": true})
	return loop(func(r operation) error {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		if r.Op == "subscribe" {
			return c.SubscribeTopics(ctx, []string{r.Topic})
		}
		return c.PublishFrame(ctx, r.Topic, r.Body, r.Retain, 0)
	})
}

func run() error {
	var e mqttlink.Endpoint
	if err := json.Unmarshal([]byte(os.Getenv("LAB_CONFIG")), &e.Config); err != nil {
		return err
	}
	if err := e.Normalize(); err != nil {
		return err
	}
	e.Pinned = os.Getenv("LAB_ADDRESS")
	e.Host = os.Getenv("LAB_HOST")
	if e.Username == "" {
		return broker(e)
	}
	return device(e)
}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
