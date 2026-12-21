// Package portholder answers one read-only question: which process is
// listening on a TCP port. It reads the answer from the operating system
// (lsof on macOS and Linux, netstat and tasklist on Windows) and reports only
// a PID and a command name, never arguments or environment. It never signals
// anything.
package portholder

import (
	"bytes"
	"context"
	"encoding/csv"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Holder is the process listening on a port.
type Holder struct {
	PID  int
	Name string // command name only, e.g. "node"
}

// lookupTimeout bounds one lookup; lsof can be slow on busy machines.
const lookupTimeout = 1500 * time.Millisecond

// runner runs a command and returns its stdout. Tests replace it.
type runner func(ctx context.Context, name string, args ...string) ([]byte, error)

func execRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil && out.Len() == 0 {
		return nil, err
	}
	// lsof exits 1 when nothing matches but may still have printed something;
	// the parsers decide what the output means.
	return out.Bytes(), nil
}

// Lookup returns the process listening on port, if it can be determined. A
// false result means "unknown" (nobody listening, the tool is missing, a
// timeout, or no permission to see another user's process), never "free".
func Lookup(ctx context.Context, port int) (Holder, bool) {
	return lookup(ctx, port, runtime.GOOS, execRunner)
}

func lookup(ctx context.Context, port int, goos string, run runner) (Holder, bool) {
	if port <= 0 || port > 65535 {
		return Holder{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	if goos == "windows" {
		out, err := run(ctx, "netstat", "-ano", "-p", "TCP")
		if err != nil {
			return Holder{}, false
		}
		pid, ok := parseNetstat(string(out), port)
		if !ok {
			return Holder{}, false
		}
		h := Holder{PID: pid}
		if out, err := run(ctx, "tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/FO", "CSV", "/NH"); err == nil {
			h.Name = parseTasklist(string(out), pid)
		}
		return h, true
	}
	out, err := run(ctx, "lsof", "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-Fpc")
	if err != nil {
		return Holder{}, false
	}
	return parseLsof(string(out))
}

// parseLsof reads `lsof -Fpc` output: "p<pid>" then "c<command>" per process.
func parseLsof(out string) (Holder, bool) {
	var h Holder
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) < 2 {
			continue
		}
		switch line[0] {
		case 'p':
			if h.PID != 0 {
				return h, true // first process only
			}
			if n, err := strconv.Atoi(line[1:]); err == nil && n > 0 {
				h.PID = n
			}
		case 'c':
			if h.PID != 0 && h.Name == "" {
				h.Name = clean(line[1:])
			}
		}
	}
	return h, h.PID != 0
}

// parseNetstat finds the PID listening on port in `netstat -ano -p TCP`:
//
//	TCP    0.0.0.0:3000    0.0.0.0:0    LISTENING    1234
func parseNetstat(out string, port int) (int, bool) {
	suffix := ":" + strconv.Itoa(port)
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || !strings.EqualFold(f[0], "TCP") || !strings.EqualFold(f[3], "LISTENING") {
			continue
		}
		if !strings.HasSuffix(f[1], suffix) {
			continue
		}
		if pid, err := strconv.Atoi(f[4]); err == nil && pid > 0 {
			return pid, true
		}
	}
	return 0, false
}

// parseTasklist reads the image name from `tasklist /FO CSV /NH` output:
//
//	"node.exe","1234","Console","1","50,000 K"
func parseTasklist(out string, pid int) string {
	r := csv.NewReader(strings.NewReader(out))
	r.FieldsPerRecord = -1
	recs, err := r.ReadAll()
	if err != nil {
		return ""
	}
	for _, rec := range recs {
		if len(rec) >= 2 && rec[1] == strconv.Itoa(pid) {
			return clean(strings.TrimSuffix(strings.ToLower(rec[0]), ".exe"))
		}
	}
	return ""
}

// clean keeps a command name short and printable: it is process-controlled
// text, so it is data, never anything to act on.
func clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0x20 && r < 0x7f {
			b.WriteRune(r)
		}
		if b.Len() >= 64 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}
