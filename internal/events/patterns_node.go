package events

import (
	"regexp"

	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

// Node package managers. A mistyped script name or a missing package.json is
// the commonest way `npm run dev` stops at once, and the lines that say why
// ("Missing script") were not recognized, so diagnosis quoted the advice that
// follows them ("Did you mean this?") instead.
func init() {
	for _, p := range []Pattern{
		{
			ID:          "P047-package-script-missing",
			Description: "npm, pnpm or yarn was asked to run a script that package.json does not define",
			Type:        api.EventLogLine,
			Severity:    api.SeverityError,
			Re:          regexp.MustCompile(`(?i)(?:^npm (?:error|ERR!) missing script\b|ERR_PNPM_NO_SCRIPT|^error Command "[^"]+" not found)`),
			Match: []string{
				`npm error Missing script: "devv"`,
				`npm ERR! missing script: dev`,
				` ERR_PNPM_NO_SCRIPT  Missing script: dev`,
				`error Command "devv" not found.`,
			},
			NoMatch: []string{
				"npm error Did you mean this?",
				`npm error   npm run dev # run the "dev" package script`,
				"> vite --port 5173",
			},
			Priority: 1603,
		},
		{
			ID:          "P048-package-json-missing",
			Description: "npm could not find or read package.json (wrong directory, or not a Node project)",
			Type:        api.EventLogLine,
			Severity:    api.SeverityError,
			Re:          regexp.MustCompile(`(?i)(?:could not read package\.json|ENOENT: no such file or directory, open '[^']*package\.json')`),
			Match: []string{
				"npm error enoent Could not read package.json: Error: ENOENT: no such file or directory, open '/work/app/package.json'",
				"npm ERR! enoent ENOENT: no such file or directory, open '/work/app/package.json'",
			},
			NoMatch: []string{
				"found package.json in /work/app",
				"ENOENT: no such file or directory, open '/work/app/config.json'",
			},
			Priority: 1604,
		},
	} {
		MustRegister(p)
	}
}
