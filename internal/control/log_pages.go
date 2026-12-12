package control

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Yui100901/veyops/internal/transport"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const logPageSize = 150
const logBudget = 2 << 20

type logPosition struct {
	Stamp   string `json:"stamp,omitempty"`
	Count   int    `json:"count,omitempty"`
	Journal string `json:"journal,omitempty"`
	At      int64  `json:"at,omitempty"`
}
type sourceLine struct {
	Stream, Text, Identity string
	At                     int64
	Sub, Ordinal           int
}
type sourcePage struct {
	Lines  []sourceLine
	Cursor logPosition
	More   bool
	Notice string
}
type logProblem string

func (p logProblem) Error() string { return string(p) }

const tooMuchLog = logProblem("单次日志读取超过预算")

var badCursor = errors.New("journal cursor expired")

func validJournal(s string) bool {
	return len(s) > 0 && len(s) < 1024 && strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r < 32 }) < 0
}

type logBuffer struct {
	b   bytes.Buffer
	max int
}

func (b *logBuffer) Write(p []byte) (int, error) {
	if b.b.Len()+len(p) > b.max {
		return 0, tooMuchLog
	}
	return b.b.Write(p)
}
func remoteLogCommand(c *transport.SSHClient, cmd string) (string, error) {
	s, e := c.NewSession()
	if e != nil {
		return "", e
	}
	defer s.Close()
	out, diag := logBuffer{max: logBudget}, logBuffer{max: 8192}
	s.Stdout = &out
	s.Stderr = &diag
	e = s.Run("bash -c " + shellArgument("set -eu\nexport LC_ALL=C\n"+cmd))
	why := strings.ToLower(diag.b.String())
	if strings.Contains(why, "failed to seek") && strings.Contains(why, "cursor") || strings.Contains(why, "cursor") && strings.Contains(why, "not found") {
		return "", badCursor
	}
	if strings.Contains(why, "permission denied") || strings.Contains(why, "not seeing messages") || strings.Contains(why, "no journal files") {
		return "", logProblem("无法访问系统日志，请核对 journal 权限")
	}
	return out.b.String(), e
}

var validUnit = regexp.MustCompile(`^(?:[a-zA-Z0-9_.:@-]|\\x[0-9a-fA-F]{2})+\.service$`)

func journalPage(ssh *transport.SSHClient, unit string, prior logPosition, start int64) (sourcePage, error) {
	page := sourcePage{Cursor: prior}
	if !validUnit.MatchString(unit) || len(unit) > 255 {
		return page, logProblem("无效的 systemd 单元")
	}
	load, e := remoteLogCommand(ssh, "systemctl show --property=LoadState --value -- "+shellArgument(unit))
	if e != nil || strings.TrimSpace(load) != "loaded" {
		return page, logProblem("未找到可读取的 systemd 单元")
	}
	pos := " --since=" + shellArgument("@"+strconv.FormatInt(max(start, prior.At)/1000, 10))
	get := func(arg string) (string, error) {
		return remoteLogCommand(ssh, "journalctl --system --no-pager --output=json --output-fields=MESSAGE --unit="+shellArgument(unit)+arg+" | head -n 151\nrc=(\"${PIPESTATUS[@]}\")\n[[ \"${rc[1]}\" == 0 && ( \"${rc[0]}\" == 0 || \"${rc[0]}\" == 141 ) ]]")
	}
	arg := pos
	if prior.At >= start && validJournal(prior.Journal) {
		arg = " --after-cursor=" + shellArgument(prior.Journal)
	}
	raw, e := get(arg)
	if errors.Is(e, badCursor) && arg != pos {
		raw, e = get(pos)
		page.Notice = "journal 已轮转，已从上次读取时间继续采集"
		page.Cursor = logPosition{At: prior.At}
	}
	if e != nil {
		return page, e
	}
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	if raw == "" {
		return page, nil
	}
	page.More = len(lines) > logPageSize
	for _, line := range lines[:min(len(lines), logPageSize)] {
		var v struct {
			Cursor    string `json:"__CURSOR"`
			Timestamp string `json:"__REALTIME_TIMESTAMP"`
			Message   any    `json:"MESSAGE"`
		}
		if json.Unmarshal([]byte(line), &v) != nil || !validJournal(v.Cursor) {
			return sourcePage{}, logProblem("journal 游标无效")
		}
		n, e := strconv.ParseInt(v.Timestamp, 10, 64)
		if e != nil || n < 0 {
			return sourcePage{}, logProblem("journal 时间戳无效")
		}
		at := n / 1000
		page.Cursor = logPosition{Journal: v.Cursor, At: at}
		if at < start {
			continue
		}
		msg, ok := v.Message.(string)
		if !ok {
			msg = "[二进制或超长 journal 内容]"
		}
		page.Lines = append(page.Lines, sourceLine{"journal", msg, v.Cursor, at, int(n%1000) * 1000, 0})
	}
	return page, nil
}

type dockerLine struct {
	stream   string
	text     strings.Builder
	complete bool
}

func dockerPage(body io.Reader, tty bool, prior logPosition, start int64) (sourcePage, error) {
	page := sourcePage{Cursor: prior}
	skip := prior.Count
	nlines, total := 0, 0
	err := scanDockerLogs(body, tty, func(stream, text string) (bool, error) {
		stamp, msg, ok := strings.Cut(text, " ")
		tm, e := time.Parse(time.RFC3339Nano, stamp)
		if !ok || e != nil {
			return false, logProblem("Docker 日志缺少可验证的时间戳")
		}
		if skip > 0 && stamp == prior.Stamp {
			skip--
			return false, nil
		}
		nlines++
		if nlines > logPageSize {
			page.More = true
			return true, nil
		}
		total += len(text) + 1
		if total > logBudget {
			return false, tooMuchLog
		}
		count := 1
		if stamp == page.Cursor.Stamp {
			count += page.Cursor.Count
		}
		page.Cursor = logPosition{Stamp: stamp, Count: count}
		if tm.UnixMilli() >= start {
			page.Lines = append(page.Lines, sourceLine{stream, msg, fmt.Sprintf("%s#%d", stamp, count), tm.UnixMilli(), tm.Nanosecond() % 1000000, count})
		}
		return false, nil
	})
	if err != nil {
		return sourcePage{}, err
	}
	return page, nil
}

// Frames from stdout and stderr can split UTF-8 or interleave unfinished lines.
// Keep the ordering of the first byte and stop as soon as the caller has enough lines.
func scanDockerLogs(body io.Reader, tty bool, emit func(stream, text string) (stop bool, err error)) error {
	stopped := false
	pending := []*dockerLine{}
	open := map[string]*dockerLine{}
	buffered := 0
	drain := func() error {
		for len(pending) > 0 && pending[0].complete {
			line := pending[0]
			pending = pending[1:]
			text := line.text.String()
			buffered -= len(text) + 1
			var err error
			stopped, err = emit(line.stream, text)
			if stopped || err != nil {
				return err
			}
		}
		return nil
	}
	add := func(stream string, data []byte) error {
		for len(data) > 0 {
			p := open[stream]
			if p == nil {
				p = &dockerLine{stream: stream}
				open[stream] = p
				pending = append(pending, p)
				buffered++
				if len(pending) > 2048 {
					return tooMuchLog
				}
			}
			before, after, end := bytes.Cut(data, []byte{'\n'})
			buffered += len(before)
			if buffered > logBudget {
				return tooMuchLog
			}
			p.text.Write(before)
			if !end {
				return nil
			}
			p.complete = true
			delete(open, stream)
			if e := drain(); e != nil || stopped {
				return e
			}
			data = after
		}
		return nil
	}
	rd := bufio.NewReader(body)
	for !stopped {
		if tty {
			buf, e := rd.ReadSlice('\n')
			if x := add("combined", buf); x != nil {
				return x
			}
			if errors.Is(e, io.EOF) {
				break
			}
			if e != nil && !errors.Is(e, bufio.ErrBufferFull) {
				return e
			}
			continue
		}
		var hdr [8]byte
		_, e := io.ReadFull(rd, hdr[:])
		if errors.Is(e, io.EOF) {
			break
		}
		if e != nil || hdr[0] != 1 && hdr[0] != 2 || hdr[1] != 0 || hdr[2] != 0 || hdr[3] != 0 {
			return logProblem("Docker 日志帧无效")
		}
		size := binary.BigEndian.Uint32(hdr[4:])
		if size > logBudget {
			return tooMuchLog
		}
		chunk := make([]byte, int(size))
		if _, e = io.ReadFull(rd, chunk); e != nil {
			return e
		}
		stream := "stdout"
		if hdr[0] == 2 {
			stream = "stderr"
		}
		if e = add(stream, chunk); e != nil {
			return e
		}
	}
	if !stopped {
		for _, p := range pending {
			p.complete = true
		}
		if e := drain(); e != nil {
			return e
		}
	}
	return nil
}
