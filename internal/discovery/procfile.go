package discovery

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

// A Procfile (Heroku, Foreman, Honcho, Overmind) is the project's own list of
// what to run: one "type: command" per line. Because the project declared it,
// its commands are taken as written, with high confidence. Nothing is run.
func init() { registerAnalyzer("procfile", 110, (*scanner).analyzeProcfile) }

var (
	procLineRe = regexp.MustCompile(`^([A-Za-z0-9_-]+):\s*(\S.*)$`)
	// An explicit port: --port 8000, --port=8000, -p 8000, -b 0.0.0.0:8000, --bind :8000.
	procPortRe = regexp.MustCompile(`(?:--port[ =]+|\s-p[ =]*|(?:\s-b|--bind)[ =]+\S*:)(\d{2,5})\b`)
	procEnvRe  = regexp.MustCompile(`\$\{?PORT\b`)
)

func (s *scanner) analyzeProcfile(dir string) []*candidate {
	file := joinRel(dir, "Procfile")
	raw, ok := s.readSeen(file)
	if !ok {
		return nil
	}
	var out []*candidate
	for i, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := procLineRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		typ, cmd := m[1], strings.TrimSpace(m[2])
		if typ == "release" || typ == "postdeploy" { // deploy hooks, not services
			continue
		}
		name := cleanName(typ)
		if dir != "." {
			name = cleanName(s.dirName(dir) + "-" + typ)
		}
		src := api.Source{File: file, Line: i + 1, Note: "Procfile " + typ + " process"}
		c := newCandidate(dir, name, "procfile", originProcfile)
		c.procType = typ
		c.addSource(api.Source{File: file})
		c.setCommand(cmd, api.ConfidenceHigh, src)
		c.httpish = typ == "web"
		if pm := procPortRe.FindStringSubmatch(" " + cmd); pm != nil {
			if p, err := strconv.Atoi(pm[1]); err == nil {
				c.offerPort(p, api.ConfidenceHigh, src)
			}
		} else if typ == "web" {
			switch {
			case strings.Contains(cmd, "gunicorn") || strings.Contains(cmd, "uvicorn"):
				c.offerPort(8000, api.ConfidenceLow, api.Source{File: file, Line: i + 1, Note: "gunicorn/uvicorn default port"})
			case strings.Contains(cmd, "flask run"):
				c.offerPort(5000, api.ConfidenceLow, api.Source{File: file, Line: i + 1, Note: "flask run default port"})
			}
		}
		if procEnvRe.MatchString(cmd) {
			s.warnf("%s reads $PORT (%s:%d); set PORT under env: in kestrel.yaml, or the command starts without a port", name, file, i+1)
		}
		out = append(out, c)
	}
	return out
}

// mergeProcfile folds a Procfile "web" process into the native candidate that
// lives in the same directory, as mergeCompose does for compose: the Procfile
// declares how the project runs it, so its command is primary and the native
// guess becomes an alternative. Other process types (worker, clock, ...) are
// separate services and stay.
func mergeProcfile(cands []*candidate) []*candidate {
	drop := map[*candidate]bool{}
	for _, pc := range cands {
		if pc.origin != originProcfile || pc.procType != "web" {
			continue
		}
		var natives []*candidate
		for _, n := range cands {
			if n.origin == originNative && n.dir == pc.dir && n.Command != nil {
				natives = append(natives, n)
			}
		}
		if len(natives) != 1 {
			continue
		}
		n := natives[0]
		n.Alternatives = append(n.Alternatives, *n.Command)
		n.Command = pc.Command
		if pc.Port != nil && (n.Port == nil || pc.Port.Confidence.Rank() >= n.Port.Confidence.Rank()) {
			n.Port = pc.Port
		}
		n.Sources = append(pc.Sources, n.Sources...)
		drop[pc] = true
	}
	out := cands[:0]
	for _, c := range cands {
		if !drop[c] {
			out = append(out, c)
		}
	}
	return out
}
