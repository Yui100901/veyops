package taskworker

import (
	"bytes"
	"fmt"
	"io"
	"testing"
)

func TestRepeatedInteractiveInputAtMaskLimit(t *testing.T) {
	var output, input bytes.Buffer
	target := &sink{emit: func(p []byte) error { _, err := output.Write(p); return err }}
	patterns := make([][]byte, 1023)
	for i := range patterns {
		patterns[i] = []byte(fmt.Sprintf("existing-%04d", i))
	}
	streams := []*redactor{{patterns: patterns, out: target}, {patterns: patterns, out: target}}
	for range 2 {
		if err := submitLine(&input, streams, "repeat-me\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := submitLine(&input, streams, "one-more\n"); err == nil {
		t.Fatal("accepted a new mask beyond the limit")
	}
	if input.String() != "repeat-me\nrepeat-me\n" {
		t.Fatal("unexpected input forwarded to session")
	}
	for _, stream := range streams {
		for _, part := range []string{"repeat-", "me\n"} {
			if _, err := io.WriteString(stream, part); err != nil {
				t.Fatal(err)
			}
		}
	}
	if output.String() != "[REDACTED]\n[REDACTED]\n" {
		t.Fatal("split echo was not redacted on both streams")
	}
}
