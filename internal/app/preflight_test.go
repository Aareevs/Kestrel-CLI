package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Aareevs/Kestrel-CLI/internal/config"
	"github.com/Aareevs/Kestrel-CLI/internal/portholder"
	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

func TestCommandPrograms(t *testing.T) {
	tests := []struct {
		line string
		want []string
	}{
		{"npm run dev", []string{"npm"}},
		{"FOO=bar BAZ=1 node server.js", []string{"node"}},
		{"cd web && npm start", []string{"npm"}}, // cd is a builtin
		{"python3 -c 'import x; y' | tee out.log", []string{"python3", "tee"}},
		{"./bin/api --port 8080", []string{"./bin/api"}},
		{`"my tool" --x`, []string{"my"}}, // good enough: the first word
		{"exec node app.js", []string{"node"}},
		{"$RUNNER app.js", nil}, // can't be resolved without a shell
		{"echo hi; sleep 2", []string{"sleep"}},
		{"if true; then foo; fi", []string{"foo"}},
		{"", nil},
	}
	for _, tt := range tests {
		if got := commandPrograms(tt.line); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("commandPrograms(%q) = %v, want %v", tt.line, got, tt.want)
		}
	}
}

func TestPackageScript(t *testing.T) {
	for line, want := range map[string]string{
		"npm run dev": "dev", "yarn run build": "build", "pnpm run start:api": "start:api", "bun run serve": "serve",
		"CI=1 npm run dev": "dev",
	} {
		if _, got, ok := packageScript(line); !ok || got != want {
			t.Errorf("%q -> %q %v", line, got, ok)
		}
	}
	for _, line := range []string{"npm start", "npm run", "npm run -w web dev", "npm run dev --workspace web", "npm run $S", "node x.js"} {
		if _, _, ok := packageScript(line); ok {
			t.Errorf("%q must not be checked", line)
		}
	}
}

type fakeFile struct {
	fs.FileInfo
	dir  bool
	mode fs.FileMode
}

func (f fakeFile) IsDir() bool       { return f.dir }
func (f fakeFile) Mode() fs.FileMode { return f.mode }

// testEnv builds a machine: programs on PATH, files, env vars, listening ports.
func testEnv(progs []string, files map[string]string, envVars map[string]string, listening map[int]portholder.Holder) preflightEnv {
	on := map[string]bool{}
	for _, p := range progs {
		on[p] = true
	}
	return preflightEnv{
		goos: "linux",
		lookPath: func(p string) (string, error) {
			if on[p] {
				return "/usr/bin/" + p, nil
			}
			return "", errors.New("not found")
		},
		getenv: func(k string) (string, bool) { v, ok := envVars[k]; return v, ok },
		stat: func(p string) (os.FileInfo, error) {
			p = filepath.ToSlash(p) // the fake machine uses slash paths on every OS
			if v, ok := files[p]; ok {
				if v == "<dir>" {
					return fakeFile{dir: true}, nil
				}
				if v == "<exe>" {
					return fakeFile{mode: 0o755}, nil
				}
				return fakeFile{mode: 0o644}, nil
			}
			return nil, os.ErrNotExist
		},
		readFile: func(p string) ([]byte, error) {
			p = filepath.ToSlash(p)
			if v, ok := files[p]; ok {
				return []byte(v), nil
			}
			return nil, os.ErrNotExist
		},
		listening: func(_ string, port int) bool { _, ok := listening[port]; return ok },
		holder:    func(_ context.Context, port int) (portholder.Holder, bool) { h, ok := listening[port]; return h, ok },
	}
}

func svc(name, cmd, healthURL string, envv map[string]string) config.Service {
	s := config.Service{Name: name, Command: cmd, Env: envv}
	if healthURL != "" {
		s.Health = &config.Health{Type: config.HealthHTTP, URL: healthURL, Interval: config.Duration(time.Second)}
	}
	return s
}

func find(r *api.PreflightReport, service, name string) *api.PreflightCheck {
	for i := range r.Checks {
		if r.Checks[i].Service == service && r.Checks[i].Name == name {
			return &r.Checks[i]
		}
	}
	return nil
}

func TestPreflightEverythingReady(t *testing.T) {
	cfg := &config.Config{Services: []config.Service{svc("web", "npm run dev", "http://localhost:5173/", map[string]string{"KEY": "${API_KEY}"})}}
	env := testEnv([]string{"npm"}, map[string]string{
		"/p/package.json": `{"scripts":{"dev":"vite"}}`, "/p/node_modules": "<dir>",
	}, map[string]string{"API_KEY": "s3cr3t-value"}, nil)
	r := runPreflight(context.Background(), cfg, "/p", env)
	if !r.OK {
		t.Fatalf("%+v", r.Checks)
	}
	for _, name := range []string{"command", "script", "port"} {
		if c := find(r, "web", name); c == nil || c.Status != api.CheckOK {
			t.Errorf("%s: %+v", name, c)
		}
	}
	for _, c := range r.Checks { // an env value must never be printed
		if strings.Contains(c.Message+c.Hint, "s3cr3t-value") {
			t.Fatalf("leaked an env value: %+v", c)
		}
	}
}

func TestPreflightProblems(t *testing.T) {
	cfg := &config.Config{Services: []config.Service{
		svc("web", "npm run dev", "http://localhost:5173/", map[string]string{"TOKEN": "${MISSING_VAR}"}),
		svc("api", "node server.js", "http://127.0.0.1:3000/", nil),
		svc("bin", "./bin/server", "", nil),
		svc("tool", "frobnicate --now", "", nil),
	}}
	env := testEnv([]string{"npm", "node"}, map[string]string{
		"/p/package.json": `{"scripts":{"build":"x"}}`, // no "dev"
	}, nil, map[int]portholder.Holder{5173: {PID: 72853, Name: "node"}})
	r := runPreflight(context.Background(), cfg, "/p", env)
	if r.OK {
		t.Fatal("must not be OK")
	}
	want := map[string]struct {
		status api.CheckStatus
		has    string
	}{
		"web/script":       {api.CheckFail, `no "dev" script`},
		"web/dependencies": {api.CheckWarn, "no node_modules"},
		"web/port":         {api.CheckFail, "port 5173 is already in use by node (pid 72853)"},
		"web/env":          {api.CheckFail, "${MISSING_VAR}"},
		"bin/command":      {api.CheckFail, "./bin/server does not exist"},
		"tool/command":     {api.CheckFail, "frobnicate is not on PATH"},
		"api/port":         {api.CheckOK, "port 3000 is free"},
	}
	for k, w := range want {
		parts := strings.SplitN(k, "/", 2)
		c := find(r, parts[0], parts[1])
		if c == nil || c.Status != w.status || !strings.Contains(c.Message, w.has) {
			t.Errorf("%s: want %s containing %q, got %+v", k, w.status, w.has, c)
		}
	}
}

func TestPreflightNeverClaimsAPortIsFreeWhenAnotherServiceSharesIt(t *testing.T) {
	cfg := &config.Config{Services: []config.Service{
		svc("customer", "npm start", "http://localhost:8081/", nil),
		svc("technician", "npm start", "http://localhost:8081/", nil),
	}}
	r := runPreflight(context.Background(), cfg, "/p", testEnv([]string{"npm"}, nil, nil, nil))
	c := find(r, "customer", "port")
	var dup *api.PreflightCheck
	for i := range r.Checks {
		if strings.Contains(r.Checks[i].Message, "can't run together") {
			dup = &r.Checks[i]
		}
	}
	if dup == nil || dup.Status != api.CheckFail || !strings.Contains(dup.Message, "customer, technician") {
		t.Fatalf("shared port not reported: %+v (first port check: %+v)", r.Checks, c)
	}
	if r.OK {
		t.Fatal("a shared port must fail preflight")
	}
}

// A health-only service is observed, not started: a listener is expected, and
// its absence is a warning, not a failure.
func TestPreflightObservedServices(t *testing.T) {
	cfg := &config.Config{Services: []config.Service{svc("db", "", "http://localhost:5432/", nil)}}
	r := runPreflight(context.Background(), cfg, "/p", testEnv(nil, nil, nil, nil))
	if c := find(r, "db", "port"); c == nil || c.Status != api.CheckWarn || !r.OK {
		t.Fatalf("%+v ok=%v", c, r.OK)
	}
	r = runPreflight(context.Background(), cfg, "/p", testEnv(nil, nil, nil, map[int]portholder.Holder{5432: {PID: 9, Name: "postgres"}}))
	if c := find(r, "db", "port"); c == nil || c.Status != api.CheckOK {
		t.Fatalf("%+v", c)
	}
}

// A probe of another machine says nothing about this one's ports.
func TestPreflightIgnoresRemoteProbes(t *testing.T) {
	cfg := &config.Config{Services: []config.Service{svc("api", "node x.js", "http://api.internal:3000/", nil)}}
	r := runPreflight(context.Background(), cfg, "/p", testEnv([]string{"node"}, nil, nil, map[int]portholder.Holder{3000: {PID: 1, Name: "x"}}))
	if find(r, "api", "port") != nil {
		t.Fatalf("remote host must not be port-checked: %+v", r.Checks)
	}
}

func TestPreflightHoistedNodeModulesCount(t *testing.T) {
	cfg := &config.Config{Services: []config.Service{{Name: "web", Dir: "apps/web", Command: "pnpm run dev"}}}
	env := testEnv([]string{"pnpm"}, map[string]string{
		"/p/apps/web/package.json": `{"scripts":{"dev":"vite"}}`,
		"/p/node_modules":          "<dir>", // hoisted to the workspace root
	}, nil, nil)
	r := runPreflight(context.Background(), cfg, "/p", env)
	if c := find(r, "web", "dependencies"); c != nil {
		t.Fatalf("hoisted node_modules must count: %+v", c)
	}
}

func TestPreflightExecutableBit(t *testing.T) {
	cfg := &config.Config{Services: []config.Service{{Name: "a", Command: "./run.sh"}, {Name: "b", Command: "./ok"}}}
	env := testEnv(nil, map[string]string{"/p/run.sh": "text", "/p/ok": "<exe>"}, nil, nil)
	r := runPreflight(context.Background(), cfg, "/p", env)
	if c := find(r, "a", "command"); c == nil || c.Status != api.CheckFail || !strings.Contains(c.Message, "not executable") {
		t.Errorf("a: %+v", c)
	}
	if c := find(r, "b", "command"); c == nil || c.Status != api.CheckOK {
		t.Errorf("b: %+v", c)
	}
}

// `init` proposes python3, which Windows usually lacks; preflight says what to use.
func TestPreflightSuggestsPythonWhenPython3IsMissing(t *testing.T) {
	cfg := &config.Config{Services: []config.Service{{Name: "web", Command: "python3 manage.py runserver"}}}
	r := runPreflight(context.Background(), cfg, "/p", testEnv([]string{"py"}, nil, nil, nil))
	c := find(r, "web", "command")
	if c == nil || c.Status != api.CheckFail || !strings.Contains(c.Hint, "py is on PATH") {
		t.Fatalf("%+v", c)
	}
	r = runPreflight(context.Background(), cfg, "/p", testEnv(nil, nil, nil, nil))
	if c := find(r, "web", "command"); c == nil || strings.Contains(c.Hint, "instead of python3") {
		t.Fatalf("no alternative exists, so no suggestion: %+v", c)
	}
}

func TestPreflightDotenvWarning(t *testing.T) {
	cfg := &config.Config{Services: []config.Service{{Name: "web", Command: "node server.js"}}}
	env := testEnv([]string{"node"}, map[string]string{"/p/.env.example": "A=1"}, nil, nil)
	r := runPreflight(context.Background(), cfg, "/p", env)
	if c := find(r, "web", "env-file"); c == nil || c.Status != api.CheckWarn || !r.OK {
		t.Fatalf("missing .env: %+v ok=%v", c, r.OK)
	}
	env = testEnv([]string{"node"}, map[string]string{"/p/.env.example": "A=1", "/p/.env": "A=2"}, nil, nil)
	if c := find(runPreflight(context.Background(), cfg, "/p", env), "web", "env-file"); c != nil {
		t.Fatalf("a .env exists: %+v", c)
	}
	// No example file, nothing to say.
	if c := find(runPreflight(context.Background(), cfg, "/p", testEnv([]string{"node"}, nil, nil, nil)), "web", "env-file"); c != nil {
		t.Fatalf("%+v", c)
	}
}

func TestPreflightDockerSocket(t *testing.T) {
	cfg := &config.Config{Services: []config.Service{{Name: "stack", Command: "docker compose up"}}}
	r := runPreflight(context.Background(), cfg, "/p", testEnv([]string{"docker"}, nil, nil, nil))
	if c := find(r, "stack", "docker"); c == nil || c.Status != api.CheckWarn || !r.OK {
		t.Fatalf("no socket: %+v ok=%v", c, r.OK)
	}
	env := testEnv([]string{"docker"}, map[string]string{"/Users/me/.colima/default/docker.sock": "sock"}, map[string]string{"HOME": "/Users/me"}, nil)
	if c := find(runPreflight(context.Background(), cfg, "/p", env), "stack", "docker"); c == nil || c.Status != api.CheckOK {
		t.Fatalf("colima socket: %+v", c)
	}
	// A remote engine can't be checked from here.
	env = testEnv([]string{"docker"}, nil, map[string]string{"DOCKER_HOST": "tcp://build:2375"}, nil)
	if c := find(runPreflight(context.Background(), cfg, "/p", env), "stack", "docker"); c != nil {
		t.Fatalf("remote engine: %+v", c)
	}
	// Not docker, no check.
	other := &config.Config{Services: []config.Service{{Name: "web", Command: "node x.js"}}}
	if c := find(runPreflight(context.Background(), other, "/p", testEnv([]string{"node"}, nil, nil, nil)), "web", "docker"); c != nil {
		t.Fatalf("%+v", c)
	}
}

func TestPreflightRemoteHostResolution(t *testing.T) {
	cfg := &config.Config{Services: []config.Service{svc("api", "", "https://api.internal.example/health", nil), svc("db", "", "http://localhost:5432/", nil)}}
	env := testEnv(nil, nil, nil, nil)
	var asked []string
	env.resolve = func(_ context.Context, host string) error {
		asked = append(asked, host)
		return errors.New("no such host")
	}
	r := runPreflight(context.Background(), cfg, "/p", env)
	if c := find(r, "api", "host"); c == nil || c.Status != api.CheckWarn || !strings.Contains(c.Message, "api.internal.example") {
		t.Fatalf("%+v", c)
	}
	if len(asked) != 1 { // localhost is never looked up
		t.Fatalf("looked up %v", asked)
	}
	env.resolve = func(context.Context, string) error { return nil }
	if c := find(runPreflight(context.Background(), cfg, "/p", env), "api", "host"); c != nil {
		t.Fatalf("resolves, so no finding: %+v", c)
	}
}
