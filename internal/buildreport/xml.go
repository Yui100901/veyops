package buildreport

import (
	"bytes"
	"encoding/xml"
	"io"
	"math"
	"strconv"
)

func attr(tag xml.StartElement, key string) string {
	for _, a := range tag.Attr {
		if a.Name.Local == key && a.Name.Space == "" {
			return a.Value
		}
	}
	return ""
}

func (s Spec) Parse(data []byte) Summary {
	if len(data) > MaxBytes {
		return s.Problem("LIMIT")
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return s.Problem("EMPTY")
	}
	bad := s.Problem("INVALID")
	d := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf})))
	var stack []string
	root, active, failed, skipped := false, false, false, false
	out := s.Problem("")
	for tokens := 0; ; tokens++ {
		if tokens >= 80000 {
			return s.Problem("LIMIT")
		}
		token, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return bad
		}
		switch tag := token.(type) {
		case xml.Directive:
			return bad
		case xml.ProcInst:
			if tag.Target != "xml" || root {
				return bad
			}
		case xml.CharData:
			if len(stack) == 0 && len(bytes.TrimSpace(tag)) != 0 {
				return bad
			}
		case xml.StartElement:
			if len(stack) >= 32 || len(tag.Attr) > 64 {
				return s.Problem("LIMIT")
			}
			name, parent := tag.Name.Local, ""
			if len(stack) == 0 {
				if root {
					return bad
				}
				root = true
				switch s.Format {
				case "JUNIT":
					if name != "testsuite" && name != "testsuites" {
						return bad
					}
				case "COBERTURA":
					if name != "coverage" {
						return bad
					}
					// Derive coverage from counts, never from arbitrary strings.
					lines, e1 := strconv.Atoi(attr(tag, "lines-valid"))
					covered, e2 := strconv.Atoi(attr(tag, "lines-covered"))
					if e1 != nil || e2 != nil || lines < 0 || covered < 0 || covered > lines || lines > 100000000 {
						return bad
					}
					out.Lines, out.Covered = lines, covered
				default:
					return bad
				}
			} else {
				parent = stack[len(stack)-1]
			}
			stack = append(stack, name)
			if s.Format != "JUNIT" {
				continue
			}
			switch name {
			case "testcase":
				if parent != "testsuite" || active {
					return bad
				}
				if out.Passed+out.Failed+out.Skipped >= MaxCases {
					return s.Problem("LIMIT")
				}
				active, failed, skipped = true, false, false
				if value := attr(tag, "time"); value != "" {
					v, err := strconv.ParseFloat(value, 64)
					if err != nil || math.IsNaN(v) || v < 0 || v > 86400 {
						return bad
					}
					out.DurationMS += int64(math.Round(v * 1000))
				}
			case "failure", "error", "skipped":
				if parent != "testcase" || !active {
					return bad
				}
				if name == "skipped" {
					skipped = true
				} else {
					failed = true
				}
			}
		case xml.EndElement:
			stack = stack[:len(stack)-1]
			if tag.Name.Local == "testcase" && active {
				switch {
				case failed:
					out.Failed++
					if len(out.FailedCases) < 20 {
						out.FailedCases = append(out.FailedCases, out.Passed+out.Failed+out.Skipped)
					}
				case skipped:
					out.Skipped++
				default:
					out.Passed++
				}
				active = false
			}
		}
	}
	if !root || len(stack) != 0 {
		return bad
	}
	if out.Lines+out.Passed+out.Failed+out.Skipped == 0 {
		return s.Problem("EMPTY")
	}
	if !out.Valid() {
		return bad
	}
	return out
}
