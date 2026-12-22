package taskworker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Yui100901/veyops/internal/buildreport"
)

// Open each component from the workspace via dir_fd. Never chase symlinks,
// open devices or block on FIFOs. No graph environment or build credentials
// are forwarded to this independent, bounded stdout-only protocol.
const reportReader = `import os,sys,json,base64,stat
def read(path,body):
    try:
        parts=path.split("/")
        fd=os.open(".",os.O_RDONLY|os.O_DIRECTORY)
        dev=os.fstat(fd).st_dev
        for i,part in enumerate(parts):
            flags=os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK
            if i+1<len(parts): flags|=os.O_DIRECTORY
            elif not stat.S_ISREG(os.stat(part,dir_fd=fd,follow_symlinks=False).st_mode): return {"issue":"UNSAFE"}
            nxt=os.open(part,flags,dir_fd=fd)
            os.close(fd)
            fd=nxt
            st=os.fstat(fd)
            if st.st_dev!=dev: return {"issue":"UNSAFE"}
        if not stat.S_ISREG(st.st_mode) or st.st_nlink!=1: return {"issue":"UNSAFE"}
        def key(st): return "%d:%d:%d:%d"%(st.st_ino,st.st_size,st.st_mtime_ns,st.st_ctime_ns)
        meta={"key":key(st)}
        if not body: return meta
        if st.st_size>1048576: return {"issue":"LIMIT"}
        with os.fdopen(fd,"rb") as f:
            data=f.read(1048577)
            if len(data)>1048576: return {"issue":"LIMIT"}
            if len(data)!=st.st_size or key(os.fstat(f.fileno()))!=meta["key"]: return {"issue":"UNSAFE"}
            meta["body"]=base64.b64encode(data).decode("ascii")
        return meta
    except FileNotFoundError: return {"issue":"MISSING"}
    except OSError: return {"issue":"UNSAFE"}
print(json.dumps([read(p,sys.argv[1]=="read") for p in sys.argv[2:]]))
`

type reportFile struct {
	Key   string `json:"key"`
	Issue string `json:"issue"`
	Body  []byte `json:"body"`
}

func (g *GraphCommand) stepReports(s Step) buildreport.Specs {
	if g == nil || s.Key != "script" && s.Key != "build" || !g.Reports.Valid() {
		return nil
	}
	return g.Reports
}

func (h *Host) readReports(ctx context.Context, t Target, w canvasSession, specs buildreport.Specs, mode string, check func(context.Context) error) []reportFile {
	if !specs.Valid() || ctx.Err() != nil {
		return nil
	}
	step, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	w.exports = ""
	w.retention = "ALWAYS_KEEP"
	cmd := "exec python3 -I -S -c " + canvasQuote(reportReader) + " " + canvasQuote(mode)
	for _, s := range specs {
		cmd += " " + canvasQuote(s.Path)
	}
	command := w.script(Step{Command: cmd}, false, false, true)
	var data strings.Builder
	sink := func(b []byte) error {
		if data.Len()+len(b) > len(specs)*(buildreport.MaxBytes*4/3+512) {
			return errors.New("report exceeds limit")
		}
		_, err := data.Write(b)
		return err
	}
	var result Result
	if h.vault != nil {
		result = sshRun(step, h.queue, h.vault, t, command, []byte{}, sink, check, nil)
	} else {
		result = h.execute(step, t, command, sink, check)
	}
	var files []reportFile
	if result.Status != "SUCCESS" || json.Unmarshal([]byte(data.String()), &files) != nil || len(files) != len(specs) {
		return nil
	}
	return files
}

func (h *Host) collectReports(ctx context.Context, r Result, t Target, w canvasSession, specs buildreport.Specs, before []reportFile, check func(context.Context) error) Result {
	if r.Status != "SUCCESS" && (r.Status != "FAILED" || r.Phase != "DISPATCHED" || r.Exit == nil || *r.Exit >= 125) {
		return r
	}
	after := h.readReports(ctx, t, w, specs, "read", check)
	for i, s := range specs {
		summary := s.Problem("UNAVAILABLE")
		if before != nil && after != nil {
			f := after[i]
			switch {
			case f.Issue == "MISSING" || f.Issue == "UNSAFE" || f.Issue == "LIMIT":
				summary = s.Problem(f.Issue)
			case f.Issue != "" || f.Key == "" || before[i].Issue != "" && before[i].Issue != "MISSING":
				summary = s.Problem("UNSAFE")
			case f.Key == before[i].Key:
				summary = s.Problem("UNCHANGED")
			default:
				summary = s.Parse(f.Body)
			}
		}
		r.Reports = append(r.Reports, summary)
		// Preserve the real command exit code and failure. A required report
		// error on a successful command must not trigger script retries.
		if r.Status == "SUCCESS" && s.Required && summary.Issue != "" {
			r.Status = "FAILED"
			r.Message = "未能收集必需的测试或覆盖率报告，请核对运行详情"
		}
	}
	return r
}
