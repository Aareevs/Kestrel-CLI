package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Aareevs/Kestrel-CLI/internal/config"
	"github.com/Aareevs/Kestrel-CLI/internal/portholder"
	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

// Preflight checks, without starting anything, whether the services in
// kestrel.yaml can start here: the program each command runs exists, a
// package.json script it calls exists and its dependencies are installed, the
// ports are free (and who holds them if not), no two services share a port,
// and every ${VAR} an env value refers to is set.
//
// It never executes a service command, never signals a process, and never
// prints an environment value (only variable names).
//
// With names, only those services and what they depend on are checked (the
// same selection `watch` makes).
func (a *App) Preflight(ctx context.Context, names ...string) (*api.PreflightReport, error) {
	cfg, _, err := a.LoadConfig()
	if err != nil {
		return nil, err
	}
	if len(names) > 0 {
		sel, err := selectServices(cfg, names)
		if err != nil {
			return nil, err
		}
		sub := *cfg
		sub.Services = nil
		for _, s := range cfg.Services {
			if sel[s.Name] {
				sub.Services = append(sub.Services, s)
			}
		}
		cfg = &sub
	}
	return runPreflight(ctx, cfg, a.ProjectRoot, realPreflightEnv()), nil
}

// preflightEnv is everything preflight asks the machine; tests replace it.
type preflightEnv struct {
	goos      string
	lookPath  func(string) (string, error)
	getenv    func(string) (string, bool)
	stat      func(string) (os.FileInfo, error)
	readFile  func(string) ([]byte, error)
	listening func(host string, port int) bool
	holder    func(ctx context.Context, port int) (portholder.Holder, bool)
	resolve   func(ctx context.Context, host string) error // nil: DNS is not checked
}

func realPreflightEnv() preflightEnv {
	return preflightEnv{
		goos:     runtime.GOOS,
		lookPath: exec.LookPath,
		getenv:   os.LookupEnv,
		stat:     os.Stat,
		readFile: os.ReadFile,
		listening: func(host string, port int) bool {
			c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 400*time.Millisecond)
			if err != nil {
				return false
			}
			c.Close()
			return true
		},
		holder: portholder.Lookup,
		resolve: func(ctx context.Context, host string) error {
			ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			_, err := net.DefaultResolver.LookupHost(ctx, host)
			return err
		},
	}
}

func runPreflight(ctx context.Context, cfg *config.Config, root string, env preflightEnv) *api.PreflightReport {
	r := &api.PreflightReport{SchemaVersion: api.SchemaVersion, Services: len(cfg.Services), Checks: []api.PreflightCheck{}}
	add := func(svc, name string, st api.CheckStatus, msg, hint string) {
		r.Checks = append(r.Checks, api.PreflightCheck{Service: svc, Name: name, Status: st, Message: msg, Hint: hint})
	}

	owners := map[int][]string{} // port -> services that would start there
	for _, s := range cfg.Services {
		dir := root
		if s.Dir != "" {
			dir = resolveDir(root, s.Dir)
		}
		started := s.Command != ""
		if started {
			checkCommands(s, dir, env, add)
			checkNodeProject(s, dir, root, env, add)
			checkDotenv(s, dir, env, add)
			checkDocker(s, env, add)
		}
		checkRemoteHost(ctx, s, env, add)
		checkEnvRefs(s, env, add)
		if port, host, ok := servicePort(s); ok {
			if started {
				owners[port] = append(owners[port], s.Name)
			}
			checkPort(ctx, s, host, port, started, env, add)
		}
	}
	var ports []int
	for p, names := range owners {
		if len(names) > 1 {
			ports = append(ports, p)
		}
	}
	sort.Ints(ports)
	for _, p := range ports {
		names := owners[p]
		add(names[0], "port", api.CheckFail, fmt.Sprintf("%s all expect port %d, so they can't run together", strings.Join(names, ", "), p),
			"give all but one a different port in their command and health probe")
	}

	r.OK = true
	for _, c := range r.Checks {
		if c.Status == api.CheckFail {
			r.OK = false
		}
	}
	// Keep a stable, service-by-service order.
	order := map[string]int{}
	for i, s := range cfg.Services {
		order[s.Name] = i
	}
	sort.SliceStable(r.Checks, func(i, j int) bool { return order[r.Checks[i].Service] < order[r.Checks[j].Service] })
	return r
}

// shellBuiltins are not programs on PATH; a command that starts with one can't
// be checked that way.
var shellBuiltins = map[string]bool{
	"cd": true, "export": true, "source": true, ".": true, "exec": true, "set": true, "eval": true, "exit": true,
	"true": true, "false": true, ":": true, "echo": true, "printf": true, "test": true, "[": true, "[[": true, "wait": true,
	"trap": true, "ulimit": true, "umask": true, "unset": true, "read": true, "time": true, "command": true, "type": true,
	"if": true, "then": true, "else": true, "fi": true, "for": true, "while": true, "do": true, "done": true, "case": true,
	"esac": true, "{": true, "}": true, "(": true, ")": true, "!": true, "alias": true, "cmd": true,
	// cmd.exe
	"dir": true, "call": true, "start": true, "copy": true, "del": true, "rem": true, "pause": true, "ver": true, "title": true,
}

// shellLeaders are keywords that precede a command ("then foo", "do foo").
var shellLeaders = map[string]bool{"then": true, "else": true, "elif": true, "do": true, "while": true, "until": true, "time": true, "!": true}

// commandPrograms returns the program each simple command in a shell line
// would run, in order. Variables, subshells and builtins are skipped, because
// they can't be resolved without running the shell.
func commandPrograms(line string) []string {
	var progs []string
	for _, seg := range splitShellSegments(line) {
		toks := strings.Fields(seg)
		i := 0
		for i < len(toks) && isAssignment(toks[i]) { // FOO=bar prog
			i++
		}
		for i < len(toks) && (toks[i] == "exec" || toks[i] == "command" || shellLeaders[toks[i]]) {
			i++
		}
		if i >= len(toks) {
			continue
		}
		tok := strings.Trim(toks[i], `"'`)
		if tok == "" || shellBuiltins[strings.ToLower(tok)] || strings.ContainsAny(tok, "$`*?<>(){}") {
			continue
		}
		progs = append(progs, tok)
	}
	return progs
}

func isAssignment(t string) bool {
	i := strings.IndexByte(t, '=')
	if i <= 0 {
		return false
	}
	for j, r := range t[:i] {
		if !(r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (j > 0 && r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

// splitShellSegments splits on && || ; | and & (outside quotes), keeping it
// simple: this only needs the first word of each piece.
func splitShellSegments(line string) []string {
	var segs []string
	var cur strings.Builder
	var quote rune
	rs := []rune(line)
	flush := func() { segs = append(segs, cur.String()); cur.Reset() }
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
			cur.WriteRune(r)
		case r == '"' || r == '\'':
			quote = r
			cur.WriteRune(r)
		case r == '&' || r == '|' || r == ';':
			flush()
			if i+1 < len(rs) && rs[i+1] == r && r != ';' {
				i++
			}
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return segs
}

func checkCommands(s config.Service, dir string, env preflightEnv, add func(svc, name string, st api.CheckStatus, msg, hint string)) {
	seen := map[string]bool{}
	for _, prog := range commandPrograms(s.Command) {
		if seen[prog] {
			continue
		}
		seen[prog] = true
		if strings.ContainsAny(prog, `/\`) { // a path: relative to the service's directory
			p := prog
			if !filepath.IsAbs(p) {
				p = filepath.Join(dir, p)
			}
			fi, err := env.stat(p)
			switch {
			case err != nil:
				add(s.Name, "command", api.CheckFail, fmt.Sprintf("%s does not exist", prog), "build it first, or fix the path in the command")
			case fi.IsDir():
				add(s.Name, "command", api.CheckFail, fmt.Sprintf("%s is a directory", prog), "")
			case env.goos != "windows" && fi.Mode()&0o111 == 0:
				add(s.Name, "command", api.CheckFail, fmt.Sprintf("%s is not executable", prog), "chmod +x it, or run it through its interpreter")
			default:
				add(s.Name, "command", api.CheckOK, prog+" found", "")
			}
			continue
		}
		if p, err := env.lookPath(prog); err != nil {
			hint := "install it, or start Kestrel from a shell where it is on PATH"
			if prog == "python3" { // Windows (and some minimal images) have python or py instead
				for _, alt := range []string{"python", "py"} {
					if _, e := env.lookPath(alt); e == nil {
						hint = fmt.Sprintf("%s is on PATH: use it in this service's command instead of python3", alt)
						break
					}
				}
			}
			add(s.Name, "command", api.CheckFail, fmt.Sprintf("%s is not on PATH", prog), hint)
		} else {
			add(s.Name, "command", api.CheckOK, fmt.Sprintf("%s found (%s)", prog, p), "")
		}
	}
}

// packageScript returns the script name in "npm run X", "yarn run X",
// "pnpm run X" or "bun run X" (the forms where the script must exist).
func packageScript(line string) (manager, script string, ok bool) {
	for _, seg := range splitShellSegments(line) {
		t := strings.Fields(seg)
		for len(t) > 0 && isAssignment(t[0]) {
			t = t[1:]
		}
		if len(t) >= 3 && t[1] == "run" && (t[0] == "npm" || t[0] == "yarn" || t[0] == "pnpm" || t[0] == "bun") {
			script = t[2]
			if strings.HasPrefix(script, "-") || strings.ContainsAny(seg, "$`") {
				return "", "", false
			}
			for _, f := range t[3:] { // workspace/prefix selection means a different package.json
				if f == "-w" || f == "--workspace" || f == "--workspaces" || f == "--prefix" || f == "--filter" || f == "-F" || f == "--cwd" {
					return "", "", false
				}
			}
			return t[0], script, true
		}
	}
	return "", "", false
}

// checkNodeProject: for package-manager commands, the script exists and the
// dependencies are installed (a missing node_modules is the most common reason
// "npm run dev" dies with "vite: command not found").
func checkNodeProject(s config.Service, dir, root string, env preflightEnv, add func(svc, name string, st api.CheckStatus, msg, hint string)) {
	first := commandPrograms(s.Command)
	if len(first) == 0 {
		return
	}
	switch first[0] {
	case "npm", "yarn", "pnpm", "bun", "npx":
	default:
		return
	}
	raw, err := env.readFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return // no package.json here: nothing more to say
	}
	if mgr, script, ok := packageScript(s.Command); ok {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if json.Unmarshal(raw, &pkg) == nil {
			if _, has := pkg.Scripts[script]; !has {
				add(s.Name, "script", api.CheckFail, fmt.Sprintf("package.json has no %q script (%s run %s)", script, mgr, script), "see the scripts in package.json")
			} else {
				add(s.Name, "script", api.CheckOK, fmt.Sprintf("package.json has a %q script", script), "")
			}
		}
	}
	if !hasNodeModules(dir, root, env) {
		add(s.Name, "dependencies", api.CheckWarn, "no node_modules found: dependencies are probably not installed", "run "+first[0]+" install in "+displayDir(root, dir))
	}
}

// hasNodeModules looks in the service directory and each parent up to the
// project root (workspaces hoist node_modules).
func hasNodeModules(dir, root string, env preflightEnv) bool {
	for d := dir; ; d = filepath.Dir(d) {
		for _, n := range []string{"node_modules", ".pnp.cjs", ".pnp.js"} {
			if _, err := env.stat(filepath.Join(d, n)); err == nil {
				return true
			}
		}
		if d == root || d == filepath.Dir(d) {
			return false
		}
	}
}

func displayDir(root, dir string) string {
	if rel, err := filepath.Rel(root, dir); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return "the project"
}

func checkEnvRefs(s config.Service, env preflightEnv, add func(svc, name string, st api.CheckStatus, msg, hint string)) {
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		refs, err := config.Refs(s.Env[k])
		if err != nil {
			continue // config validation reports malformed references
		}
		var missing []string
		for _, name := range refs {
			if _, ok := env.getenv(name); !ok {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			add(s.Name, "env", api.CheckFail, fmt.Sprintf("%s refers to ${%s}, which is not set in this shell", k, strings.Join(missing, "}, ${")),
				"export it before starting Kestrel (values are never printed)")
		}
	}
}

// servicePort finds the local port a service is expected to listen on, from its
// health probe. Probes of other hosts say nothing about this machine.
func servicePort(s config.Service) (port int, host string, ok bool) {
	if s.Health == nil {
		return 0, "", false
	}
	switch s.Health.Type {
	case config.HealthHTTP:
		u, err := url.Parse(s.Health.URL)
		if err != nil || u.Port() == "" {
			return 0, "", false
		}
		host = u.Hostname()
		port, err = strconv.Atoi(u.Port())
		if err != nil {
			return 0, "", false
		}
	case config.HealthTCP:
		h, p, err := net.SplitHostPort(s.Health.Address)
		if err != nil {
			return 0, "", false
		}
		host = h
		if port, err = strconv.Atoi(p); err != nil {
			return 0, "", false
		}
	default:
		return 0, "", false
	}
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1", "0.0.0.0", "[::]", "::":
		if host == "localhost" || host == "0.0.0.0" || host == "::" || host == "[::]" {
			host = "127.0.0.1"
		}
		return port, host, port > 0 && port <= 65535
	}
	if strings.HasPrefix(host, "127.") {
		return port, host, port > 0 && port <= 65535
	}
	return 0, "", false
}

func checkPort(ctx context.Context, s config.Service, host string, port int, started bool, env preflightEnv, add func(svc, name string, st api.CheckStatus, msg, hint string)) {
	held := env.listening(host, port) || (host == "127.0.0.1" && env.listening("::1", port))
	switch {
	case started && held:
		who := "another process"
		if h, ok := env.holder(ctx, port); ok {
			who = fmt.Sprintf("pid %d", h.PID)
			if h.Name != "" {
				who = fmt.Sprintf("%s (pid %d)", h.Name, h.PID)
			}
		}
		add(s.Name, "port", api.CheckFail, fmt.Sprintf("port %d is already in use by %s, so %s would fail to start", port, who, s.Name),
			"stop it yourself, or move "+s.Name+" to a free port. Kestrel never signals processes it didn't start")
	case started:
		add(s.Name, "port", api.CheckOK, fmt.Sprintf("port %d is free", port), "")
	case held:
		add(s.Name, "port", api.CheckOK, fmt.Sprintf("something is listening on port %d (observed, not started by Kestrel)", port), "")
	default:
		add(s.Name, "port", api.CheckWarn, fmt.Sprintf("nothing is listening on port %d; %s is observed, not started by Kestrel", port, s.Name), "start it yourself before relying on its probe")
	}
}

// checkDotenv warns when a project ships .env.example but has no .env: the
// usual reason a freshly cloned project starts and then fails on a missing
// variable. Only names of files are looked at, never their contents.
func checkDotenv(s config.Service, dir string, env preflightEnv, add func(svc, name string, st api.CheckStatus, msg, hint string)) {
	exists := func(name string) bool { _, err := env.stat(filepath.Join(dir, name)); return err == nil }
	var example string
	for _, n := range []string{".env.example", ".env.sample", ".env.template"} {
		if exists(n) {
			example = n
			break
		}
	}
	if example == "" {
		return
	}
	for _, n := range []string{".env", ".env.local", ".env.development", ".env.development.local"} {
		if exists(n) {
			return
		}
	}
	add(s.Name, "env-file", api.CheckWarn, fmt.Sprintf("%s has %s but no .env file", s.Name, example),
		"copy "+example+" to .env and fill in the values")
}

// dockerPrograms are commands that need a container engine's socket.
var dockerPrograms = map[string]bool{"docker": true, "docker-compose": true}

// checkDocker warns when a service runs docker and no engine socket can be
// found. It never runs docker. It is a warning, not a failure, because engines
// (Colima, Podman, remote hosts, Windows named pipes) keep their socket in
// places this can't know.
func checkDocker(s config.Service, env preflightEnv, add func(svc, name string, st api.CheckStatus, msg, hint string)) {
	if env.goos == "windows" {
		return // a named pipe; not checkable without talking to it
	}
	uses := false
	for _, prog := range commandPrograms(s.Command) {
		if dockerPrograms[filepath.Base(prog)] {
			uses = true
		}
	}
	if !uses {
		return
	}
	if h, ok := env.getenv("DOCKER_HOST"); ok && h != "" && !strings.HasPrefix(h, "unix://") {
		return // a remote engine
	}
	var socks []string
	if h, ok := env.getenv("DOCKER_HOST"); ok && strings.HasPrefix(h, "unix://") {
		socks = append(socks, strings.TrimPrefix(h, "unix://"))
	}
	socks = append(socks, "/var/run/docker.sock")
	if home, ok := env.getenv("HOME"); ok && home != "" {
		socks = append(socks, filepath.Join(home, ".docker", "run", "docker.sock"), filepath.Join(home, ".colima", "default", "docker.sock"),
			filepath.Join(home, ".orbstack", "run", "docker.sock"), filepath.Join(home, ".rd", "docker.sock"))
	}
	if x, ok := env.getenv("XDG_RUNTIME_DIR"); ok && x != "" {
		socks = append(socks, filepath.Join(x, "docker.sock"))
	}
	for _, sock := range socks {
		if _, err := env.stat(sock); err == nil {
			add(s.Name, "docker", api.CheckOK, "a container engine socket exists ("+sock+")", "")
			return
		}
	}
	add(s.Name, "docker", api.CheckWarn, "no container engine socket found, so "+s.Name+" may not be able to reach Docker",
		"start Docker Desktop (or your engine); this is a warning because engines keep their socket in different places")
}

// checkRemoteHost warns when a health probe targets another host that does not
// resolve from here (offline, or a VPN that is not up). A name lookup only.
func checkRemoteHost(ctx context.Context, s config.Service, env preflightEnv, add func(svc, name string, st api.CheckStatus, msg, hint string)) {
	if env.resolve == nil || s.Health == nil {
		return
	}
	var host string
	switch s.Health.Type {
	case config.HealthHTTP:
		if u, err := url.Parse(s.Health.URL); err == nil {
			host = u.Hostname()
		}
	case config.HealthTCP:
		if h, _, err := net.SplitHostPort(s.Health.Address); err == nil {
			host = h
		}
	}
	if host == "" || host == "localhost" || net.ParseIP(host) != nil || strings.HasPrefix(host, "127.") {
		return
	}
	if err := env.resolve(ctx, host); err != nil {
		add(s.Name, "host", api.CheckWarn, fmt.Sprintf("%s's probe host %s does not resolve from here", s.Name, host),
			"check your network or VPN; this is a warning because Kestrel only probes it")
	}
}
