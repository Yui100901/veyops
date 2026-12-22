// Command wssclient demonstrates an outbound-only device with one report
// capability and one action. It never opens a listener or calls a receipt URL.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/uuid"
)

type object = map[string]any

func main() {
	if err := run(); err != nil {
		// Never echo headers, address, parameters, raw frames or local secrets.
		fmt.Fprintln(os.Stderr, "native client failed to connect or exchange a valid frame")
		os.Exit(1)
	}
}

func run() error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr := os.Getenv("VEYOPS_DEVICE_URL")
	key := os.Getenv("VEYOPS_DEVICE_TOKEN")
	id := os.Getenv("VEYOPS_DEVICE_EXTERNAL_ID")
	u, e := url.Parse(addr)
	if e != nil || u.Scheme != "wss" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || id == "" || key == "" {
		return errors.New("invalid config")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: os.Getenv("VEYOPS_DEVICE_HOST")}}
	opts := websocket.DialOptions{HTTPClient: &http.Client{Transport: transport, Timeout: 8 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}, HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}}
	c, _, e := websocket.Dial(ctx, addr, &opts)
	if e != nil {
		return e
	}
	defer c.CloseNow()
	c.SetReadLimit(32 << 10)
	write := func(v any) error {
		w, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		return wsjson.Write(w, c, v)
	}

	manual := os.Getenv("VEYOPS_DEVICE_MANUAL") == "1"
	action, report := "light.dim", "climate.report"
	// The manual simulator consumes and produces raw protocol frames. Its
	// declared capabilities must match the nodes created by the scenario.
	if manual && os.Getenv("VEYOPS_DEVICE_ACTION") != "" && os.Getenv("VEYOPS_DEVICE_REPORT") != "" {
		action, report = os.Getenv("VEYOPS_DEVICE_ACTION"), os.Getenv("VEYOPS_DEVICE_REPORT")
	}
	caps := []object{{"key": report, "version": 1, "purposes": []string{"REPORT"}}, {"key": action, "version": 1, "purposes": []string{"DISPATCH", "RECEIPT"}}}
	if err := write(object{"type": "HELLO", "protocolVersion": 1, "externalId": id, "capabilities": caps}); err != nil {
		return err
	}
	var welcome object
	if err := wsjson.Read(ctx, c, &welcome); err != nil || welcome["type"] != "WELCOME" {
		return errors.New("hello failed")
	}
	out := json.NewEncoder(os.Stdout)
	_ = out.Encode(welcome)
	if manual {
		go func() {
			defer cancel()
			scanner := bufio.NewScanner(os.Stdin)
			for scanner.Scan() {
				if write(json.RawMessage(scanner.Bytes())) != nil {
					return
				}
			}
		}()
	} else {
		if e := write(object{"type": "REPORT", "capability": object{"key": "climate.report", "version": 1}, "data": object{"temperature": 22.5}, "observedAt": time.Now().UnixMilli(), "messageId": uuid.NewString()}); e != nil {
			return e
		}
		go func() {
			timer := time.NewTicker(10 * time.Second)
			defer timer.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
					if write(object{"type": "HEARTBEAT"}) != nil {
						return
					}
				}
			}
		}()
	}
	seen := map[string]bool{}
	for {
		var frame object
		if err := wsjson.Read(ctx, c, &frame); err != nil {
			return nil
		}
		if manual || frame["type"] != "COMMAND" {
			_ = out.Encode(frame)
			continue
		}
		op, _ := frame["operationId"].(string)
		deadline, _ := frame["deadlineAt"].(float64)
		cap, _ := frame["capability"].(object)
		if op == "" || seen[op] || frame["externalId"] != id || cap["key"] != "light.dim" || cap["version"] != float64(1) || int64(deadline) <= time.Now().UnixMilli() {
			continue
		}
		seen[op] = true
		for _, feedback := range []object{{"type": "RECEIPT", "status": "ACCEPTED"}, {"type": "PROGRESS", "progress": 50}, {"type": "RECEIPT", "status": "SUCCESS"}} {
			feedback["messageId"] = uuid.NewString()
			feedback["operationId"] = op
			feedback["observedAt"] = time.Now().UnixMilli()
			feedback["capability"] = cap
			if err := write(feedback); err != nil {
				return err
			}
		}
	}
}
