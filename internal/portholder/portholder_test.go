package portholder

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestParseLsof(t *testing.T) {
	h, ok := parseLsof("p72853\ncnode\nf22\n")
	if !ok || h.PID != 72853 || h.Name != "node" {
		t.Fatalf("got %+v %v", h, ok)
	}
	// Several listeners: the first is reported, not a merge of both.
	h, _ = parseLsof("p10\ncpython3\np11\ncnode\n")
	if h.PID != 10 || h.Name != "python3" {
		t.Fatalf("got %+v", h)
	}
	if _, ok := parseLsof(""); ok {
		t.Fatal("empty output must be unknown")
	}
	// A command name is process-controlled text: control characters are dropped.
	h, _ = parseLsof("p5\nc\x1b[31mevil\x07\n")
	if strings.ContainsAny(h.Name, "\x1b\x07") {
		t.Fatalf("name kept control characters: %q", h.Name)
	}
}

const netstat = `
Active Connections

  Proto  Local Address          Foreign Address        State           PID
  TCP    0.0.0.0:135            0.0.0.0:0              LISTENING       1020
  TCP    0.0.0.0:3000           0.0.0.0:0              LISTENING       4242
  TCP    127.0.0.1:30001        127.0.0.1:443          ESTABLISHED     77
  TCP    [::]:5173              [::]:0                 LISTENING       99
`

func TestParseNetstat(t *testing.T) {
	if pid, ok := parseNetstat(netstat, 3000); !ok || pid != 4242 {
		t.Fatalf("3000: %d %v", pid, ok)
	}
	if pid, ok := parseNetstat(netstat, 5173); !ok || pid != 99 {
		t.Fatalf("5173: %d %v", pid, ok)
	}
	// 30001 ends in "...01" but not ":3000": a suffix match must include the colon,
	// and an ESTABLISHED row is not a listener.
	if _, ok := parseNetstat(netstat, 1); ok {
		t.Fatal("port 1 must not match :30001 or :135")
	}
	if _, ok := parseNetstat(netstat, 30001); ok {
		t.Fatal("an ESTABLISHED connection is not a listener")
	}
}

func TestParseTasklist(t *testing.T) {
	if got := parseTasklist(`"Node.exe","4242","Console","1","50,000 K"`+"\n", 4242); got != "node" {
		t.Fatalf("got %q", got)
	}
	if got := parseTasklist("INFO: No tasks are running which match the specified criteria.\n", 4242); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestLookupUnknownIsNotAnError(t *testing.T) {
	fail := func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("no lsof") }
	if _, ok := lookup(context.Background(), 3000, "linux", fail); ok {
		t.Fatal("a missing tool must give an unknown result")
	}
	if _, ok := lookup(context.Background(), 0, "linux", fail); ok {
		t.Fatal("port 0 is not a port")
	}
}

func TestLookupWindowsUsesNetstatThenTasklist(t *testing.T) {
	var calls []string
	run := func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, name)
		if name == "netstat" {
			return []byte(netstat), nil
		}
		return []byte(`"node.exe","4242","Console","1","50,000 K"`), nil
	}
	h, ok := lookup(context.Background(), 3000, "windows", run)
	if !ok || h.PID != 4242 || h.Name != "node" || strings.Join(calls, ",") != "netstat,tasklist" {
		t.Fatalf("got %+v %v calls=%v", h, ok, calls)
	}
}

func TestLookupFindsARealListener(t *testing.T) {
	// Integration with the real tool, on the platforms that have it: listen on a
	// port in this test process and expect to be found as the holder.
	if _, ok := Lookup(context.Background(), 1); ok {
		t.Log("something listens on port 1 here; skipping the real check")
		return
	}
	lookupSelf(t)
}
