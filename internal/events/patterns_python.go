package events

import (
	"regexp"

	"github.com/Aareevs/Kestrel-CLI/pkg/api"
)

// Python. A traceback (P011) announces itself on one line, but the line that
// says what went wrong is the last one, `KeyError: 'X'`, which carries no
// severity of its own. Classifying it lets diagnosis quote the exception
// instead of the word "Traceback". Missing modules (P013), refused connections
// (P006), port clashes (P001) and the like come first, so a line they know is
// still classified by the more specific pattern.
func init() {
	for _, p := range []Pattern{
		{
			ID:          "P044-python-syntax-error",
			Description: "Python could not parse a source file (syntax, indentation, or mixed tabs and spaces)",
			Type:        api.EventLogLine,
			Severity:    api.SeverityError,
			Re:          regexp.MustCompile(`^(?:Syntax|Indentation|Tab)Error:`),
			Match: []string{
				"SyntaxError: invalid syntax",
				"IndentationError: unexpected indent",
				"TabError: inconsistent use of tabs and spaces in indentation",
			},
			NoMatch:  []string{"    raise SyntaxError('x')", "invalid syntax", "ValueError: nope"},
			Priority: 1601,
		},
		{
			ID:          "P043-python-exception",
			Description: "an uncaught exception, as the last line of a traceback or an error line of a language that names exception classes",
			Type:        api.EventLogLine,
			Severity:    api.SeverityError,
			Re:          regexp.MustCompile(`^(?:[A-Za-z_][A-Za-z0-9_]*\.)*[A-Z][A-Za-z0-9_]*(?:Error|Exception)(?::\s.*)?$`),
			Match: []string{
				"KeyError: 'DATABASE_URL'",
				"RuntimeError: config load failed",
				"sqlite3.OperationalError: unable to open database file",
				"ImportError: cannot import name 'x' from 'y' (/app/y.py)",
				"pydantic_core._pydantic_core.ValidationError: 1 validation error for Settings",
				"ZeroDivisionError: division by zero",
			},
			NoMatch: []string{
				"    raise KeyError('DATABASE_URL')",
				"Traceback (most recent call last):",
				"  File \"app.py\", line 3, in <module>",
				"2026-12-21 10:00:00 ERROR ValueError: handled elsewhere",
				"KeyboardInterrupt",
				"error: something failed",
				"The above exception was the direct cause of the following exception:",
			},
			Priority: PriorityDefault - 1,
		},
	} {
		MustRegister(p)
	}
}
