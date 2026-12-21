package rules

import (
	"testing"

	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

// gunicorn prints the real reason ("Failed to find attribute") and only later a
// generic "[ERROR] Reason: App failed to load." The line a known pattern
// recognized is the cause, even though a generic error line comes after it.
func TestCausePrefersARecognizedLineOverALaterGenericError(t *testing.T) {
	line := func(msg string, sev api.Severity, pattern string) api.Event {
		return api.Event{Type: api.EventLogLine, Severity: sev, Message: msg, Attrs: api.Attrs{PatternID: pattern}}
	}
	got, ok := cause([]api.Event{
		line("Failed to find attribute 'app' in 'main'.", api.SeverityError, "P046-gunicorn-app-load"),
		line("[ERROR] Shutting down: Master", api.SeverityError, ""),
		line("[ERROR] Reason: App failed to load.", api.SeverityError, ""),
	})
	if !ok || got.Attrs.PatternID != "P046-gunicorn-app-load" {
		t.Fatalf("cause = %+v", got)
	}
	// With no recognized line, the last error still wins, as before.
	got, ok = cause([]api.Event{
		line("first", api.SeverityError, ""),
		line("second", api.SeverityError, ""),
	})
	if !ok || got.Message != "second" {
		t.Fatalf("cause = %+v", got)
	}
}
