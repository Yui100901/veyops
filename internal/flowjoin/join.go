// Package flowjoin decides readiness from the selected incoming edges of a frozen graph.
package flowjoin

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
)

type Parent struct {
	ID, Status, When, Match string
	Continue                bool
}
type Decision struct {
	State  string `json:"state"`
	Parent string `json:"parent,omitempty"`
}

func Evaluate(parents []Parent) Decision {
	waiting := false
	for _, p := range parents {
		switch p.Status {
		case "SUCCESS", "PARTIAL_FAILED", "FAILED", "CANCELLED", "TIMED_OUT", "NEEDS_ATTENTION", "SKIPPED":
			if p.When == "PARTIAL_SUCCESS" {
				if p.Status == "PARTIAL_FAILED" && p.Match == "PARTIAL_SUCCESS" {
					continue
				}
			} else if p.Status == "SUCCESS" || (p.Status == "FAILED" && p.When == "" && p.Continue) {
				continue
			}
			return Decision{State: "skip", Parent: p.ID}
		default:
			waiting = true
		}
	}
	if waiting {
		return Decision{State: "wait"}
	}
	return Decision{State: "ready"}
}

// Serve handles one scheduler pass on a single pipe. Later nodes can observe
// earlier nodes that became terminal in the same database transaction.
func Serve(in io.Reader, out io.Writer) error {
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 4096), 4<<20)
	enc := json.NewEncoder(out)
	for lines.Scan() {
		var parents []Parent
		if err := json.Unmarshal(lines.Bytes(), &parents); err != nil || parents == nil {
			return errors.New("invalid predecessor list")
		}
		if err := enc.Encode(Evaluate(parents)); err != nil {
			return err
		}
	}
	return lines.Err()
}
