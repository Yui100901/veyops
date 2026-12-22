package depcache

import (
	"bufio"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Each record is a decimal length, space, portable path, newline, then the
// literal package bytes. Never unpack an archive or accept a workspace tree.
var invalid = errors.New("dependency cache invalid")

type Manifest struct {
	Key  string   `json:"key"`
	Pins []string `json:"pins"`
}

func (m Manifest) Valid(tool string) bool {
	if !digest.MatchString(m.Key) || len(m.Pins) == 0 || len(m.Pins) > 8192 {
		return false
	}
	length := 128
	if tool == "MAVEN" {
		length = 64
	}
	for _, v := range m.Pins {
		if len(v) != length {
			return false
		}
		if _, err := hex.DecodeString(v); err != nil {
			return false
		}
	}
	return true
}

func verify(r io.Reader, tool string, m Manifest) error {
	in := bufio.NewReader(r)
	pins := map[string]bool{}
	for _, v := range m.Pins {
		pins[v] = true
	}
	seen := map[string]bool{}
	for n := 0; n <= 8192; n++ {
		header, err := in.ReadSlice('\n')
		if err != nil || len(header) > 330 {
			return invalid
		}
		if string(header) == "0 end\n" && n > 0 {
			if _, err := in.ReadByte(); err != io.EOF {
				return invalid
			}
			return nil
		}
		length, name, ok := strings.Cut(string(header[:len(header)-1]), " ")
		size, err := strconv.ParseInt(length, 10, 64)
		if !ok || err != nil || !relative(name) || seen[name] || size < 4 || size > 256<<20 || strconv.FormatInt(size, 10) != length {
			return invalid
		}
		seen[name] = true
		h := sha512.New()
		if tool == "MAVEN" {
			h = sha256.New()
		}
		prefix, err := in.Peek(4)
		if err != nil {
			return invalid
		}
		switch tool {
		case "MAVEN", "NUGET":
			suffix := ".jar"
			if tool == "NUGET" {
				suffix = ".nupkg"
			}
			if !strings.HasSuffix(name, suffix) || string(prefix) != "PK\x03\x04" {
				return invalid
			}
		case "NPM":
			if string(prefix[:3]) != "\x1f\x8b\x08" {
				return invalid
			}
		default:
			return invalid
		}
		if _, err = io.CopyN(h, in, size); err != nil {
			return invalid
		}
		sum := hex.EncodeToString(h.Sum(nil))
		if !pins[sum] {
			return invalid
		}
		if tool == "NPM" && name != fmt.Sprintf("_cacache/content-v2/sha512/%s/%s/%s", sum[:2], sum[2:4], sum[4:]) {
			return invalid
		}
	}
	return invalid
}
