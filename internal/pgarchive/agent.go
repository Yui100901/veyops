package pgarchive

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/Yui100901/veyops/internal/transport"
)

//go:embed agent.py
var agent string

// Credentials and the validation marker are confined to stdin. PG utilities
// can print database contents on stderr. Only accept a bounded JSON response.
var Command = "exec python3 -I -S -c '" + strings.ReplaceAll(agent, "'", "'\\''") + "'"

var ErrUnknown = errors.New("remote PostgreSQL operation outcome unknown")

func Execute(client *transport.SSHClient, request map[string]any) (map[string]any, string, error) {
	s, err := client.NewSession()
	if err != nil {
		return nil, "", err
	}
	defer s.Close()
	data, err := json.Marshal(request)
	if err != nil {
		return nil, "", err
	}
	defer clear(data)
	s.Stdin = bytes.NewReader(data)
	r, err := s.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	if err := s.Start(Command); err != nil {
		return nil, "", ErrUnknown
	}
	out, err := io.ReadAll(io.LimitReader(r, 4097))
	var reply struct {
		OK     bool
		Result map[string]any
		Code   string
	}
	if err != nil || len(out) > 4096 || s.Wait() != nil || json.Unmarshal(out, &reply) != nil {
		return nil, "", ErrUnknown
	}
	if !reply.OK || reply.Result == nil {
		return nil, reply.Code, errors.New("remote PostgreSQL operation failed")
	}
	return reply.Result, "", nil
}
