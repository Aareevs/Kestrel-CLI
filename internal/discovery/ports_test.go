package discovery

import (
	"strings"
	"testing"

	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

func cand(name, tech string, port int) api.ServiceCandidate {
	c := api.ServiceCandidate{Name: name, Technology: tech}
	if port > 0 {
		c.Port = &api.PortGuess{Value: port}
	}
	return c
}

func TestPortClashWarnings(t *testing.T) {
	got := portClashWarnings([]api.ServiceCandidate{
		cand("customer-app", "node", 8081),
		cand("technician-app", "node", 8081),
		cand("web", "node", 3000),
		cand("a", "node", 3000), cand("b", "node", 3000),
		cand("dockerfile", "docker", 3000), // in-container port: not a clash
		cand("noport", "node", 0),
	})
	want := []string{
		"web, a and b all use port 3000, so they can't run together; give all but one a different port",
		"customer-app and technician-app both use port 8081, so they can't run together; give one a different port",
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestNoWarningWhenPortsDiffer(t *testing.T) {
	if got := portClashWarnings([]api.ServiceCandidate{cand("a", "node", 3000), cand("b", "node", 3001)}); len(got) != 0 {
		t.Fatalf("unexpected: %q", got)
	}
	if strings.Contains(strings.Join(portClashWarnings(nil), ""), "port") {
		t.Fatal("nil input produced a warning")
	}
}
