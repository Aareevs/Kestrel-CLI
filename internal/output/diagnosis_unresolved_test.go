package output

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

// "No rule matched" used to hide the line that opened the incident; the user had
// to run `timeline` to learn what happened.
func TestUnresolvedDiagnosisShowsWhatWasSeen(t *testing.T) {
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	r := &api.DiagnosisReport{
		SchemaVersion: 1,
		Session:       api.SessionSummary{ID: "01MTESTSESSION"},
		Incidents: []api.IncidentDiagnosis{{
			Incident: api.Incident{Number: 1, Services: []string{"worker"}, CorrelationStrength: "strong", Timeline: []api.TimelineEntry{
				{EventID: "E1", Time: t0, Service: "worker", Role: api.RoleFirstAnomaly, Message: "ERROR failed to process job 42", Count: 1},
				{EventID: "E2", Time: t0, Service: "worker", Role: api.RoleSymptom, Message: "should not be listed", Count: 1},
			}},
			Hypotheses: []api.Hypothesis{},
			Status:     api.ClaimUnresolved,
		}},
	}
	var b bytes.Buffer
	Diagnosis(&b, r, TextOptions{Style: NewStyle(false)})
	out := b.String()
	if !strings.Contains(out, "no rule matched this incident") || !strings.Contains(out, "What was seen") ||
		!strings.Contains(out, "worker: ERROR failed to process job 42") {
		t.Fatalf("the triggering line is missing:\n%s", out)
	}
	if strings.Contains(out, "should not be listed") {
		t.Fatalf("only first anomalies and key events belong here:\n%s", out)
	}
}

// Evidence that already starts with its service is not prefixed a second time.
func TestVerificationEvidenceIsNotPrefixedTwice(t *testing.T) {
	var b bytes.Buffer
	evidenceBlock(&b, "Before: what was failing", []api.Evidence{
		{EventID: "E1", Service: "api", Summary: "api: connection refused"},
		{EventID: "E2", Service: "db", Summary: "crashed (exit code 1)"},
	}, "✗", TextOptions{Style: NewStyle(false)})
	out := b.String()
	if strings.Contains(out, "api: api:") {
		t.Fatalf("doubled prefix:\n%s", out)
	}
	if !strings.Contains(out, "db: crashed (exit code 1)") {
		t.Fatalf("a summary without the prefix should get it:\n%s", out)
	}
}
