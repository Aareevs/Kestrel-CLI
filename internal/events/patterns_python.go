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
		{
			ID:          "P045-db-login-rejected",
			Description: "a database was reached but refused the login, or the user or database named does not exist: a credentials or setup problem, not a server that is down",
			Type:        api.EventLogLine,
			Severity:    api.SeverityError,
			Re: regexp.MustCompile(`(?i)(?:password authentication failed for user` +
				`|FATAL:\s+(?:role|database) "[^"]+" does not exist` +
				`|pq: database "[^"]+" does not exist` +
				`|ER_ACCESS_DENIED_ERROR|ER_BAD_DB_ERROR` +
				`|\(1045, ["']Access denied for user)`),
			Match: []string{
				`FATAL:  password authentication failed for user "app"`,
				`psycopg2.OperationalError: connection to server at "localhost" (::1), port 5432 failed: FATAL:  password authentication failed for user "postgres"`,
				`FATAL:  role "app" does not exist`,
				`pq: database "orders" does not exist`,
				"Error: ER_ACCESS_DENIED_ERROR: Access denied for user 'root'@'localhost'",
				"django.db.utils.OperationalError: (1045, \"Access denied for user 'app'@'localhost' (using password: YES)\")",
			},
			NoMatch: []string{
				"FATAL:  the database system is starting up",
				"could not connect to server: Connection refused",
				"authentication succeeded for user app",
			},
			Priority: 250,
		},
		{
			ID:          "P046-gunicorn-app-load",
			Description: "gunicorn could not load the application it was told to run (wrong module or attribute name)",
			Type:        api.EventLogLine,
			Severity:    api.SeverityError,
			Re: regexp.MustCompile(`^(?:Failed to find attribute '[^']*' in '[^']*'` +
				`|Failed to parse '[^']*' as an attribute name or function call` +
				`|Error: class uri '[^']*' invalid or not found` +
				`|Failed to find application object '[^']*' in '[^']*')`),
			Match: []string{
				"Failed to find attribute 'app' in 'main'.",
				"Failed to parse 'create_app()' as an attribute name or function call.",
				"Failed to find application object 'application' in 'wsgi'",
			},
			NoMatch: []string{
				"[2026-12-21 10:00:00 +0000] [4243] [INFO] Booting worker with pid: 4243",
				"Reason: App failed to load.",
			},
			Priority: 1602,
		},
	} {
		MustRegister(p)
	}
}
