package process

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Aareevs/Kestrel-CLI/internal/collectors"
	"github.com/Aareevs/Kestrel-CLI/internal/config"
	"github.com/Aareevs/Kestrel-CLI/internal/events"
	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

var fakesvc string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "kestrel-fakesvc")
	if err != nil {
		panic(err)
	}
	fakesvc = filepath.Join(dir, "fakesvc")
	if runtime.GOOS == "windows" {
		fakesvc += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", fakesvc, "../../tests/fakesvc").CombinedOutput(); err != nil {
		panic(fmt.Sprintf("building fakesvc: %v\n%s", err, out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

type evlog struct {
	mu  sync.Mutex
	evs []api.Event
}

func (l *evlog) Emit(e api.Event) { l.mu.Lock(); l.evs = append(l.evs, e); l.mu.Unlock() }

func (l *evlog) find(svc string, typ api.EventType) (int, *api.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.evs {
		if l.evs[i].ServiceID == svc && l.evs[i].Type == typ {
			e := l.evs[i]
			return i, &e
		}
	}
	return -1, nil
}

func (l *evlog) dump() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b strings.Builder
	for _, e := range l.evs {
		fmt.Fprintf(&b, "%d %s %s %s %s\n", e.Seq, e.ServiceID, e.Type, e.Severity, e.Message)
	}
	return b.String()
}

// harness runs a supervisor with a collector feeding an evlog.
func harness(t *testing.T, specs []ServiceSpec, opts Options) (*Supervisor, *evlog, context.CancelFunc, chan struct{}) {
	t.Helper()
	log := &evlog{}
	st := events.NewStamper(nil)
	var sup *Supervisor
	sink := collectors.SinkFunc(func(e api.Event) { sup.Sink(log).Emit(e) })
	coll := collectors.New(st, sink, collectors.Options{})
	var err error
	sup, err = NewSupervisor(specs, coll, opts)
	if err != nil {
		t.Fatal(err)
	}
	go coll.Run()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		sup.Run(ctx)
		coll.Close()
		coll.Wait()
		close(done)
	}()
	return sup, log, cancel, done
}

func waitEvent(t *testing.T, log *evlog, svc string, typ api.EventType) *api.Event {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, e := log.find(svc, typ); e != nil {
			return e
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no %s/%s event; got:\n%s", svc, typ, log.dump())
	return nil
}

func fast(h *config.Health) *config.Health {
	h.Interval = config.Duration(50 * time.Millisecond)
	h.Timeout = config.Duration(40 * time.Millisecond)
	h.Retries = 2
	// Generous: under a loaded machine (parallel test packages) a process can
	// take seconds just to start, and these tests are about ordering, not speed.
	h.StartupGrace = config.Duration(15 * time.Second)
	if h.Type == config.HealthHTTP {
		h.ExpectStatus = "200-399"
	}
	return h
}

func TestDependencyOrderAndReadiness(t *testing.T) {
	dbPort, apiPort := freePort(t), freePort(t)
	dbAddr := fmt.Sprintf("127.0.0.1:%d", dbPort)
	specs := []ServiceSpec{
		// Declared first but depends on db: must start second.
		{Name: "api", DependsOn: []string{"db"},
			Run:    &Spec{Argv: []string{fakesvc, "--name", "api", "--listen", fmt.Sprintf("127.0.0.1:%d", apiPort), "--connect", dbAddr}},
			Health: fast(&config.Health{Type: "http", URL: fmt.Sprintf("http://127.0.0.1:%d/health", apiPort)})},
		{Name: "db",
			Run:    &Spec{Argv: []string{fakesvc, "--name", "db", "--listen", dbAddr, "--listen-after", "300ms"}},
			Health: fast(&config.Health{Type: "tcp", Address: dbAddr})},
	}
	sup, log, cancel, done := harness(t, specs, Options{StopGrace: time.Second})
	waitEvent(t, log, "api", api.EventProbeReady)

	dbReady, _ := log.find("db", api.EventProbeReady)
	apiStart, _ := log.find("api", api.EventProcessStarted)
	if dbReady < 0 || apiStart < dbReady {
		t.Fatalf("api must start after db is ready:\n%s", log.dump())
	}
	for _, st := range sup.Status() {
		if st.Liveness != api.LivenessRunning || st.Readiness != api.ReadinessReady {
			t.Errorf("status %+v", st)
		}
	}
	cancel()
	<-done
	for _, name := range []string{"db", "api"} {
		_, e := log.find(name, api.EventProcessExited)
		if e == nil || !e.Attrs.Requested {
			t.Errorf("%s: expected a requested exit event:\n%s", name, log.dump())
		}
	}
}

func TestCrashIsRecordedAndDependentsStillStart(t *testing.T) {
	specs := []ServiceSpec{
		{Name: "db", Run: &Spec{Argv: []string{fakesvc, "--name", "db", "--exit-after", "100ms", "--exit-code", "1", "--exit-message", "FATAL: data directory has wrong ownership"}},
			Health: fast(&config.Health{Type: "tcp", Address: fmt.Sprintf("127.0.0.1:%d", freePort(t))})},
		{Name: "api", DependsOn: []string{"db"}, Run: &Spec{Argv: []string{fakesvc, "--name", "api", "--exit-after", "300ms"}}},
	}
	sup, log, cancel, done := harness(t, specs, Options{ExitWhenDone: true, StopGrace: time.Second})
	defer cancel()
	<-done
	crash := waitEvent(t, log, "db", api.EventProcessCrashed)
	if crash.Attrs.ExitCode == nil || *crash.Attrs.ExitCode != 1 || crash.Severity != api.SeverityError {
		t.Fatalf("crash event: %+v", crash)
	}
	if _, e := log.find("api", api.EventProcessStarted); e == nil {
		t.Fatalf("api should start even though its dependency failed:\n%s", log.dump())
	}
	if !strings.Contains(log.dump(), "starting anyway: dependency db") {
		t.Fatalf("expected a starting-anyway warning:\n%s", log.dump())
	}
	if !sup.AnyFailed() {
		t.Fatal("AnyFailed should be true")
	}
}

// The last thing a process prints before dying must be recorded before its
// exit, every time, so a diagnosis can see the cause. A burst of stderr lines
// right before the dying words keeps the reader busy when the process exits,
// which makes the race real (without the drain, the crash wins).
func TestDyingWordsPrecedeTheExit(t *testing.T) {
	for i := 0; i < 10; i++ {
		specs := []ServiceSpec{{Name: "w", Run: &Spec{Argv: []string{
			fakesvc, "--burst-stderr", "400", "--exit-after", "20ms", "--exit-message", "panic: last words", "--exit-code", "2",
		}}}}
		_, log, cancel, done := harness(t, specs, Options{ExitWhenDone: true, StopGrace: time.Second})
		<-done
		cancel()
		crashIdx, _ := log.find("w", api.EventProcessCrashed)
		log.mu.Lock()
		var wordsIdx = -1
		for j, e := range log.evs {
			if e.Message == "panic: last words" {
				wordsIdx = j
			}
		}
		log.mu.Unlock()
		if wordsIdx < 0 || crashIdx < 0 || wordsIdx > crashIdx {
			t.Fatalf("run %d: last words at %d, crash at %d:\n%s", i, wordsIdx, crashIdx, log.dump())
		}
	}
}

func TestAutoProbeFromLogs(t *testing.T) {
	port := freePort(t)
	specs := []ServiceSpec{{Name: "web", AutoProbe: true,
		Run: &Spec{Argv: []string{fakesvc, "--name", "web", "--listen", fmt.Sprintf("127.0.0.1:%d", port)}}}}
	sup, log, cancel, done := harness(t, specs, Options{StopGrace: time.Second})
	waitEvent(t, log, "web", api.EventProbeReady)
	if st := sup.Status()[0]; st.Readiness != api.ReadinessReady || !strings.Contains(st.Probe, fmt.Sprint(port)) {
		t.Fatalf("status %+v", st)
	}
	cancel()
	<-done
}

func TestExternalServiceIsOnlyProbed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	specs := []ServiceSpec{{Name: "redis", Health: fast(&config.Health{Type: "tcp", Address: ln.Addr().String()})}}
	sup, log, cancel, done := harness(t, specs, Options{})
	waitEvent(t, log, "redis", api.EventProbeReady)
	if st := sup.Status()[0]; st.Liveness != api.LivenessExternal || st.PID != 0 {
		t.Fatalf("status %+v", st)
	}
	cancel()
	<-done
	if _, e := log.find("redis", api.EventProcessExited); e != nil {
		t.Fatal("external services are never started or stopped")
	}
}

func TestShutdownLeavesNoOrphans(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "pids")
	specs := []ServiceSpec{
		{Name: "a", Run: &Spec{Argv: []string{fakesvc, "--children", "2", "--pidfile", pidfile}}},
		{Name: "b", Run: &Spec{Argv: []string{fakesvc, "--children", "1", "--ignore-term", "--pidfile", pidfile}}},
		{Name: "c", Run: &Spec{Shell: fakesvc + " --pidfile " + pidfile}},
	}
	_, _, cancel, done := harness(t, specs, Options{StopGrace: 300 * time.Millisecond})
	pids := readPIDs(t, pidfile, 6) // a + 2 children, b + 1 child, c
	for _, pid := range pids {
		if !running(pid) {
			t.Fatalf("pid %d exited before shutdown; the orphan check would be vacuous", pid)
		}
	}
	start := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown hung")
	}
	// b ignores SIGTERM, so shutdown must have waited the grace and escalated.
	if el := time.Since(start); el < 300*time.Millisecond {
		t.Fatalf("shutdown took %v; b should have needed SIGKILL after the 300ms grace", el)
	}
	assertAllGone(t, pids)
}

func TestNewSupervisorRejectsBadGraphs(t *testing.T) {
	coll := collectors.New(events.NewStamper(nil), collectors.SinkFunc(func(api.Event) {}), collectors.Options{})
	if _, err := NewSupervisor([]ServiceSpec{{Name: "a", DependsOn: []string{"b"}}, {Name: "b", DependsOn: []string{"a"}}}, coll, Options{}); err == nil {
		t.Error("cycle should fail")
	}
	if _, err := NewSupervisor([]ServiceSpec{{Name: "a", DependsOn: []string{"zzz"}}}, coll, Options{}); err == nil {
		t.Error("unknown dependency should fail")
	}
	if _, err := NewSupervisor([]ServiceSpec{{Name: "a"}, {Name: "a"}}, coll, Options{}); err == nil {
		t.Error("duplicate should fail")
	}
}

// A service that died, with its address then answered by some other process:
// the live line must not read as a healthy start of our service.
func TestReadyFromAnotherProcessIsNotAHealthyStart(t *testing.T) {
	port := freePort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	specs := []ServiceSpec{{Name: "api",
		Run:    &Spec{Argv: []string{fakesvc, "--name", "api", "--exit-after", "50ms", "--exit-code", "1"}},
		Health: fast(&config.Health{Type: "tcp", Address: addr})}}
	_, log, cancel, done := harness(t, specs, Options{StopGrace: time.Second})
	waitEvent(t, log, "api", api.EventProcessCrashed)
	ln, err := net.Listen("tcp", addr) // someone else takes the port after our process is gone
	if err != nil {
		t.Skipf("port taken: %v", err)
	}
	defer ln.Close()
	ev := waitEvent(t, log, "api", api.EventProbeReady)
	if !strings.Contains(ev.Message, "another process") {
		t.Errorf("ready message for a dead service: %q", ev.Message)
	}
	cancel()
	<-done
}

// Found by dogfooding: a vite dev server started while another process already
// held its port, and the probe was answered by that process, so "ready" appeared
// before the service had said anything. The supervisor now notes the port was
// already in use, and marks the ready line.
func TestPortAlreadyHeldBeforeStartIsNoted(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	addr := ln.Addr().String()
	specs := []ServiceSpec{{Name: "web",
		Run:    &Spec{Argv: []string{fakesvc, "--name", "web"}},
		Health: fast(&config.Health{Type: "tcp", Address: addr})}}
	_, log, cancel, done := harness(t, specs, Options{StopGrace: time.Second,
		PortHolder: func(context.Context, int) string { return "node (pid 4242)" }})
	ready := waitEvent(t, log, "web", api.EventProbeReady)
	if !strings.Contains(ready.Message, "already in use before start") {
		t.Errorf("ready line should say the port was already held: %q", ready.Message)
	}
	i, warn := log.find("web", api.EventLogLine)
	if i < 0 || warn.Severity != api.SeverityWarn || !strings.Contains(warn.Message, "node (pid 4242)") || warn.Attrs.Port == 0 {
		t.Errorf("no warning naming the holder:\n%s", log.dump())
	}
	cancel()
	<-done
}

// A free port gets no note.
func TestFreePortGetsNoPreheldNote(t *testing.T) {
	port := freePort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	specs := []ServiceSpec{{Name: "web",
		Run:    &Spec{Argv: []string{fakesvc, "--name", "web", "--listen", addr}},
		Health: fast(&config.Health{Type: "tcp", Address: addr})}}
	_, log, cancel, done := harness(t, specs, Options{StopGrace: time.Second})
	ready := waitEvent(t, log, "web", api.EventProbeReady)
	if strings.Contains(ready.Message, "already in use") {
		t.Errorf("free port, but: %q", ready.Message)
	}
	if i, w := log.find("web", api.EventLogLine); i >= 0 && w.Severity == api.SeverityWarn {
		t.Errorf("unexpected warning: %+v", w)
	}
	cancel()
	<-done
}
