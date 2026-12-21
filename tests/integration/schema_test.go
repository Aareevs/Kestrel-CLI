package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

var (
	schemaMu    sync.Mutex
	schemaCache = map[string]*jsonschema.Resolved{}
)

// validateSchema checks that out (what a command printed with --json)
// conforms to the published schema docs/schemas/<name>.schema.json. It is the
// guarantee that the schemas describe what Kestrel really prints, not only what
// the Go types say.
func validateSchema(t *testing.T, name, out string) {
	t.Helper()
	schemaMu.Lock()
	rs := schemaCache[name]
	if rs == nil {
		raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "schemas", name+".schema.json"))
		if err != nil {
			schemaMu.Unlock()
			t.Fatal(err)
		}
		var s jsonschema.Schema
		if err := json.Unmarshal(raw, &s); err != nil {
			schemaMu.Unlock()
			t.Fatalf("%s schema: %v", name, err)
		}
		if rs, err = s.Resolve(nil); err != nil {
			schemaMu.Unlock()
			t.Fatalf("%s schema does not resolve: %v", name, err)
		}
		schemaCache[name] = rs
	}
	schemaMu.Unlock()
	var instance any
	if err := json.Unmarshal([]byte(out), &instance); err != nil {
		t.Fatalf("not JSON: %v\n%.500s", err, out)
	}
	if err := rs.Validate(instance); err != nil {
		t.Errorf("output does not match docs/schemas/%s.schema.json: %v\n%.1500s", name, err, out)
	}
}

// Real `preflight --format json` output (one failure, one pass) conforms to the
// published schema, and the failure sets exit status 1.
func TestPreflightOutputMatchesItsSchema(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	project, _ = filepath.EvalSymlinks(project)
	cfg := "version: 1\nservices:\n  - name: ok\n    command: sh -c 'echo hi'\n  - name: bad\n    command: kestrel-no-such-program --serve\n"
	if err := os.WriteFile(filepath.Join(project, "kestrel.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := kestrelCmd(t, home, project, "preflight", "--format", "json")
	if code != 1 {
		t.Fatalf("exit %d, want 1\n%s\n%s", code, out, errs)
	}
	validateSchema(t, "preflight", out)
	if !strings.Contains(out, `"status": "fail"`) && !strings.Contains(out, `"status":"fail"`) {
		t.Errorf("no failing check in: %s", out)
	}
}

// `watch --preflight`: a failing check stops before anything is started (exit 1,
// no process_started, no session), and a warning lets watch go on.
func TestWatchPreflightGate(t *testing.T) {
	_, fake := buildBins(t)
	home, project := t.TempDir(), t.TempDir()
	project, _ = filepath.EvalSymlinks(project)

	bad := "version: 1\nservices:\n  - name: bad\n    command: kestrel-no-such-program --serve\n"
	os.WriteFile(filepath.Join(project, "kestrel.yaml"), []byte(bad), 0o644)
	// (Started like the others, with a deadline: without the gate, watch would
	// supervise the broken service forever instead of failing this test.)
	kb := startKestrel(t, home, "watch", "--preflight", "--plain", "--project", project)
	t.Cleanup(func() { kb.cmd.Process.Kill() })
	if code := kb.wait(t, 15*time.Second); code != 1 || !strings.Contains(kb.stderr.String(), "kestrel-no-such-program is not on PATH") || !strings.Contains(kb.stderr.String(), "Nothing was started") {
		t.Fatalf("exit %d\nstderr: %s", code, kb.stderr)
	}
	_, list, _ := kestrelCmd(t, home, project, "sessions", "list", "--format", "json")
	if l := decode[api.SessionList](t, list); len(l.Sessions) != 0 {
		t.Fatalf("a failed preflight must not create a session: %+v", l.Sessions)
	}

	// A warning only (.env.example without .env): watch starts the service.
	good := "version: 1\nservices:\n  - name: ok\n    command: " + fake + " --name ok\n"
	os.WriteFile(filepath.Join(project, "kestrel.yaml"), []byte(good), 0o644)
	os.WriteFile(filepath.Join(project, ".env.example"), []byte("A=1\n"), 0o644)
	k := startKestrel(t, home, "watch", "--preflight", "--project", project, "--format", "json", "--grace", "300ms")
	evs := readEvents(k.stdout)
	evs.waitFor(t, "ok to start", 20*time.Second, func(e api.Event) bool { return e.ServiceID == "ok" && e.Type == api.EventProcessStarted })
	k.ctrlC()
	if c := k.wait(t, 30*time.Second); c != 0 && c != 1 {
		t.Fatalf("exit %d\n%s", c, k.stderr)
	}
}
