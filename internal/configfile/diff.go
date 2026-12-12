package configfile

import "strings"

type DiffLine struct {
	Kind string `json:"kind"`
	Old  *int   `json:"oldLine"`
	New  *int   `json:"newLine"`
	Text string `json:"text"`
}
type Difference struct {
	Lines     []DiffLine `json:"lines"`
	Truncated bool       `json:"truncated"`
}

func lineList(s string) []string {
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// Diff uses the same bounded longest-common-subsequence and line context as the web report.
func Diff(oldText, newText string) Difference {
	out := Difference{Lines: []DiffLine{}}
	if oldText == newText {
		return out
	}
	old, next := lineList(oldText), lineList(newText)
	start, leftEnd, rightEnd := 0, len(old), len(next)
	for start < leftEnd && start < rightEnd && old[start] == next[start] {
		start++
	}
	for leftEnd > start && rightEnd > start && old[leftEnd-1] == next[rightEnd-1] {
		leftEnd--
		rightEnd--
	}
	emit := func(kind string, i, j int) {
		line := DiffLine{Kind: kind}
		var raw string
		if j >= 0 {
			n := j + 1
			line.New = &n
			raw = next[j]
		}
		if i >= 0 {
			n := i + 1
			line.Old = &n
			raw = old[i]
		}
		if s, ok := strings.CutSuffix(raw, "\n"); ok {
			line.Text = strings.TrimSuffix(s, "\r")
			if strings.HasSuffix(s, "\r") {
				line.Text += "␍"
			}
		} else {
			line.Text = raw + " 〔行末无换行〕"
		}
		if chars := []rune(line.Text); len(chars) > 320 {
			line.Text = string(chars[:320]) + "…"
			out.Truncated = true
		}
		out.Lines = append(out.Lines, line)
	}
	for i := max(0, start-2); i < start; i++ {
		emit("context", i, i)
	}
	h, width := leftEnd-start, rightEnd-start
	if h > 0 && width > 0 && int64(h+1)*int64(width+1) > 150000 {
		out.Truncated = true
		for i := start; i < min(leftEnd, start+38); i++ {
			emit("remove", i, -1)
		}
		for j := start; j < min(rightEnd, start+38); j++ {
			emit("add", -1, j)
		}
	} else {
		stride := width + 1
		var lcs []uint16
		if h > 0 && width > 0 {
			lcs = make([]uint16, (h+1)*stride)
			for i := h - 1; i >= 0; i-- {
				for j := width - 1; j >= 0; j-- {
					k := i*stride + j
					if old[start+i] == next[start+j] {
						lcs[k] = 1 + lcs[k+stride+1]
					} else {
						lcs[k] = max(lcs[k+stride], lcs[k+1])
					}
				}
			}
		}
		for i, j := start, start; i < leftEnd || j < rightEnd; {
			if len(out.Lines) >= 78 {
				out.Truncated = true
				break
			}
			k := (i-start)*stride + j - start
			switch {
			case i < leftEnd && j < rightEnd && old[i] == next[j]:
				first, offset := i, j-i
				for i < leftEnd && j < rightEnd && old[i] == next[j] {
					i++
					j++
				}
				for k := first; k < i; k++ {
					if k >= first+2 && k < i-2 {
						continue
					}
					if len(out.Lines) >= 78 {
						out.Truncated = true
						break
					}
					emit("context", k, k+offset)
				}
			case j == rightEnd || (i < leftEnd && lcs[k+stride] >= lcs[k+1]):
				emit("remove", i, -1)
				i++
			default:
				emit("add", -1, j)
				j++
			}
		}
	}
	for i := 0; i < min(2, len(old)-leftEnd); i++ {
		emit("context", leftEnd+i, rightEnd+i)
	}
	return out
}
