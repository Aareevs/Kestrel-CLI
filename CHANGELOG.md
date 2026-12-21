# Changelog

All notable changes to Kestrel. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and
versions follow [Semantic Versioning](https://semver.org/). Details and evidence for each release are in
[docs/releases/](docs/releases) and [docs/PROGRESS.md](docs/PROGRESS.md). Numbers like (#12) are pull requests.

## [1.2.0] - Unreleased

[Release notes](docs/releases/v1.2.0.md) (a draft until the release is published).

### Added

- **`kestrel preflight`** (alias `pre`) checks, without starting anything, that the services in `kestrel.yaml` can
  start here: each command's program exists, the `package.json` script it calls exists, dependencies are installed,
  ports are free (the holder is named) and not shared, `${VAR}` env references are set (names only), `.env.example`
  has a `.env`, a Docker engine socket exists, and remote probe hosts resolve. Exit 1 on a failure. (#48, #56)
- **MCP tool `preflight`**, the same read-only report. (#51)
- **`kestrel watch --preflight [service...]`**: opt-in; stops before starting anything if a check fails. (#56)
- **JSON Schema for `preflight`** (`kestrel schema preflight`). (#56)
- **Port clash warnings** in `inspect` and `init` when two services use the same port. (#38)
- **Port holder in diagnosis**: "port 5173 is already in use by node (pid 72853)", read-only (`lsof`, or `netstat`
  and `tasklist` on Windows). Kestrel never signals it. (#40)
- **Python and web frameworks**: syntax errors and generic exceptions (#42), uvicorn/Flask import failures (#42),
  gunicorn app-load errors (P046) and rejected database logins (P045) (#56), Procfile and Flask `--port` detection
  (#45), a default port for Hono on Node and a hint for static sites (#47).
- **Redaction rules** for npm, Hugging Face, GitLab, SendGrid, Stripe webhook, Supabase, DigitalOcean, Shopify,
  Telegram, Discord and Azure keys, `*_KEY=` and `*_pass` names, Slack/Discord webhook URLs, password prompts and
  pydantic `input_value=`. (#36, #41)

### Changed (behavior you may notice)

- **`inspect` and `init` propose `python3`**, not `python`, for Django and entry files. (#51)
- **Rejected database logins** (Postgres, MySQL, Django) are `log_line` errors, not `dependency_conn_failed`: the
  server is up. `P003` and `P004` match only real connection failures. (#56)
- **Diagnosis prefers a line a known pattern recognized** over a later generic error line as the cause. (#56)
- **A repeat summary shows the last folded line.** (#44)
- **A warning when a service's port is already in use before it starts**, naming the holder, and a note on the
  ready line, since the probe may be answered by that other process. (#59)
- **npm, pnpm and yarn "missing script"** and a missing `package.json` are recognized (P047, P048), so the diagnosis
  names the real reason instead of npm's "Did you mean" advice. (#59)
- **A probe answered by another process** no longer reads as a healthy start of a service that died; the live line
  and the pinned table say so. (#55)
- **`exit_code` is `-1` when a process is killed by a signal**, and `signal` names it. This was already the case
  and is now documented. (#56)

### Fixed

- **A crash**: a nil-pointer panic when a health probe was cancelled mid-dial at shutdown, which hit about half of
  short-lived runs. (#56)
- A missing working directory is named, instead of `fork/exec /bin/sh: no such file or directory`; an absolute `dir`
  is used as written. (#35)
- A service that crashed no longer gets a second incident when its readiness later fails. (#39)
- A port bind failure no longer yields "crashed after a healthy start (cause not visible)". (#37)
- A service with its own unrelated error is no longer blamed on a dependency. (#43)
- Unresolved incidents show what was seen; no doubled prefix in `verify`; no empty repeat summary. (#46)
- Windows: a working-directory error printed doubled backslashes. (#53)

### Internal

- staticcheck 2026.2.2 (2025.1.1 cannot read Go 1.26) and the deprecated `ParseDir` replaced. (#50)
- The flood test waits for the overload event instead of a fixed window. (#54)

## [1.1.0] - 2026-11-12

[Release notes](docs/releases/v1.1.0.md).

### Changed (behavior you may notice)

- **`kestrel verify` exits 3 (inconclusive) when everything that ran passed but a configured check did not run**,
  such as a `command` check without `--allow-exec`. It used to exit 0 with `resolved`. A failing check still
  fails. (#27)
- **A weak (time-only) incident is at most one correlation window long.** Unrelated errors in a long session no
  longer chain into one ever-growing incident. Strong links (same service, dependency path, a connection to an
  owned port) still carry an incident on. (#27)
- **A steadily repeating error now emits a summary every 2 seconds** instead of one per run (up to 10s), and
  `verify` windows of 2s or more see it recur. (#27)
- **Kestrel sets `PYTHONUNBUFFERED=1` for services it starts**, unless you set it. Python no longer holds back
  output written to Kestrel's pipe. (#25)
- **Every command that prints stored text redacts it again with today's rules**, not only `sessions export` and
  MCP. (#26)
- `kestrel` with no arguments at a terminal shows a welcome screen instead of the command list. Piped, `--json`
  and `--quiet` still print the list. (#21)
- `kestrel watch` at a terminal pins a status table above the log. `--plain` turns it off. (#22)
- Output is tidier on a terminal: width-aware, grouped `--help`, `next:` hints on errors. (#18)

### Added

- **Interactive picker**: `-i` / `--interactive` on `diagnose`, `timeline`, `verify` and `sessions show`. (#20)
- **Shortcuts**: `why` for `diagnose`, `-a`, `-s`, `-w`, `-n`, `-I/--incident N` on `diagnose`, `timeline` and
  `verify`, and a bare `kestrel sessions` that lists. (#19)
- **Custom error patterns** in `kestrel.yaml` (`patterns:`), validated with line numbers. (#12)
- **Error patterns** for Java/Kotlin (#13), Rust, .NET, Ruby/Rails and PHP/Laravel (#14), and Docker and
  Compose (#15).
- **`kestrel inspect`** for Elixir/Phoenix, .NET, Deno and Bun (#16), monorepo and workspace discovery for pnpm,
  npm, yarn, Bun, Go and Cargo (#17), and Expo / React Native (#25).
- **`kestrel mcp init` and `kestrel mcp config`** for Claude Code, Cursor and VS Code. (#23)
- **Three MCP tools**: `list_sessions`, `search_events`, `validate_config`; `incident` on `get_diagnosis` and
  `get_failure_timeline`. (#24)
- **JSON Schemas** for `diagnose`, `timeline` and `verify` (`docs/schemas/`, `kestrel schema`). (#28)
- **CI reports for `verify`**: `--format markdown|junit`, `--markdown FILE`, `--junit FILE`. (#29)
- Registries for patterns, rules and analyzers, so each can be extended in one file. (#11)
- Docs: [extension guide](docs/extending.md) and [ecosystem matrix](docs/ecosystems.md). (#30)

### Fixed

- Node's `node:internal/…:N` location line was classified as a fatal error and picked as the cause; a missing
  module is now explained before the generic "failed during startup", with the right next step. (#25)
- The port-conflict diagnosis claimed an unknown process held the port when another service in the same session
  did. (#25)
- `redis://:password@host` and an AWS secret key written after the word "secret" were not redacted. (#26)
- A dependent's steady refusals after its dependency died formed a bogus second incident. (#27)
- A crashed process whose output matched no pattern was reported as having "no error"; its last lines are now
  quoted. (#27)
- A flaky `verify` test (a 300ms command timeout raced process start). (#27)
- Expo and React Native apps had no framework or port detected. (#25)
- `kestrel verify` no longer waits out its window when there is nothing to sample. (#18)
- Smaller: the "Checks none could be chosen" wording in `verify` (#26).

### Security

- Redaction gaps closed (see Fixed), and stored text is redacted with current rules wherever it is printed. Text
  already on disk from before a fix stays as stored; delete such a session with `kestrel sessions delete` if an old
  rule missed a secret in it. (#26)

## [1.0.0] - 2026-10-16

First release: `inspect`, `init`, `run`, `watch`, `status`, `timeline`, `diagnose`, `verify`, `sessions`, `cleanup`,
`config`, `doctor`, and the read-only MCP server, for macOS, Linux and Windows (Windows untested). See
[docs/PROGRESS.md](docs/PROGRESS.md).
