package discovery

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

// portClashWarnings reports candidates that would listen on the same port. Two
// dev servers on one default port (two Expo apps on 8081, three services on
// 3000) can't run together, and the second one's readiness probe would be
// answered by the first. Dockerfile-only candidates are skipped: their port is
// inside a container.
func portClashWarnings(cands []api.ServiceCandidate) []string {
	byPort := map[int][]string{}
	for _, c := range cands {
		if c.Port == nil || c.Port.Value <= 0 || c.Technology == "docker" {
			continue
		}
		byPort[c.Port.Value] = append(byPort[c.Port.Value], c.Name)
	}
	var ports []int
	for p, names := range byPort {
		if len(names) > 1 {
			ports = append(ports, p)
		}
	}
	sort.Ints(ports)
	var out []string
	for _, p := range ports {
		names := byPort[p]
		if len(names) == 2 {
			out = append(out, fmt.Sprintf("%s both use port %d, so they can't run together; give one a different port", joinNames(names), p))
		} else {
			out = append(out, fmt.Sprintf("%s all use port %d, so they can't run together; give all but one a different port", joinNames(names), p))
		}
	}
	return out
}

func joinNames(names []string) string {
	switch len(names) {
	case 2:
		return names[0] + " and " + names[1]
	default:
		return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
	}
}
