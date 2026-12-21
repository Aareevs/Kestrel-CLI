package diagnosis

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Aareevs/Kestrel-CLI/internal/correlation"
	"github.com/Aareevs/Kestrel-CLI/internal/diagnosis/rules"
	"github.com/Aareevs/Kestrel-CLI/internal/events"
	"github.com/Aareevs/Kestrel-CLI/internal/graph"
	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

// stream builds a deterministic session with an injected clock.
type stream struct {
	t0  time.Time
	seq uint64
	evs []api.Event
}

func newStream() *stream { return &stream{t0: time.Date(2026, 10, 1, 10, 32, 0, 0, time.UTC)} }

func (s *stream) add(ms int, svc string, typ api.EventType, sev api.Severity, msg string, a api.Attrs) {
	s.seq++
	s.evs = append(s.evs, api.Event{ID: fmt.Sprintf("01EVT%021d", s.seq), Seq: s.seq, Time: s.t0.Add(time.Duration(ms) * time.Millisecond),
		ServiceID: svc, Type: typ, Severity: sev, Message: msg, Attrs: a, Fingerprint: events.Fingerprint(msg)})
}

// line classifies a raw log line the way the collector would.
func (s *stream) line(ms int, svc, msg string) {
	c := events.Classify(msg)
	s.add(ms, svc, c.Type, c.Severity, msg, api.Attrs{PatternID: c.PatternID, Port: c.Port, Target: c.Target})
}
func (s *stream) started(ms int, svc string) {
	s.add(ms, svc, api.EventProcessStarted, api.SeverityInfo, "started", api.Attrs{})
}
func (s *stream) ready(ms int, svc string) {
	s.add(ms, svc, api.EventProbeReady, api.SeverityInfo, "ready: probe passing", api.Attrs{})
}
func (s *stream) crash(ms int, svc string, code int) {
	s.add(ms, svc, api.EventProcessCrashed, api.SeverityError, fmt.Sprintf("crashed (exit code %d)", code), api.Attrs{ExitCode: &code})
}
func (s *stream) timeout(ms int, svc string) {
	s.add(ms, svc, api.EventStartupTimeout, api.SeverityError, "never became ready", api.Attrs{})
}

// diagnose correlates the stream and diagnoses every incident.
func diagnose(t *testing.T, topo api.Topology, s *stream) []api.IncidentDiagnosis {
	t.Helper()
	g := graph.Build(topo, s.evs)
	var out []api.IncidentDiagnosis
	for _, in := range correlation.Correlate(s.evs, g, 0) {
		tail := map[string][]api.Event{}
		for svc, first := range in.First {
			for _, e := range s.evs {
				if e.ServiceID == svc && e.Seq < first.Seq+20 {
					tail[svc] = append(tail[svc], e)
				}
			}
		}
		d := Diagnose(&rules.Context{Incident: in, Graph: g, Events: s.evs, Tail: tail, GOOS: "linux"})
		checkInvariants(t, d)
		out = append(out, d)
	}
	return out
}

// checkInvariants: every hypothesis cites evidence, ranks are 1..n, levels valid.
func checkInvariants(t *testing.T, d api.IncidentDiagnosis) {
	t.Helper()
	for i, h := range d.Hypotheses {
		if len(h.Supporting) == 0 {
			t.Fatalf("hypothesis %q has no evidence", h.Title)
		}
		for _, e := range h.Supporting {
			if e.EventID == "" {
				t.Fatalf("hypothesis %q cites evidence without an event ID", h.Title)
			}
		}
		if h.Rank != i+1 || h.Claim != api.ClaimHypothesis || h.Confidence.Level == "" || len(h.Confidence.Factors) == 0 || h.NextStep.Description == "" {
			t.Fatalf("malformed hypothesis: %+v", h)
		}
	}
}

func ruleIDs(d api.IncidentDiagnosis) string {
	var ids []string
	for _, h := range d.Hypotheses {
		ids = append(ids, fmt.Sprintf("%s:%s[%s]", h.RuleID, h.Confidence.Level, h.Title))
	}
	return strings.Join(ids, " ")
}

var chain = api.Topology{Services: []api.ServiceTopology{
	{Name: "database", Ports: []int{5432}},
	{Name: "api", DependsOn: []string{"database"}, Ports: []int{8080}},
	{Name: "frontend", DependsOn: []string{"api"}, Ports: []int{5173}},
}}

// Scenario A in miniature: the database fails to initialize; api and
// frontend fail after it.
func TestDatabaseStartupFailureLeadsWithDatabase(t *testing.T) {
	s := newStream()
	s.started(0, "database")
	s.line(200, "database", "FATAL:  database files are incompatible with server")
	s.crash(210, "database", 1)
	s.started(300, "api")
	for i := 0; i < 14; i++ {
		s.line(400+i*100, "api", "dial tcp 127.0.0.1:5432: connect: connection refused")
	}
	s.timeout(1900, "api")
	s.started(2000, "frontend")
	s.ready(2100, "frontend")
	s.line(2200, "frontend", "Error: connect ECONNREFUSED 127.0.0.1:8080")

	ds := diagnose(t, chain, s)
	if len(ds) != 1 {
		t.Fatalf("incidents: %d", len(ds))
	}
	d := ds[0]
	if d.Status != api.ClaimHypothesis {
		t.Fatalf("status %s", d.Status)
	}
	top := d.Hypotheses[0]
	if top.RuleID != "K002-dependency-down" || top.Confidence.Level != api.ConfidenceHigh || top.Services[0] != "database" ||
		!strings.Contains(top.Title, "database failed first; api, frontend failed because of it") {
		t.Fatalf("top hypothesis: %s / %s / %s\nall: %s", top.RuleID, top.Confidence.Level, top.Title, ruleIDs(d))
	}
	if len(top.Contradicting) != 0 {
		t.Fatalf("no contradictions expected: %+v", top.Contradicting)
	}
	// The repeated refusals are one collapsed evidence line.
	found := false
	for _, e := range top.Supporting {
		if e.Service == "api" && e.Count == 14 && strings.Contains(e.Summary, "connection refused to 127.0.0.1:5432") {
			found = true
		}
	}
	if !found {
		t.Fatalf("collapsed api evidence missing: %+v", top.Supporting)
	}
	// The database's own startup failure is also proposed, high, from its FATAL line.
	second := d.Hypotheses[1]
	if second.RuleID != "K004-startup-failure" || second.Confidence.Level != api.ConfidenceHigh || !strings.Contains(second.Title, "database failed during startup: FATAL") {
		t.Fatalf("second: %s %s %s", second.RuleID, second.Confidence.Level, second.Title)
	}
	// api's own startup failure is recognized as probably downstream.
	for _, h := range d.Hypotheses {
		if h.RuleID == "K004-startup-failure" && h.Services[0] == "api" {
			if h.Confidence.Level != api.ConfidenceLow || len(h.Contradicting) == 0 {
				t.Fatalf("api's startup failure should be low and contradicted: %+v", h)
			}
		}
	}
	for _, h := range d.Hypotheses {
		if h.RuleID == "K005-dependency-not-running" {
			t.Fatalf("every refused port here belongs to a supervised service; K005 must stay quiet: %q", h.Title)
		}
	}
	if d.NextStep.Command != "kestrel timeline --service database" {
		t.Fatalf("next step: %+v", d.NextStep)
	}
	if len(d.Symptoms) != 2 || d.Symptoms[0].Service != "api" || d.Symptoms[0].Claim != api.ClaimCorrelated {
		t.Fatalf("symptoms: %+v", d.Symptoms)
	}
}

func TestPortConflict(t *testing.T) {
	s := newStream()
	s.started(0, "web")
	s.line(100, "web", "Error: listen EADDRINUSE: address already in use :::3000")
	s.crash(120, "web", 1)
	d := diagnose(t, api.Topology{Services: []api.ServiceTopology{{Name: "web"}}}, s)[0]
	top := d.Hypotheses[0]
	if top.RuleID != "K001-port-conflict" || top.Confidence.Level != api.ConfidenceHigh || !strings.Contains(top.Title, "port 3000 is already in use") {
		t.Fatalf("top: %+v\nall: %s", top, ruleIDs(d))
	}
	if top.NextStep.Command != "lsof -nP -iTCP:3000 -sTCP:LISTEN" || !strings.Contains(top.NextStep.Description, "never signals processes it didn't start") {
		t.Fatalf("next step: %+v", top.NextStep)
	}
	for _, h := range d.Hypotheses {
		if h.RuleID == "K004-startup-failure" {
			t.Fatal("K004 must defer to the more precise K001")
		}
	}
	// Windows gets a Windows command.
	g := graph.Build(api.Topology{}, s.evs)
	in := correlation.Correlate(s.evs, g, 0)[0]
	h := rules.PortConflict{}.Evaluate(&rules.Context{Incident: in, Graph: g, Events: s.evs, GOOS: "windows"})[0]
	if h.NextStep.Command != "netstat -ano | findstr :3000" {
		t.Fatalf("windows command: %s", h.NextStep.Command)
	}
}

func TestPortConflictContradictedByLaterReadiness(t *testing.T) {
	s := newStream()
	s.line(100, "web", "Port 5173 is in use, trying another one...")
	s.ready(400, "web")
	d := diagnose(t, api.Topology{}, s)[0]
	h := d.Hypotheses[0]
	if h.RuleID != "K001-port-conflict" || h.Confidence.Level != api.ConfidenceLow || len(h.Contradicting) != 1 || d.Status != api.ClaimUnresolved {
		t.Fatalf("got %s %s contradicting=%d status=%s", h.RuleID, h.Confidence.Level, len(h.Contradicting), d.Status)
	}
}

// A foreign process answered the readiness probe while the service itself died
// on EADDRINUSE. The diagnosis must blame the port, not claim a healthy start.
func TestForeignProcessAnsweringTheProbeIsNotAHealthyStart(t *testing.T) {
	s := newStream()
	s.started(0, "api")
	s.ready(10, "api")
	s.line(20, "api", "Error: listen EADDRINUSE: address already in use 127.0.0.1:5173")
	s.crash(30, "api", 1)
	d := diagnose(t, api.Topology{Services: []api.ServiceTopology{{Name: "api"}}}, s)[0]
	if got := d.Hypotheses[0]; got.RuleID != "K001-port-conflict" || !strings.Contains(got.Explanation, "answer came from the process that holds the port") {
		t.Fatalf("top: %s %q", got.RuleID, got.Explanation)
	}
	for _, h := range d.Hypotheses {
		if h.RuleID == "K003-crash-after-start" {
			t.Fatalf("K003 claims a healthy start that a foreign process faked: %s", ruleIDs(d))
		}
	}
}

func TestPortConflictNamesTheHolderWhenKnown(t *testing.T) {
	s := newStream()
	s.started(0, "api")
	s.line(100, "api", "Error: listen EADDRINUSE: address already in use 127.0.0.1:5173")
	s.evs[len(s.evs)-1].Attrs.HolderPID, s.evs[len(s.evs)-1].Attrs.HolderName = 72853, "node"
	s.crash(120, "api", 1)
	top := diagnose(t, api.Topology{Services: []api.ServiceTopology{{Name: "api"}}}, s)[0].Hypotheses[0]
	if top.RuleID != "K001-port-conflict" || !strings.Contains(top.Title, "in use by node (pid 72853)") ||
		!strings.Contains(top.NextStep.Description, "never signals") || strings.Contains(top.NextStep.Command, "kill") {
		t.Fatalf("title %q next %+v", top.Title, top.NextStep)
	}
}

func TestPortConflictWithoutAHolderKeepsTheGenericText(t *testing.T) {
	s := newStream()
	s.line(100, "api", "Error: listen EADDRINUSE: address already in use 127.0.0.1:5173")
	s.crash(120, "api", 1)
	top := diagnose(t, api.Topology{Services: []api.ServiceTopology{{Name: "api"}}}, s)[0].Hypotheses[0]
	if strings.Contains(top.Title, " by ") || !strings.Contains(top.Title, "port 5173 is already in use") {
		t.Fatalf("title %q", top.Title)
	}
}

func TestCrashAfterHealthyStart(t *testing.T) {
	s := newStream()
	s.started(0, "worker")
	s.ready(300, "worker")
	s.line(2000, "worker", "processing job 42")
	s.line(2100, "worker", "panic: runtime error: invalid memory address or nil pointer dereference")
	s.crash(2110, "worker", 2)
	d := diagnose(t, api.Topology{}, s)[0]
	h := d.Hypotheses[0]
	if h.RuleID != "K003-crash-after-start" || h.Confidence.Level != api.ConfidenceHigh || !strings.Contains(h.Title, "panic: runtime error") {
		t.Fatalf("got %s %s %q", h.RuleID, h.Confidence.Level, h.Title)
	}
	// Facts and possibilities stay separate in the explanation.
	if !strings.HasPrefix(h.Explanation, "Observed: worker was ready at") || !strings.Contains(h.Explanation, "Hypothesis:") {
		t.Fatalf("explanation: %s", h.Explanation)
	}
	if len(h.Supporting) != 3 { // ready, panic line, crash
		t.Fatalf("evidence: %+v", h.Supporting)
	}
	for _, other := range d.Hypotheses {
		if other.RuleID == "K004-startup-failure" {
			t.Fatal("a service that was ready did not fail during startup")
		}
	}
}

func TestCrashAfterStartWithoutVisibleCause(t *testing.T) {
	s := newStream()
	s.ready(100, "worker")
	s.line(500, "worker", "all good")
	s.crash(600, "worker", 137)
	d := diagnose(t, api.Topology{}, s)[0]
	h := d.Hypotheses[0]
	if h.RuleID != "K003-crash-after-start" || h.Confidence.Level != api.ConfidenceLow || !strings.Contains(h.Title, "cause not visible") || d.Status != api.ClaimUnresolved {
		t.Fatalf("got %s %s %q status=%s", h.RuleID, h.Confidence.Level, h.Title, d.Status)
	}
}

func TestAmbiguousSimultaneousFailures(t *testing.T) {
	s := newStream()
	s.started(0, "billing")
	s.started(0, "search")
	s.line(900, "billing", "ERROR: could not load pricing table")
	s.crash(950, "billing", 1)
	s.line(980, "search", "ERROR: index directory is locked")
	s.crash(1000, "search", 1)
	d := diagnose(t, api.Topology{Services: []api.ServiceTopology{{Name: "billing"}, {Name: "search"}}}, s)[0]
	if d.Status != api.ClaimUnresolved || d.Incident.InitiatingKnown || d.Incident.CorrelationStrength != api.CorrelationWeak {
		t.Fatalf("status=%s known=%v strength=%s", d.Status, d.Incident.InitiatingKnown, d.Incident.CorrelationStrength)
	}
	if len(d.Hypotheses) != 2 || d.Hypotheses[0].Confidence.Level != d.Hypotheses[1].Confidence.Level {
		t.Fatalf("expected two competing hypotheses of equal confidence: %s", ruleIDs(d))
	}
	if d.Hypotheses[0].Services[0] == d.Hypotheses[1].Services[0] {
		t.Fatal("competing hypotheses should be about different services")
	}
	if !strings.Contains(d.NextStep.Description, "failed independently") || d.NextStep.Command != "kestrel timeline --service billing" {
		t.Fatalf("lead next step: %+v", d.NextStep)
	}
	if len(d.Symptoms) != 0 {
		t.Fatal("nothing is a downstream symptom when the initiator is unknown")
	}
}

func TestDependencyNotRunning(t *testing.T) {
	s := newStream()
	s.started(0, "api")
	for i := 0; i < 5; i++ {
		s.line(100+i*100, "api", "dial tcp 127.0.0.1:6379: connect: connection refused")
	}
	d := diagnose(t, api.Topology{Services: []api.ServiceTopology{{Name: "api"}}}, s)[0]
	h := d.Hypotheses[0]
	if h.RuleID != "K005-dependency-not-running" || h.Confidence.Level != api.ConfidenceMedium || !strings.Contains(h.Title, "127.0.0.1:6379 isn't running") || h.NextStep.Command != "lsof -nP -iTCP:6379 -sTCP:LISTEN" {
		t.Fatalf("got %+v", h)
	}
	if h.Supporting[0].Count != 5 {
		t.Fatalf("collapsed count: %+v", h.Supporting)
	}
}

func TestExternalDependencyDown(t *testing.T) {
	topo := api.Topology{Services: []api.ServiceTopology{{Name: "api"}, {Name: "redis", External: true, Ports: []int{6379}}}}
	s := newStream()
	s.add(0, "redis", api.EventStartupTimeout, api.SeverityError, "never became ready", api.Attrs{})
	s.line(100, "api", "Could not connect to Redis at 127.0.0.1:6379: Connection refused")
	d := diagnose(t, topo, s)[0]
	var h *api.Hypothesis
	for i := range d.Hypotheses {
		if d.Hypotheses[i].RuleID == "K005-dependency-not-running" {
			h = &d.Hypotheses[i]
		}
	}
	if h == nil || h.Confidence.Level != api.ConfidenceHigh || !strings.Contains(h.Title, "which Kestrel doesn't start") {
		t.Fatalf("got %s", ruleIDs(d))
	}
}

func TestMissingModule(t *testing.T) {
	s := newStream()
	s.started(0, "web")
	s.line(100, "web", "Error: Cannot find module 'express'")
	s.crash(120, "web", 1)
	d := diagnose(t, api.Topology{}, s)[0]
	found := false
	for _, h := range d.Hypotheses {
		if h.RuleID == "K006-missing-module" && h.Confidence.Level == api.ConfidenceHigh {
			found = true
		}
	}
	if !found {
		t.Fatalf("got %s", ruleIDs(d))
	}
}

// Java and Kotlin: Spring Boot's own wording for a taken port is recognized, so
// the port-conflict diagnosis (and its lsof next step) works for JVM services.
func TestSpringPortConflict(t *testing.T) {
	s := newStream()
	s.started(0, "orders")
	s.line(100, "orders", "***************************")
	s.line(110, "orders", "APPLICATION FAILED TO START")
	s.line(120, "orders", "Web server failed to start. Port 8080 was already in use.")
	s.crash(150, "orders", 1)
	d := diagnose(t, api.Topology{Services: []api.ServiceTopology{{Name: "orders"}}}, s)[0]
	top := d.Hypotheses[0]
	if top.RuleID != "K001-port-conflict" || top.Confidence.Level != api.ConfidenceHigh || !strings.Contains(top.Title, "port 8080 is already in use") ||
		top.NextStep.Command != "lsof -nP -iTCP:8080 -sTCP:LISTEN" {
		t.Fatalf("top: %+v\nall: %s", top, ruleIDs(d))
	}
}

func TestMissingJavaClassSuggestsABuild(t *testing.T) {
	s := newStream()
	s.started(0, "orders")
	s.line(100, "orders", `Exception in thread "main" java.lang.NoClassDefFoundError: org/springframework/boot/SpringApplication`)
	s.crash(120, "orders", 1)
	d := diagnose(t, api.Topology{}, s)[0]
	var found *api.Hypothesis
	for i, h := range d.Hypotheses {
		if h.RuleID == "K006-missing-module" {
			found = &d.Hypotheses[i]
		}
	}
	if found == nil || found.Confidence.Level != api.ConfidenceHigh || !strings.Contains(found.NextStep.Description, "./gradlew build") || strings.Contains(found.NextStep.Description, "npm install") {
		t.Fatalf("got %s", ruleIDs(d))
	}
}

// A JDBC "Connection to host:port refused" names its target, so a service that
// can't reach the database is linked to the database by port, and the database
// is diagnosed as the initiating failure.
func TestJdbcRefusalLinksServiceToDatabase(t *testing.T) {
	s := newStream()
	s.started(0, "database")
	s.line(100, "database", "FATAL:  database files are incompatible with server")
	s.crash(110, "database", 1)
	s.started(200, "api")
	for i := 0; i < 6; i++ {
		s.line(300+i*100, "api", "org.postgresql.util.PSQLException: Connection to localhost:5432 refused. Check that the hostname and port are correct and that the postmaster is accepting TCP/IP connections.")
	}
	s.line(1000, "api", "HikariPool-1 - Exception during pool initialization.")
	s.crash(1100, "api", 1)
	topo := api.Topology{Services: []api.ServiceTopology{{Name: "database", Ports: []int{5432}}, {Name: "api"}}} // no declared dependency
	d := diagnose(t, topo, s)[0]
	if !d.Incident.InitiatingKnown || d.Incident.InitiatingService != "database" {
		t.Fatalf("initiating = %q (known %v)\n%s", d.Incident.InitiatingService, d.Incident.InitiatingKnown, ruleIDs(d))
	}
	top := d.Hypotheses[0]
	if top.RuleID != "K002-dependency-down" || top.Confidence.Level != api.ConfidenceHigh || top.Title != "database failed first; api failed because of it" ||
		!strings.Contains(strings.Join(top.Confidence.Factors, " "), "api's connection errors target port 5432, which database owns") {
		t.Fatalf("top: %s\nfactors: %v", ruleIDs(d), top.Confidence.Factors)
	}
}

// Kestrel's wording for a taken port carries the port (the generic address-in-use
// shape would not), so the port-conflict diagnosis names it.
func TestDotnetPortConflictNamesThePort(t *testing.T) {
	s := newStream()
	s.started(0, "web")
	s.line(100, "web", "Unable to start Kestrel. System.IO.IOException: Failed to bind to address http://127.0.0.1:5000: address already in use.")
	s.crash(130, "web", 134)
	d := diagnose(t, api.Topology{Services: []api.ServiceTopology{{Name: "web"}}}, s)[0]
	top := d.Hypotheses[0]
	if top.RuleID != "K001-port-conflict" || !strings.Contains(top.Title, "port 5000 is already in use") || top.NextStep.Command != "lsof -nP -iTCP:5000 -sTCP:LISTEN" {
		t.Fatalf("top: %+v\nall: %s", top, ruleIDs(d))
	}
}

// A panic in a service that was healthy is a crash after a healthy start with a
// fatal cause, whatever the language prints.
func TestPanicsAfterAHealthyStartAreHighConfidence(t *testing.T) {
	for name, line := range map[string]string{
		"rust":   "thread 'main' panicked at src/main.rs:12:5:",
		"dotnet": "Unhandled exception. System.InvalidOperationException: Sequence contains no elements",
		"ruby":   "app.rb:3:in `<main>': undefined method `foo' for nil (NoMethodError)",
		"php":    "PHP Fatal error:  Uncaught Error: Call to undefined function foo() in /app/index.php:3",
		"jvm":    `Exception in thread "main" java.lang.IllegalStateException: boom`,
	} {
		s := newStream()
		s.started(0, "svc")
		s.ready(100, "svc")
		s.line(900, "svc", line)
		s.crash(920, "svc", 1)
		d := diagnose(t, api.Topology{}, s)[0]
		top := d.Hypotheses[0]
		if top.RuleID != "K003-crash-after-start" || top.Confidence.Level != api.ConfidenceHigh {
			t.Errorf("%s: %s", name, ruleIDs(d))
		}
	}
}

// The Rails PG gem words a refused connection without the psql parentheses; the
// port is still captured, so the service is linked to the database by port.
func TestRailsPostgresRefusalLinksByPort(t *testing.T) {
	s := newStream()
	s.started(0, "db")
	s.line(100, "db", "FATAL:  database files are incompatible with server")
	s.crash(110, "db", 1)
	s.started(200, "web")
	for i := 0; i < 5; i++ {
		s.line(300+i*100, "web", `PG::ConnectionBad: connection to server at "127.0.0.1", port 5432 failed: Connection refused`)
	}
	s.crash(900, "web", 1)
	topo := api.Topology{Services: []api.ServiceTopology{{Name: "db", Ports: []int{5432}}, {Name: "web"}}}
	d := diagnose(t, topo, s)[0]
	top := d.Hypotheses[0]
	if !d.Incident.InitiatingKnown || d.Incident.InitiatingService != "db" || top.RuleID != "K002-dependency-down" ||
		!strings.Contains(strings.Join(top.Confidence.Factors, " "), "web's connection errors target port 5432, which db owns") {
		t.Fatalf("initiating %q\n%s\nfactors: %v", d.Incident.InitiatingService, ruleIDs(d), top.Confidence.Factors)
	}
}

func TestMissingCodeAdviceMatchesTheRuntime(t *testing.T) {
	for line, want := range map[string]string{
		"Unhandled exception. System.IO.FileNotFoundException: Could not load file or assembly 'Dapper'": "dotnet restore",
		"You must install or update .NET to run this application.":                                       "dotnet --list-runtimes",
		"Could not find gem 'rails (~> 7.0)' in locally installed gems.":                                 "bundle install",
		"/app/app.rb:1:in `require': cannot load such file -- sinatra (LoadError)":                       "bundle install",
		"PHP Fatal error:  Uncaught Error: Failed opening required 'vendor/autoload.php'":                "composer install",
		"Error: Cannot find module 'express'":                                                            "npm install",
	} {
		s := newStream()
		s.started(0, "svc")
		s.line(100, "svc", line)
		s.crash(120, "svc", 1)
		var step string
		for _, h := range diagnose(t, api.Topology{}, s)[0].Hypotheses {
			if h.RuleID == "K006-missing-module" {
				step = h.NextStep.Description
			}
		}
		if !strings.Contains(step, want) {
			t.Errorf("%q: advice %q, want it to mention %q", line, step, want)
		}
	}
}

// Docker's "port is already allocated" names a host port that is often held by
// another container, so the next step lists containers before asking about processes.
func TestDockerPortAllocatedSuggestsDockerPs(t *testing.T) {
	s := newStream()
	s.started(0, "stack")
	s.line(100, "stack", "db-1  | ")
	s.line(200, "stack", "Error response from daemon: driver failed programming external connectivity on endpoint db (ab12cd): Bind for 0.0.0.0:5432 failed: port is already allocated")
	s.crash(250, "stack", 1)
	d := diagnose(t, api.Topology{Services: []api.ServiceTopology{{Name: "stack"}}}, s)[0]
	top := d.Hypotheses[0]
	if top.RuleID != "K001-port-conflict" || !strings.Contains(top.Title, "port 5432 is already in use") ||
		top.NextStep.Command != `docker ps --filter "publish=5432"` || !strings.Contains(top.Explanation, "Docker could not publish port 5432") ||
		!strings.Contains(top.NextStep.Description, "never stops containers") {
		t.Fatalf("top: %+v\nall: %s", top, ruleIDs(d))
	}
}

// A stack whose Docker daemon is down fails at startup with the daemon's message
// as its cause, and no dependency link is invented from a message with no target.
func TestDockerDaemonDownIsAStartupFailureWithACause(t *testing.T) {
	s := newStream()
	s.started(0, "stack")
	s.line(100, "stack", "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?")
	s.crash(150, "stack", 1)
	d := diagnose(t, api.Topology{Services: []api.ServiceTopology{{Name: "stack"}}}, s)[0]
	var k004 *api.Hypothesis
	for i, h := range d.Hypotheses {
		if h.RuleID == "K004-startup-failure" {
			k004 = &d.Hypotheses[i]
		}
		if h.RuleID == "K005-dependency-not-running" {
			t.Fatalf("a daemon message has no target, so K005 must stay silent: %s", ruleIDs(d))
		}
	}
	if k004 == nil || k004.Confidence.Level != api.ConfidenceHigh || !strings.Contains(k004.Title, "Cannot connect to the Docker daemon") {
		t.Fatalf("got %s", ruleIDs(d))
	}
}

func TestDependentAlreadyFailingIsContradiction(t *testing.T) {
	s := newStream()
	s.line(0, "api", "dial tcp 127.0.0.1:5432: connect: connection refused") // before the db failed
	s.crash(500, "database", 1)
	s.line(600, "api", "dial tcp 127.0.0.1:5432: connect: connection refused")
	d := diagnose(t, chain, s)[0]
	for _, h := range d.Hypotheses {
		if h.RuleID == "K002-dependency-down" {
			if len(h.Contradicting) == 0 || h.Confidence.Level == api.ConfidenceHigh {
				t.Fatalf("api failing before the database must contradict K002: %+v", h)
			}
			return
		}
	}
	t.Fatalf("K002 not proposed: %s", ruleIDs(d))
}

func TestNoLinkNoDependencyHypothesis(t *testing.T) {
	// Two unrelated services failing in sequence: K002 must not invent a link.
	s := newStream()
	s.crash(0, "a", 1)
	s.crash(300, "b", 1)
	d := diagnose(t, api.Topology{Services: []api.ServiceTopology{{Name: "a"}, {Name: "b"}}}, s)[0]
	for _, h := range d.Hypotheses {
		if h.RuleID == "K002-dependency-down" {
			t.Fatalf("K002 without a dependency edge or port evidence: %+v", h)
		}
	}
}

// evidenceless is a rule that misbehaves, to prove the engine enforces the invariant.
type evidenceless struct{}

func (evidenceless) ID() string { return "TEST-evidenceless" }
func (evidenceless) Evaluate(*rules.Context) []api.Hypothesis {
	return []api.Hypothesis{{RuleID: "TEST-evidenceless", Title: "a guess", Confidence: api.ConfidenceDetail{Level: api.ConfidenceHigh}}}
}

func TestEngineDropsHypothesesWithoutEvidence(t *testing.T) {
	s := newStream()
	s.crash(0, "a", 1)
	g := graph.Build(api.Topology{}, s.evs)
	in := correlation.Correlate(s.evs, g, 0)[0]
	d := DiagnoseWith(&rules.Context{Incident: in, Graph: g, Events: s.evs}, []rules.Rule{evidenceless{}})
	if len(d.Hypotheses) != 0 || d.Status != api.ClaimUnresolved || d.NextStep.Command != "kestrel timeline" {
		t.Fatalf("got %+v", d)
	}
}

func TestEveryRuleIsDocumented(t *testing.T) {
	doc := readDoc(t)
	for _, r := range rules.All() {
		if !strings.Contains(doc, "`"+r.ID()+"`") {
			t.Errorf("docs/diagnosis-rules.md does not document %s", r.ID())
		}
	}
}

// Found by running a real `node -e "require('express')"`: Node prints a
// location line before the error, and the generic startup-failure hypothesis
// ranked above the one that names the missing module and says to install it.
func TestMissingModuleOutranksGenericStartupFailure(t *testing.T) {
	s := newStream()
	s.started(0, "node")
	s.line(100, "node", "node:internal/modules/cjs/loader:1573")
	s.line(101, "node", "  throw err;")
	s.line(102, "node", "  ^")
	s.line(103, "node", "Error: Cannot find module 'express'")
	s.line(104, "node", "Require stack:")
	s.crash(120, "node", 1)
	d := diagnose(t, api.Topology{}, s)[0]
	top := d.Hypotheses[0]
	if top.RuleID != "K006-missing-module" || !strings.Contains(top.Title, "express") || !strings.Contains(top.NextStep.Description, "npm install") {
		t.Fatalf("top should be the missing module with an install step: %s\n%+v", ruleIDs(d), top)
	}
	if d.NextStep.Description != top.NextStep.Description {
		t.Errorf("the incident's next step should come from the top hypothesis: %q", d.NextStep.Description)
	}
	// The generic hypothesis is still there, and its cause is the real error line, not Node's location line.
	for _, h := range d.Hypotheses {
		if h.RuleID == "K004-startup-failure" {
			if !strings.Contains(h.Title, "Cannot find module 'express'") {
				t.Errorf("K004 picked the wrong line as the cause: %s", h.Title)
			}
			return
		}
	}
	t.Errorf("K004 missing: %s", ruleIDs(d))
}

// The generic penalty only breaks ties; it never beats higher confidence.
func TestGenericRuleStillLeadsWhenNothingMoreSpecificApplies(t *testing.T) {
	s := newStream()
	s.started(0, "api")
	s.line(100, "api", "fatal: could not frobnicate the widget")
	s.crash(120, "api", 1)
	d := diagnose(t, api.Topology{}, s)[0]
	if d.Hypotheses[0].RuleID != "K004-startup-failure" {
		t.Fatalf("got %s", ruleIDs(d))
	}
}

// When the port is held by another service of the same session, the diagnosis
// says which, cites its listening line, and does not claim an unknown process
// holds it.
func TestPortHeldByAnotherServiceInTheSession(t *testing.T) {
	s := newStream()
	s.started(0, "web")
	s.started(5, "admin")
	s.line(50, "web", "Server listening on port 3000")
	s.line(100, "admin", "Error: listen EADDRINUSE: address already in use :::3000")
	s.crash(120, "admin", 1)
	d := diagnose(t, api.Topology{}, s)[0]
	top := d.Hypotheses[0]
	if top.RuleID != "K001-port-conflict" || !strings.Contains(top.Title, "admin could not start: port 3000 is already in use by web") {
		t.Fatalf("top: %s\n%+v", ruleIDs(d), top)
	}
	if strings.Contains(top.Explanation, "not started by Kestrel") || !strings.Contains(top.Explanation, "another service in this session") ||
		!strings.Contains(top.NextStep.Description, "different port") {
		t.Errorf("explanation/next step: %q / %q", top.Explanation, top.NextStep.Description)
	}
	cited := false
	for _, e := range top.Supporting {
		cited = cited || (e.Service == "web" && strings.Contains(e.Summary, "3000"))
	}
	if !cited {
		t.Errorf("web's listening line should be cited: %+v", top.Supporting)
	}
	// And the plain case is unchanged: a port with no known owner is some other process.
	s2 := newStream()
	s2.started(0, "admin")
	s2.line(100, "admin", "Error: listen EADDRINUSE: address already in use :::3000")
	s2.crash(120, "admin", 1)
	if h := diagnose(t, api.Topology{}, s2)[0].Hypotheses[0]; !strings.Contains(h.Explanation, "not started by Kestrel") || strings.Contains(h.Title, " by ") {
		t.Errorf("unowned port: %+v", h)
	}
}

// Found by running a real `go run` with a compile error, `npm run nope` and a
// refused `curl`: none of their output matches a known pattern, and the
// diagnosis said "its output shows no error" while the reason sat right there.
func TestUnrecognizedOutputIsShownWhenAProcessDies(t *testing.T) {
	stderr := func(s *stream, ms int, svc, msg string) {
		s.line(ms, svc, msg)
		s.evs[len(s.evs)-1].Source = api.SourceStderr
	}
	s := newStream()
	s.started(0, "go")
	stderr(s, 100, "go", "# dog")
	stderr(s, 101, "go", "./main.go:2:20: declared and not used: x")
	stderr(s, 102, "go", "") // blank lines are skipped
	s.crash(120, "go", 1)
	d := diagnose(t, api.Topology{}, s)[0]
	top := d.Hypotheses[0]
	if top.RuleID != "K004-startup-failure" || top.Confidence.Level != api.ConfidenceMedium {
		t.Fatalf("top: %s", ruleIDs(d))
	}
	if !strings.Contains(top.Title, "its last output: ./main.go:2:20: declared and not used: x") {
		t.Errorf("title should quote the line that reads like the error, not the first one: %q", top.Title)
	}
	if !strings.Contains(top.Explanation, "matched no known error pattern") || !strings.Contains(top.Explanation, "declared and not used") {
		t.Errorf("explanation: %q", top.Explanation)
	}
	unrecognized := 0
	for _, e := range top.Supporting {
		if strings.Contains(e.Summary, "(unrecognized output)") {
			unrecognized++
		}
	}
	if unrecognized != 2 {
		t.Errorf("the last two non-empty lines should be cited, got %d: %+v", unrecognized, top.Supporting)
	}
	if got := strings.Join(top.Confidence.Factors, " | "); !strings.Contains(got, "last lines are shown") {
		t.Errorf("factors: %s", got)
	}

	// stdout is used when nothing came on stderr; with no output at all the old wording stays.
	s2 := newStream()
	s2.started(0, "api")
	s2.line(100, "api", "starting up")
	s2.evs[len(s2.evs)-1].Source = api.SourceStdout
	s2.crash(120, "api", 2)
	if h := diagnose(t, api.Topology{}, s2)[0].Hypotheses[0]; !strings.Contains(h.Title, "its last output: starting up") {
		t.Errorf("stdout fallback: %q", h.Title)
	}
	s3 := newStream()
	s3.started(0, "api")
	s3.crash(120, "api", 2)
	if h := diagnose(t, api.Topology{}, s3)[0].Hypotheses[0]; strings.Contains(h.Title, "last output") || !strings.Contains(h.Explanation, "doesn't say why") {
		t.Errorf("no output: %q / %q", h.Title, h.Explanation)
	}
	// A recognized error still wins and is unchanged.
	s4 := newStream()
	s4.started(0, "api")
	s4.line(100, "api", "Error: Cannot find module 'express'")
	s4.evs[len(s4.evs)-1].Source = api.SourceStderr
	s4.crash(120, "api", 1)
	for _, h := range diagnose(t, api.Topology{}, s4)[0].Hypotheses {
		if h.RuleID == "K004-startup-failure" && strings.Contains(h.Title, "last output") {
			t.Errorf("a recognized error line must be used as the cause: %q", h.Title)
		}
	}
}

// npm prints the reason first and advice after it, so the headline is the first
// error-like line of the last few, not the last line.
func TestUnrecognizedOutputPrefersTheHeadlineOverTrailingAdvice(t *testing.T) {
	s := newStream()
	s.started(0, "npm")
	for i, m := range []string{
		`npm error unexpected failure while resolving "nope"`, "npm error", "npm error To see a list of scripts, run:", "npm error   npm run",
		"npm error A complete log of this run can be found in: /home/u/.npm/_logs/2026-11-12.log",
	} {
		s.line(100+i, "npm", m)
		s.evs[len(s.evs)-1].Source = api.SourceStderr
	}
	s.crash(200, "npm", 1)
	top := diagnose(t, api.Topology{}, s)[0].Hypotheses[0]
	if !strings.Contains(top.Title, `its last output: npm error unexpected failure while resolving "nope"`) {
		t.Errorf("title: %q", top.Title)
	}
	// The headline and the last two lines are cited, not every line.
	n := 0
	for _, e := range top.Supporting {
		if strings.Contains(e.Summary, "(unrecognized output)") {
			n++
		}
	}
	if n != 3 {
		t.Errorf("cited %d lines, want 3: %+v", n, top.Supporting)
	}
}

// A process that is still running but never became ready has not said why by
// printing "starting"; only a process that died has last words worth quoting.
func TestStartupTimeoutDoesNotQuoteUnrelatedOutput(t *testing.T) {
	s := newStream()
	s.started(0, "api")
	s.line(50, "api", "api starting (pid 1)")
	s.evs[len(s.evs)-1].Source = api.SourceStdout
	s.timeout(10000, "api")
	for _, h := range diagnose(t, api.Topology{}, s)[0].Hypotheses {
		if strings.Contains(h.Title, "last output") || strings.Contains(fmt.Sprint(h.Supporting), "unrecognized output") {
			t.Errorf("a startup timeout must not quote unrelated output: %+v", h)
		}
	}
}

// A Python traceback's headline is the exception on its last line, not the
// word "Traceback".
func TestPythonTracebackIsTitledByItsException(t *testing.T) {
	for _, tc := range []struct{ name, last string }{
		{"keyerror", "KeyError: 'DATABASE_URL'"},
		{"sqlite", "sqlite3.OperationalError: unable to open database file"},
		{"syntax", "SyntaxError: invalid syntax"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStream()
			s.started(0, "app")
			s.line(100, "app", "Traceback (most recent call last):")
			s.line(101, "app", `  File "app.py", line 3, in <module>`)
			s.line(102, "app", tc.last)
			s.crash(120, "app", 1)
			top := diagnose(t, api.Topology{Services: []api.ServiceTopology{{Name: "app"}}}, s)[0].Hypotheses[0]
			if !strings.Contains(top.Title, tc.last[:strings.Index(tc.last, ":")]) || strings.Contains(top.Title, "Traceback") {
				t.Fatalf("title %q should quote %q", top.Title, tc.last)
			}
		})
	}
}

// uvicorn's and Flask's import failures are missing-module errors.
func TestUvicornAndFlaskImportErrorsAreMissingModules(t *testing.T) {
	for _, line := range []string{
		`ERROR:    Error loading ASGI app. Could not import module "nomod".`,
		"Error: Could not import 'nomod'.",
	} {
		s := newStream()
		s.started(0, "api")
		s.line(100, "api", line)
		s.crash(120, "api", 1)
		top := diagnose(t, api.Topology{Services: []api.ServiceTopology{{Name: "api"}}}, s)[0].Hypotheses[0]
		if top.RuleID != "K006-missing-module" {
			t.Errorf("%q -> %s %q", line, top.RuleID, top.Title)
		}
	}
}

// gunicorn's worker exit is not a Docker container exit.
func TestGunicornWorkerExitIsNotAContainerExit(t *testing.T) {
	c := events.Classify("[2026-12-21 16:51:14 +0530] [98898] [ERROR] Worker (pid:98898) exited with code 4")
	if c.PatternID == "P041-container-exited" {
		t.Fatal("matched the Docker pattern")
	}
	if c := events.Classify("api-1 exited with code 1"); c.PatternID != "P041-container-exited" {
		t.Fatalf("a real container exit must still match: %q", c.PatternID)
	}
}

var apiOnDb = api.Topology{Services: []api.ServiceTopology{
	{Name: "database", Ports: []int{5432}},
	{Name: "api", DependsOn: []string{"database"}},
}}

// api declares a dependency on database, but it crashed with the very same error
// as database and never tried to reach it. That is a shared cause, not
// propagation: K002 must not blame database for it.
func TestSameErrorInDependentIsNotBlamedOnTheDependency(t *testing.T) {
	s := newStream()
	s.started(0, "database")
	s.started(1, "api")
	s.line(100, "database", "Error: GetEnv.NoBoolean:  is not a boolean.")
	s.crash(110, "database", 1)
	s.line(200, "api", "Error: GetEnv.NoBoolean:  is not a boolean.")
	s.crash(210, "api", 1)
	d := diagnose(t, apiOnDb, s)[0]
	for _, h := range d.Hypotheses {
		if h.RuleID == "K002-dependency-down" {
			t.Fatalf("api's failure is the same error, not a consequence of database: %s", ruleIDs(d))
		}
	}
	if d.Incident.InitiatingKnown {
		t.Fatalf("both services failed on their own; no single initiating failure: %s", d.Incident.InitiatingNote)
	}
}

// A dependent that reports a missing module of its own is not a victim of its
// dependency either.
func TestMissingModuleInDependentIsItsOwnFailure(t *testing.T) {
	s := newStream()
	s.crash(100, "database", 1)
	s.line(200, "api", "ModuleNotFoundError: No module named 'flask'")
	s.crash(210, "api", 1)
	d := diagnose(t, apiOnDb, s)[0]
	for _, h := range d.Hypotheses {
		if h.RuleID == "K002-dependency-down" {
			t.Fatalf("a missing module is not caused by the database: %s", ruleIDs(d))
		}
	}
}

// The real thing still works: a dependent that is refused a connection to the
// database is its victim, and K003 does not also list that victim as a
// "crash after a healthy start" next to the root cause.
func TestDependentRefusedConnectionStillBlamesDependencyAndK003StaysQuiet(t *testing.T) {
	s := newStream()
	s.started(0, "database")
	s.ready(10, "database")
	s.started(11, "api")
	s.ready(20, "api")
	s.crash(100, "database", 1)
	s.line(200, "api", "dial tcp 127.0.0.1:5432: connect: connection refused")
	s.crash(210, "api", 1)
	d := diagnose(t, apiOnDb, s)[0]
	if d.Hypotheses[0].RuleID != "K002-dependency-down" || d.Hypotheses[0].Services[0] != "database" {
		t.Fatalf("top: %s", ruleIDs(d))
	}
	for _, h := range d.Hypotheses {
		if h.RuleID == "K003-crash-after-start" && h.Services[0] == "api" {
			t.Fatalf("K003 competes for the downstream symptom: %s", ruleIDs(d))
		}
	}
}

// Found by dogfooding: a mistyped script made `npm run devv` print "Missing
// script" and then "Did you mean this?"; the headline quoted the advice. The
// reason is recognized now (P047), so it is the cause, with high confidence.
func TestMissingNpmScriptIsTheCause(t *testing.T) {
	s := newStream()
	s.started(0, "typo")
	for i, m := range []string{`npm error Missing script: "devv"`, "npm error", "npm error Did you mean this?", `npm error   npm run dev # run the "dev" package script`} {
		s.line(100+i, "typo", m)
		s.evs[len(s.evs)-1].Source = api.SourceStderr
	}
	s.crash(200, "typo", 1)
	top := diagnose(t, api.Topology{}, s)[0].Hypotheses[0]
	if !strings.Contains(top.Title, `Missing script: "devv"`) || strings.Contains(top.Title, "Did you mean") || top.Confidence.Level != api.ConfidenceHigh {
		t.Errorf("title %q, confidence %+v", top.Title, top.Confidence)
	}
}
