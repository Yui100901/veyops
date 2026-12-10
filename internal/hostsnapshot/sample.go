// Package hostsnapshot normalizes the fixed Linux probe and Docker Engine observations.
package hostsnapshot

import (
	_ "embed"
	"encoding/json"
	"errors"
	"math"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/moby/moby/api/types/container"
)

//go:embed proc.py
var Probe string

type Identity struct {
	PID   int    `json:"pid"`
	Start int64  `json:"startTicks"`
	Name  string `json:"name"`
}
type Metric struct {
	Identity
	Value   float64 `json:"value"`
	Runtime *string `json:"runtime"`
}
type Port struct {
	Protocol string    `json:"protocol"`
	Address  string    `json:"address"`
	Port     int       `json:"port"`
	Owner    *Identity `json:"owner"`
}
type Mapping struct {
	ID      string  `json:"id"`
	Name    string  `json:"name"`
	Spec    string  `json:"spec"`
	Address *string `json:"address"`
	Port    *uint16 `json:"port"`
}
type Sample struct {
	Interval int       `json:"intervalMs"`
	Notes    []string  `json:"notes"`
	CPU      []Metric  `json:"cpu"`
	RSS      []Metric  `json:"rss"`
	Ports    []Port    `json:"ports"`
	Docker   []Mapping `json:"docker"`
}

func (s *Sample) Note(reason string) {
	if !slices.Contains(s.Notes, reason) {
		s.Notes = append(s.Notes, reason)
	}
}

const maxInteger = 1<<53 - 1

var containerID = regexp.MustCompile("^[a-f0-9]{64}$")
var runtimeID = regexp.MustCompile(`^[-\w@:.\\]+\.service$`)

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, s)
}
func (p *Identity) valid() bool {
	p.Name = clean(p.Name)
	return p.PID > 0 && p.PID <= 4194304 && p.Start >= 0 && p.Start <= maxInteger && p.Name != "" && utf8.RuneCountInString(p.Name) <= 80
}
func metric(m *Metric) bool {
	return m.valid() && m.Value >= 0 && m.Value <= maxInteger && (m.Runtime == nil || (len(*m.Runtime) <= 180 && (containerID.MatchString(*m.Runtime) || runtimeID.MatchString(*m.Runtime))))
}
func section[T any](raw json.RawMessage, limit int, s *Sample, label string, valid func(*T) bool) []T {
	var rows []json.RawMessage
	result := []T{}
	if json.Unmarshal(raw, &rows) != nil || rows == nil {
		s.Note(label + "_PARTIAL")
		return result
	}
	if len(rows) > limit {
		s.Note(label + "_LIMIT")
		rows = rows[:limit]
	}
	for _, entry := range rows {
		var item T
		if json.Unmarshal(entry, &item) != nil || !valid(&item) {
			s.Note(label + "_PARTIAL")
			continue
		}
		result = append(result, item)
	}
	return result
}
func Parse(buf []byte) (*Sample, error) {
	var input struct {
		Interval        int `json:"intervalMs"`
		CPU, RSS, Ports json.RawMessage
		Notes           []string
	}
	if len(buf) > 256<<10 || json.Unmarshal(buf, &input) != nil || input.Interval <= 0 || input.Interval > 15000 {
		return nil, errors.New("invalid host snapshot")
	}
	s := &Sample{Interval: input.Interval, Notes: []string{}, Docker: []Mapping{}}
	allowed := []string{"PROCESS_LIMIT", "PROCESS_PARTIAL", "PORT_LIMIT", "PORT_PARTIAL", "OWNER_LIMIT", "OWNER_PARTIAL"}
	for _, n := range input.Notes {
		if !slices.Contains(allowed, n) {
			return nil, errors.New("invalid probe coverage")
		}
		s.Note(n)
	}
	s.CPU = section(input.CPU, 20, s, "PROCESS", metric)
	s.RSS = section(input.RSS, 20, s, "PROCESS", func(m *Metric) bool { return metric(m) && math.Trunc(m.Value) == m.Value })
	s.Ports = section(input.Ports, 256, s, "PORT", func(p *Port) bool {
		if p.Owner != nil && !p.Owner.valid() {
			p.Owner = nil
			s.Note("OWNER_PARTIAL")
		}
		return slices.Contains([]string{"tcp", "tcp6", "udp", "udp6"}, p.Protocol) && net.ParseIP(p.Address) != nil && p.Port > 0 && p.Port <= 65535
	})
	return s, nil
}
func (s *Sample) Containers(rows []container.Summary) {
	if len(rows) > 64 {
		s.Note("DOCKER_LIMIT")
		rows = rows[:64]
	}
	for _, r := range rows {
		if !containerID.MatchString(r.ID) || len(r.Names) == 0 {
			s.Note("DOCKER_PARTIAL")
			continue
		}
		n := []rune(clean(strings.TrimPrefix(r.Names[0], "/")))
		for _, p := range r.Ports {
			if len(s.Docker) >= 256 {
				s.Note("DOCKER_LIMIT")
				return
			}
			if !slices.Contains([]string{"tcp", "udp", "sctp"}, p.Type) || p.PrivatePort == 0 {
				s.Note("DOCKER_PARTIAL")
				continue
			}
			m := Mapping{ID: r.ID, Name: string(n[:min(len(n), 100)]), Spec: strconv.Itoa(int(p.PrivatePort)) + "/" + p.Type}
			if p.IP.IsValid() {
				ip := p.IP.String()
				m.Address = &ip
			}
			if p.PublicPort != 0 {
				m.Port = &p.PublicPort
			}
			s.Docker = append(s.Docker, m)
		}
	}
}
