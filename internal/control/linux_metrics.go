package control

import (
	_ "embed"
	"encoding/json"
	"errors"
	"github.com/Yui100901/veyops/internal/mountscan"
	"github.com/google/uuid"
	"math"
	"regexp"
	"strconv"
	"strings"
)

//go:embed linux_metrics.sh
var linuxMetricTemplate string

var linuxMetricCommand = mountscan.WithIdentity(linuxMetricTemplate)

type netCounter struct {
	Name  string  `json:"name"`
	Index *string `json:"index"`
	RX    string  `json:"rxBytes"`
	TX    string  `json:"txBytes"`
}
type hostCounters struct {
	Boot   string       `json:"boot"`
	Uptime float64      `json:"uptime"`
	CPU    []string     `json:"counters"`
	Net    []netCounter `json:"net"`
}
type hostReading struct {
	hostCounters
	Load   []float64
	Memory map[string]int64
	Disks  []capacityDisk
}

var errHostReading = errors.New("incomplete Linux metrics")
var diskLine = regexp.MustCompile(`^(.+?)\s+(\d+)\s+(\d+)\s+(-?\d+)\s+(\d+)%\s+(/.*)$`)
var mountEscape = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, "\\")

func linuxReading(output string) (*hostReading, error) {
	sec := map[string][]string{}
	key := ""
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "@") {
			key = line
			continue
		}
		if line != "" {
			sec[key] = append(sec[key], line)
		}
	}
	first := func(k string) []string {
		if len(sec[k]) == 0 {
			return nil
		}
		return strings.Fields(sec[k][0])
	}
	var r hostReading
	r.Memory = map[string]int64{}
	cpu, uptime, boot, load := first("@cpu"), first("@uptime"), first("@boot"), first("@load")
	if len(cpu) < 5 || cpu[0] != "cpu" || len(uptime) == 0 || len(boot) != 1 || len(load) < 3 {
		return nil, errHostReading
	}
	if _, e := uuid.Parse(boot[0]); e != nil {
		return nil, errHostReading
	}
	r.Boot = boot[0]
	finite := func(s string) (float64, bool) {
		n, e := strconv.ParseFloat(s, 64)
		return n, e == nil && n >= 0 && !math.IsInf(n, 0) && !math.IsNaN(n)
	}
	var ok bool
	if r.Uptime, ok = finite(uptime[0]); !ok {
		return nil, errHostReading
	}
	for _, s := range load[:3] {
		n, ok := finite(s)
		if !ok {
			return nil, errHostReading
		}
		r.Load = append(r.Load, n)
	}
	r.CPU = cpu[1:min(9, len(cpu))]
	for _, s := range r.CPU {
		if _, e := strconv.ParseUint(s, 10, 64); e != nil {
			return nil, errHostReading
		}
	}
	kib := func(s string) (int64, bool) {
		n, e := strconv.ParseUint(s, 10, 53)
		return int64(n) * 1024, e == nil && n <= ((1<<53)-1)/1024
	}
	for _, line := range sec["@memory"] {
		f := strings.Fields(line)
		if len(f) != 3 || f[2] != "kB" {
			continue
		}
		key := map[string]string{"MemTotal:": "totalBytes", "MemAvailable:": "availableBytes", "SwapTotal:": "swapTotalBytes", "SwapFree:": "swapFreeBytes"}[f[0]]
		if key != "" {
			n, ok := kib(f[1])
			if !ok {
				return nil, errHostReading
			}
			r.Memory[key] = n
		}
	}
	if len(r.Memory) != 4 || r.Memory["availableBytes"] > r.Memory["totalBytes"] {
		return nil, errHostReading
	}
	r.Memory["usedBytes"] = r.Memory["totalBytes"] - r.Memory["availableBytes"]
	keys := map[string]string{}
	for _, line := range sec["@mountKeys"] {
		f := strings.Fields(line)
		if len(f) == 2 {
			keys[f[0]] = f[1]
		}
	}
	mounts := map[string][]string{}
	for _, line := range sec["@mounts"] {
		f := strings.Fields(line)
		if len(f) != 4 {
			continue
		}
		m := mountEscape.Replace(f[2])
		if _, seen := mounts[m]; seen {
			mounts[m] = nil
		} else {
			mounts[m] = f
		}
	}
	root := false
	for _, line := range sec["@disk"] {
		m := diskLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		d := capacityDisk{Source: m[1], Mount: m[6]}
		if d.Total, ok = kib(m[2]); !ok {
			return nil, errHostReading
		}
		if d.Used, ok = kib(m[3]); !ok {
			return nil, errHostReading
		}
		if !strings.HasPrefix(m[4], "-") {
			if d.Free, ok = kib(m[4]); !ok {
				return nil, errHostReading
			}
		}
		var e error
		if d.Percent, e = strconv.Atoi(m[5]); e != nil {
			return nil, errHostReading
		}
		if f := mounts[d.Mount]; f != nil {
			d.MountID = &f[0]
			d.MountKey = keys[f[0]]
			d.DeviceID = &f[1]
			d.ReadOnly = f[3] == "ro"
		}
		root = root || d.Mount == "/"
		r.Disks = append(r.Disks, d)
	}
	indices := map[string]string{}
	for _, line := range sec["@index"] {
		f := strings.Fields(line)
		if len(f) == 2 {
			indices[f[0]] = f[1]
		}
	}
	for _, line := range sec["@net"] {
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			return nil, errHostReading
		}
		n := netCounter{Name: strings.TrimSpace(name), RX: f[0], TX: f[8]}
		for _, v := range []string{n.RX, n.TX} {
			if _, e := strconv.ParseUint(v, 10, 64); e != nil {
				return nil, errHostReading
			}
		}
		if i, ok := indices[n.Name]; ok {
			n.Index = &i
		}
		r.Net = append(r.Net, n)
	}
	if !root || len(r.Net) == 0 {
		return nil, errHostReading
	}
	return &r, nil
}
func delta(new, old string) (float64, bool) {
	a, e := strconv.ParseUint(new, 10, 64)
	b, f := strconv.ParseUint(old, 10, 64)
	if e != nil || f != nil || a < b {
		return 0, false
	}
	return float64(a - b), true
}
func (r *hostReading) metrics(prior string, interval int64) object {
	var old hostCounters
	valid := json.Unmarshal([]byte(prior), &old) == nil && old.Boot == r.Boot
	elapsed := r.Uptime - old.Uptime
	valid = valid && elapsed > 0 && elapsed <= float64(3*interval)
	var cpu any
	if valid && len(r.CPU) == len(old.CPU) {
		total, idle := 0.0, 0.0
		for i, s := range r.CPU {
			n, ok := delta(s, old.CPU[i])
			if !ok {
				total = 0
				break
			}
			total += n
			if i == 3 || i == 4 {
				idle += n
			}
		}
		if total > 0 {
			cpu = math.Floor((total-idle)*10000/total) / 100
		}
	}
	network := []object{}
	for _, n := range r.Net {
		v := object{"name": n.Name, "rxBytes": n.RX, "txBytes": n.TX, "rxBytesPerSecond": nil, "txBytesPerSecond": nil}
		if valid && n.Index != nil {
			for _, p := range old.Net {
				if p.Name == n.Name && p.Index != nil && *p.Index == *n.Index {
					rx, rxOK := delta(n.RX, p.RX)
					tx, txOK := delta(n.TX, p.TX)
					if rxOK && txOK {
						v["rxBytesPerSecond"] = rx / elapsed
						v["txBytesPerSecond"] = tx / elapsed
					}
					break
				}
			}
		}
		network = append(network, v)
	}
	disks := []object{}
	for _, d := range r.Disks {
		row := object{"mount": d.Mount, "source": d.Source, "mountId": d.MountID, "deviceId": d.DeviceID, "readOnly": d.ReadOnly, "totalBytes": d.Total, "usedBytes": d.Used, "availableBytes": d.Free, "usedPercent": d.Percent}
		if d.MountKey != "" {
			row["mountKey"] = d.MountKey
		}
		disks = append(disks, row)
	}
	return object{"cpuPercent": cpu, "load": r.Load, "memory": r.Memory, "disks": disks, "network": network}
}
