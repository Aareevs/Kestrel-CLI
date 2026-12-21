package collectors

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Aareevs/Kestrel-CLI/internal/events"
	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

func TestReadLines(t *testing.T) {
	long := strings.Repeat("x", 100)
	in := "first\r\n" +
		"\x1b[32mgreen\x1b[0m text\n" +
		"progress 10%\rprogress 50%\rprogress 100%\n" +
		long + "\n" +
		"bad \xff utf8\n" +
		"bell\x07 and \x1bZ stray escape\x08\n" +
		"no newline at end"
	type got struct {
		line  string
		trunc int
	}
	var lines []got
	if err := ReadLines(strings.NewReader(in), 64, func(l string, n int) { lines = append(lines, got{l, n}) }); err != nil {
		t.Fatal(err)
	}
	want := []got{
		{"first", 0},
		{"green text", 0},
		{"progress 100%", 0},
		{strings.Repeat("x", 64), 36},
		{"bad � utf8", 0},
		{"bell and Z stray escape", 0},
		{"no newline at end", 0},
	}
	if len(lines) != len(want) {
		t.Fatalf("got %d lines: %+v", len(lines), lines)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d = %q (%d), want %q (%d)", i, lines[i].line, lines[i].trunc, want[i].line, want[i].trunc)
		}
	}
}

func TestReadLinesHugeLineWithoutNewline(t *testing.T) {
	var lines []string
	var trunc int
	err := ReadLines(strings.NewReader(strings.Repeat("y", 10000)), 64, func(l string, n int) {
		lines = append(lines, l)
		trunc += n
	})
	if err != nil || len(lines) != 1 || len(lines[0]) != 64 || trunc != 10000-64 {
		t.Fatalf("err=%v lines=%d len=%d trunc=%d", err, len(lines), len(lines[0]), trunc)
	}
}

func ev(seq uint64, sev api.Severity, typ api.EventType) api.Event {
	return api.Event{Seq: seq, Severity: sev, Type: typ, Message: fmt.Sprint(seq)}
}

// seqStamper numbers events in insertion order, like the real Stamper.
func seqStamper() func(*api.Event) {
	var n uint64
	return func(e *api.Event) { n++; e.Seq = n }
}

// drain pops everything, returning messages of real events and the total
// drops reported by overload markers.
func drain(b *Buffer) (msgs []string, dropped int) {
	for {
		e, ok := b.Pop()
		if !ok {
			return
		}
		if e.Type == api.EventCollectorOverload {
			dropped += e.Attrs.Dropped
			msgs = append(msgs, fmt.Sprintf("overload(%d)", e.Attrs.Dropped))
			continue
		}
		msgs = append(msgs, e.Message)
	}
}

func TestBufferDropsOldestInfoFirst(t *testing.T) {
	b := NewBuffer(3, 1<<20, seqStamper(), nil)
	b.Push(ev(1, api.SeverityInfo, api.EventLogLine))
	b.Push(ev(2, api.SeverityError, api.EventLogLine))
	b.Push(ev(3, api.SeverityInfo, api.EventLogLine))
	b.Push(ev(4, api.SeverityInfo, api.EventLogLine))  // evicts 1
	b.Push(ev(5, api.SeverityDebug, api.EventLogLine)) // evicts 3
	b.Close()
	// The overload marker sits where the first drop happened (before 4).
	msgs, dropped := drain(b)
	if fmt.Sprint(msgs) != "[2 overload(2) 4 5]" || dropped != 2 {
		t.Fatalf("got %v, dropped %d", msgs, dropped)
	}
}

func TestBufferNeverDropsProtected(t *testing.T) {
	b := NewBuffer(2, 1<<20, seqStamper(), nil)
	b.Push(ev(1, api.SeverityError, api.EventLogLine))
	b.Push(ev(2, api.SeverityInfo, api.EventProcessExited)) // lifecycle: protected despite info
	// Full of protected events: an info line is dropped itself...
	b.Push(ev(3, api.SeverityInfo, api.EventLogLine))
	// ...and a protected event blocks until a consumer makes room.
	pushed := make(chan struct{})
	go func() {
		b.Push(ev(4, api.SeverityFatal, api.EventLogLine))
		close(pushed)
	}()
	select {
	case <-pushed:
		t.Fatal("protected push should block while the buffer is full of protected events")
	case <-time.After(50 * time.Millisecond):
	}
	if e, _ := b.Pop(); e.Message != "1" {
		t.Fatalf("first pop = %q", e.Message)
	}
	<-pushed
	b.Close()
	msgs, dropped := drain(b)
	if fmt.Sprint(msgs) != "[2 overload(1) 4]" || dropped != 1 {
		t.Fatalf("remaining %v, dropped %d", msgs, dropped)
	}
}

func TestBufferCloseUnblocksProducer(t *testing.T) {
	b := NewBuffer(1, 1<<20, nil, nil)
	b.Push(ev(1, api.SeverityError, api.EventLogLine))
	errc := make(chan error)
	go func() { errc <- b.Push(ev(2, api.SeverityError, api.EventLogLine)) }()
	time.Sleep(20 * time.Millisecond)
	b.Close()
	if err := <-errc; err != ErrClosed {
		t.Fatalf("got %v", err)
	}
}

func TestBufferByteBound(t *testing.T) {
	b := NewBuffer(1000, 2000, seqStamper(), nil)
	big := strings.Repeat("z", 900)
	for i := 1; i <= 10; i++ {
		e := ev(uint64(i), api.SeverityInfo, api.EventLogLine)
		e.Message = big
		b.Push(e)
	}
	n, bytes, dropped := b.Stats()
	if bytes > 2000 || n != 1 || dropped != 9 {
		t.Fatalf("events=%d bytes=%d dropped=%d", n, bytes, dropped)
	}
}

// collect runs a collector and returns everything its sink received.
type recorder struct {
	mu   sync.Mutex
	evs  []api.Event
	gate chan struct{} // if set, Emit blocks until it is closed
}

func (r *recorder) Emit(e api.Event) {
	if r.gate != nil {
		<-r.gate
	}
	r.mu.Lock()
	r.evs = append(r.evs, e)
	r.mu.Unlock()
}

func newTestCollector(rec *recorder, o Options) (*Collector, *events.Stamper) {
	st := events.NewStamper(nil)
	c := New(st, rec, o)
	go c.Run()
	return c, st
}

func TestCollectorClassifiesRedactsAndOrders(t *testing.T) {
	rec := &recorder{}
	c, st := newTestCollector(rec, Options{})
	input := strings.Join([]string{
		"starting api",
		"connecting to postgres://app:hunter2@localhost:5432/orders",
		"dial tcp 127.0.0.1:5432: connect: connection refused",
		"Listening on :8080",
	}, "\n") + "\n"
	if err := c.ReadStream("api", 42, api.SourceStderr, strings.NewReader(input)); err != nil {
		t.Fatal(err)
	}
	c.Close()
	c.Wait()
	if len(rec.evs) != 4 {
		t.Fatalf("got %d events", len(rec.evs))
	}
	for i, e := range rec.evs {
		if e.Seq != uint64(i+1) || e.SessionID != st.SessionID || e.ServiceID != "api" || e.PID != 42 || e.Source != api.SourceStderr || len(e.ID) != 26 {
			t.Errorf("event %d identity: %+v", i, e)
		}
	}
	if strings.Contains(rec.evs[1].Message, "hunter2") {
		t.Errorf("secret not redacted: %q", rec.evs[1].Message)
	}
	if e := rec.evs[2]; e.Type != api.EventDependencyConnFailed || e.Attrs.Port != 5432 || e.Attrs.PatternID != "P006-connection-refused" {
		t.Errorf("classification: %+v", e)
	}
	if e := rec.evs[3]; e.Attrs.Port != 8080 || e.Attrs.PatternID != "L001-listening" {
		t.Errorf("listen detection: %+v", e)
	}
}

func TestCollectorFoldsRepeats(t *testing.T) {
	rec := &recorder{}
	c, _ := newTestCollector(rec, Options{RepeatWindow: time.Minute, RepeatIdle: time.Hour})
	var b strings.Builder
	b.WriteString("boot\n")
	for i := 1; i <= 14; i++ {
		fmt.Fprintf(&b, "retry %d: dial tcp 127.0.0.1:5432: connect: connection refused\n", i)
	}
	b.WriteString("giving up\n")
	c.ReadStream("api", 1, api.SourceStdout, strings.NewReader(b.String()))
	c.Close()
	c.Wait()
	var msgs []string
	for _, e := range rec.evs {
		msgs = append(msgs, fmt.Sprintf("%s ×%d", e.Message, e.Attrs.Repeats))
	}
	want := []string{
		"boot ×0",
		"retry 1: dial tcp 127.0.0.1:5432: connect: connection refused ×0",
		// The run folds "retry 2…14" into the first line; its summary shows where it ended.
		"retry 14: dial tcp 127.0.0.1:5432: connect: connection refused ×13",
		"giving up ×0",
	}
	if strings.Join(msgs, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got:\n%s", strings.Join(msgs, "\n"))
	}
	if rec.evs[2].Type != api.EventDependencyConnFailed || rec.evs[2].Severity != api.SeverityError {
		t.Fatalf("repeat summary must keep type/severity: %+v", rec.evs[2])
	}
	// Ground truth: 14 retry lines went in; the events must account for exactly 14.
	retries := 0
	for _, e := range rec.evs {
		if strings.HasPrefix(e.Message, "retry ") {
			retries += e.Lines()
		}
	}
	if retries != 14 {
		t.Fatalf("events account for %d retry lines, want 14", retries)
	}
}

func TestCollectorFlushesIdleRepeats(t *testing.T) {
	rec := &recorder{}
	c, _ := newTestCollector(rec, Options{RepeatIdle: 40 * time.Millisecond})
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() { c.ReadStream("x", 1, api.SourceStdout, pr); close(done) }()
	for i := 0; i < 5; i++ {
		fmt.Fprintln(pw, "same line")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		rec.mu.Lock()
		n := len(rec.evs)
		rec.mu.Unlock()
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("summary not flushed while stream idle; got %d events", n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	pw.Close()
	<-done
	c.Close()
	c.Wait()
	if rec.evs[1].Attrs.Repeats != 4 {
		t.Fatalf("repeats = %d", rec.evs[1].Attrs.Repeats)
	}
}

// TestCollectorFloodWithSlowSink is the backpressure contract: a sink that
// can't keep up causes info lines to be dropped and reported, while every
// error line still arrives, in order. The sink is held shut until all input
// has been read, so the buffer is guaranteed to overflow.
func TestCollectorFloodWithSlowSink(t *testing.T) {
	rec := &recorder{gate: make(chan struct{})}
	c, _ := newTestCollector(rec, Options{MaxEvents: 300, MaxBytes: 1 << 20})
	var wg sync.WaitGroup
	const perStream, errEvery = 5000, 100
	for _, name := range []string{"a", "b", "c"} {
		pr, pw := io.Pipe()
		wg.Add(2)
		go func() { defer wg.Done(); c.ReadStream(name, 1, api.SourceStdout, pr) }()
		go func() {
			defer wg.Done()
			for i := 0; i < perStream; i++ {
				if i%errEvery == 0 {
					fmt.Fprintf(pw, "ERROR failure number %d in %s\n", i, name)
				} else {
					// Rotate words so consecutive lines differ and are not folded as repeats.
					fmt.Fprintf(pw, "info %s line %d\n", []string{"alpha", "beta", "gamma", "delta"}[i%4], i)
				}
			}
			pw.Close()
		}()
	}
	wg.Wait()
	close(rec.gate)
	c.Close()
	c.Wait()

	errors, overload, dropped := 0, 0, 0
	var last uint64
	for _, e := range rec.evs {
		if e.Severity == api.SeverityError {
			errors++
		}
		if e.Type == api.EventCollectorOverload {
			overload++
			dropped += e.Attrs.Dropped
		} else if e.Seq <= last {
			t.Fatalf("out of order: %d after %d", e.Seq, last)
		} else {
			last = e.Seq
		}
	}
	if want := 3 * perStream / errEvery; errors != want {
		t.Fatalf("error lines delivered = %d, want all %d", errors, want)
	}
	if overload == 0 || dropped == 0 {
		t.Fatalf("expected drops to be reported (overload events=%d, dropped=%d)", overload, dropped)
	}
	_, _, total := c.Stats()
	if total != dropped {
		t.Fatalf("reported drops %d != counted drops %d", dropped, total)
	}
	t.Logf("delivered %d events, dropped %d info lines in %d overload reports", len(rec.evs)-overload, dropped, overload)
}

// Events that don't come from an output stream (supervisor messages such as
// "started (pid N): <command>") are stripped of terminal control sequences
// too, and redacted.
func TestEmitCleansAndRedacts(t *testing.T) {
	var got []api.Event
	c := New(events.NewStamper(nil), SinkFunc(func(e api.Event) { got = append(got, e) }), Options{})
	go c.Run()
	c.Emit(api.Event{ServiceID: "api", Type: api.EventProcessStarted,
		Message: "started (pid 1): run --say '\x1b]0;pwned\x07\x1b[2Jhi\x07' token=sup3rs3cret"})
	c.Close()
	c.Wait()
	if len(got) != 1 {
		t.Fatalf("%d events", len(got))
	}
	m := got[0].Message
	if strings.ContainsAny(m, "\x1b\x07") || !strings.Contains(m, "--say 'hi'") || strings.Contains(m, "sup3rs3cret") {
		t.Fatalf("%q", m)
	}
}

// A project's own patterns classify its output; lines the built-ins know are
// unaffected.
func TestCollectorUsesTheProjectsPatternLibrary(t *testing.T) {
	lib, err := events.DefaultLibrary().With(events.Pattern{
		ID: "U001-shard", Description: "a shard is down", Type: api.EventDependencyConnFailed, Severity: api.SeverityError,
		Re:    regexp.MustCompile(`shard (?P<target>\S+) unreachable`),
		Match: []string{"shard db-7:5432 unreachable"}, NoMatch: []string{"shard db-7:5432 ok"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []api.Event
	c := New(events.NewStamper(nil), SinkFunc(func(e api.Event) { mu.Lock(); got = append(got, e); mu.Unlock() }), Options{Patterns: lib})
	go c.Run()
	if err := c.ReadStream("api", 1, api.SourceStdout, strings.NewReader("shard db-7:5432 unreachable\npanic: boom\nplain line\n")); err != nil {
		t.Fatal(err)
	}
	c.Close()
	c.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 3 {
		t.Fatalf("%d events", len(got))
	}
	if e := got[0]; e.Attrs.PatternID != "U001-shard" || e.Type != api.EventDependencyConnFailed || e.Attrs.Target != "db-7:5432" || e.Attrs.Port != 5432 {
		t.Fatalf("custom pattern: %+v", e)
	}
	if got[1].Attrs.PatternID != "P009-go-panic" || got[2].Attrs.PatternID != "" {
		t.Fatalf("built-ins: %+v %+v", got[1], got[2])
	}
}

// A steadily repeating error reports in as it goes (every RepeatFlush), instead
// of staying silent until the run ends: a short verification window must be
// able to see that it is still happening.
func TestCollectorSummarizesLongRepeatsPeriodically(t *testing.T) {
	t0 := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	var tick int64
	clock := func() time.Time { return t0.Add(time.Duration(atomic.AddInt64(&tick, 1)-1) * 500 * time.Millisecond) }
	rec := &recorder{}
	c := New(events.NewStamper(clock), rec, Options{RepeatWindow: time.Minute, RepeatIdle: time.Hour, RepeatFlush: 2 * time.Second})
	go c.Run()
	var b strings.Builder
	for i := 0; i < 13; i++ { // one line every 500ms for 6s
		b.WriteString("upstream error: connect ECONNREFUSED 127.0.0.1:5432\n")
	}
	c.ReadStream("api", 1, api.SourceStderr, strings.NewReader(b.String()))
	c.Close()
	c.Wait()

	var got []string
	total := 0
	for _, e := range rec.evs {
		got = append(got, fmt.Sprintf("+%s ×%d over %dms", e.Time.Sub(t0), e.Attrs.Repeats, e.Attrs.DurationMS))
		total += e.Lines()
	}
	// (the stamper reads the clock once for the session ID, so the first line is at +500ms)
	want := []string{"+500ms ×0 over 0ms", "+2.5s ×4 over 2000ms", "+4.5s ×4 over 2000ms", "+6.5s ×4 over 2000ms"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if total != 13 {
		t.Fatalf("events account for %d lines, want 13", total)
	}
	// The summaries keep the type and severity, so they count as anomalies.
	for _, e := range rec.evs {
		if e.Type != api.EventDependencyConnFailed || e.Severity != api.SeverityError {
			t.Fatalf("type/severity lost: %+v", e)
		}
	}
}

// Enrich runs only for a port bind failure that names a port, and what it adds
// reaches the sink; ordinary lines are untouched.
func TestEnrichRunsOnlyForPortBindFailures(t *testing.T) {
	var mu sync.Mutex
	var got []api.Event
	var calls int
	c := New(events.NewStamper(nil), SinkFunc(func(e api.Event) { mu.Lock(); got = append(got, e); mu.Unlock() }), Options{
		Enrich: func(ev *api.Event) { calls++; ev.Attrs.HolderPID, ev.Attrs.HolderName = 4242, "node" },
	})
	go c.Run()
	in := "listening on 3000\nError: listen EADDRINUSE: address already in use 127.0.0.1:5173\n"
	if err := c.ReadStream("api", 1, api.SourceStdout, strings.NewReader(in)); err != nil {
		t.Fatal(err)
	}
	c.Close()
	c.Wait()
	if calls != 1 {
		t.Fatalf("Enrich ran %d times, want 1", calls)
	}
	var bind *api.Event
	for i := range got {
		if got[i].Type == api.EventPortBindFailed {
			bind = &got[i]
		} else if got[i].Attrs.HolderPID != 0 {
			t.Fatalf("an ordinary line was enriched: %+v", got[i])
		}
	}
	if bind == nil || bind.Attrs.HolderPID != 4242 || bind.Attrs.HolderName != "node" {
		t.Fatalf("bind failure not enriched: %+v", bind)
	}
}

// Lines that differ only in digits fold into one run (that is the point: a
// retry counter must not flood the log), but the summary has to show where the
// run got to, not repeat the first line's numbers.
func TestRepeatSummaryShowsTheLastLineOfTheRun(t *testing.T) {
	rec := &recorder{}
	c := New(events.NewStamper(nil), rec, Options{RepeatWindow: time.Minute, RepeatIdle: time.Hour, RepeatFlush: time.Hour})
	go c.Run()
	in := "progress step 0\nprogress step 1\nprogress step 2\nprogress step 3\nprogress step 4\n"
	c.ReadStream("worker", 1, api.SourceStdout, strings.NewReader(in))
	c.Close()
	c.Wait()
	if len(rec.evs) != 2 {
		t.Fatalf("want first line + one summary, got %d events", len(rec.evs))
	}
	first, sum := rec.evs[0], rec.evs[1]
	if first.Message != "progress step 0" {
		t.Errorf("first line changed: %q", first.Message)
	}
	if sum.Attrs.Repeats != 4 || sum.Message != "progress step 4" {
		t.Errorf("summary = ×%d %q, want ×4 \"progress step 4\"", sum.Attrs.Repeats, sum.Message)
	}
	if sum.Fingerprint != first.Fingerprint {
		t.Errorf("a summary must keep the run's fingerprint")
	}
}

// Truly identical lines are unaffected.
func TestRepeatSummaryOfIdenticalLinesKeepsTheText(t *testing.T) {
	rec := &recorder{}
	c := New(events.NewStamper(nil), rec, Options{RepeatWindow: time.Minute, RepeatIdle: time.Hour, RepeatFlush: time.Hour})
	go c.Run()
	c.ReadStream("api", 1, api.SourceStderr, strings.NewReader("dial tcp 127.0.0.1:5432: connection refused\n"+
		"dial tcp 127.0.0.1:5432: connection refused\ndial tcp 127.0.0.1:5432: connection refused\n"))
	c.Close()
	c.Wait()
	if len(rec.evs) != 2 || rec.evs[1].Message != "dial tcp 127.0.0.1:5432: connection refused" || rec.evs[1].Attrs.Repeats != 2 {
		t.Fatalf("%+v", rec.evs)
	}
}

// A run of blank lines is folded like anything else, but it must not produce a
// "↻ ×1 more over 0s: " summary with no text.
func TestBlankLinesDoNotProduceEmptySummaries(t *testing.T) {
	rec := &recorder{}
	c := New(events.NewStamper(nil), rec, Options{RepeatWindow: time.Minute, RepeatIdle: time.Hour, RepeatFlush: time.Hour})
	go c.Run()
	c.ReadStream("api", 1, api.SourceStderr, strings.NewReader("psycopg2 failed\n\n\nnext\n"))
	c.Close()
	c.Wait()
	for _, e := range rec.evs {
		if e.Attrs.Repeats > 0 && strings.TrimSpace(e.Message) == "" {
			t.Fatalf("empty repeat summary: %+v", e)
		}
	}
}
