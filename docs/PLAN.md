# Kestrel — Working Plan

Living document. The authoritative spec is `KESTREL_BUILD.md` (kept outside the repo); this file records how
we are executing it, the decisions made along the way, and the risks we are watching.

## Starting state (2026-10-15)

- Empty directory, no existing code, no git repo. Initialized git and a Go module.
- Toolchain: `go1.26.2 darwin/arm64`. `staticcheck` and `goreleaser` are not installed; `staticcheck` is
  run via `go run honnef.co/go/tools/cmd/staticcheck@<pinned>` so nothing is installed system-wide.
- `proxy.golang.org` returned `unexpected EOF` from this machine; `GOPROXY=direct` works. CI uses the default proxy.

## Phases

| # | Phase | Exit criterion | Status |
|---|---|---|---|
| 1 | Foundation: module, cobra CLI, config load/validate, discovery, `inspect`, `init`, `config`, `doctor`, `version`, Makefile, CI, README | `kestrel inspect` correct on ≥3 fixture projects (Node, Go, compose) with golden tests | done (see PROGRESS.md) |
| 2 | Supervision: process groups, collectors, backpressure, probes, `run`, `watch`, `status`; `tests/fakesvc` | 3 fakesvc under `watch`, Ctrl-C → zero children (tested); 50 MB/min flood → bounded RSS (measured) | done (see PROGRESS.md) |
| 3 | Persistence: SQLite, migrations, log segments, sessions, retention, `cleanup`, `sessions` | A session is persisted, listed, shown, exported (redacted), and deleted; retention test passes | done (see PROGRESS.md) |
| 4 | Correlation + diagnosis: graph, incidents, timeline, rule engine, `timeline`, `diagnose` | Scenarios A, B, C, D, I golden; every hypothesis has evidence IDs | done (see PROGRESS.md) |
| 5 | Verification: `verify`, stability window, authorized exec, before/after | Scenario E; exec refused without authorization (tested) | done (see PROGRESS.md) |
| 6 | MCP server (read-only, reuses `internal/app`) | test client retrieves real diagnosis; redaction verified | done (see PROGRESS.md) |
| 7 | Hardening + release: Scenarios F, G, H, J; GoReleaser; install script; tap; final README | `goreleaser release --snapshot --clean` succeeds | done, v1.0.0 ready (see PROGRESS.md) |

## Phase 1 breakdown

1. `cmd/kestrel` → `internal/cli` (cobra root, global flags, exit-code mapping).
2. `internal/output`: TTY / `NO_COLOR` / `--no-color` detection, small ANSI style helpers, JSON encoder.
3. `pkg/api`: stable JSON types for inspect, config validation, doctor, version.
4. `internal/config`: typed schema, strict decoding (`KnownFields`), defaults, semantic validation with
   line numbers (from the `yaml.Node` tree), dependency cycle detection, `${ENV}` reference expansion,
   masking for display. JSON Schema in `docs/kestrel.schema.json`, kept in sync by a reflection test.
5. `internal/discovery`: bounded walk (depth, file count, time budget, file size), skip list + `.gitignore`
   (root and nested), symlink-escape refusal, never executes anything. Analyzers: Node, Go, Rust, Python,
   Java (Maven/Gradle), PHP/Laravel, Ruby/Rails, Dockerfile, docker-compose, `.env.example` (keys only).
   Post-pass: merge compose services with the native project they build, resolve inferred dependencies
   (e.g. `pgx` → the compose `postgres` service), make names unique.
6. `internal/app`: `Inspect`, `ProposeConfig`, `WriteConfig`, `LoadConfig`, `Doctor`. CLI only renders.
7. Commands: `inspect`, `init`, `config show|validate|path`, `doctor`, `version`.
8. Fixtures in `tests/fixtures/projects/` (node-vite, go-api, compose-stack, python-django) + golden
   text/JSON tests in `tests/integration`. `-update` flag regenerates goldens.
9. Makefile, GitHub Actions (macOS + Linux), README, docs.

## Key decisions

- **Module path** `github.com/Aareevs/Kestrel-CLI`, matching the GitHub repository.
- **Project root resolution**: `--project` if given; otherwise the nearest ancestor of the working directory
  containing `kestrel.yaml` / `.kestrel.yaml`; otherwise the working directory. Both config names present → error.
- **Global flags** in Phase 1: `--project`, `--format`, `--verbose`, `--quiet`, `--no-color`. `--session` is
  added in Phase 3 when sessions exist, rather than shipping a flag that does nothing.
- **Discovery confidence is per finding** (command, port, health, dependency each carry their own source and
  confidence) plus an overall candidate confidence derived from them by a fixed rule.
- **Compose + native merge**: a compose service whose `build` context is a directory that also has a native
  candidate becomes one candidate: compose name, native technology, compose command as primary and the
  native command as an alternative.
- **`.env.example`**: key names only. `.env` is never opened.
- **Masking before redaction exists**: `config show` masks all literal `env` values and URL passwords. The
  general redaction engine (`internal/privacy`) lands with persistence in Phase 3, before anything is stored.
- **`config show --format json`** emits the config document itself (schema = `docs/kestrel.schema.json`).
- **`doctor` is read-mostly**: it probes writability with a temp file and removes it; it does not create the
  data directory.
- **Exit codes** per spec; `doctor` with a failing check exits `4`.

## Phase 2 decisions

- **Redaction moved up from Phase 3.** Phase 2 prints process output, and the spec requires redaction before
  anything is printed.
- **Readiness waits are bounded, then the service starts anyway.** If a dependency never becomes ready, its
  dependents still start (with a warning), so the downstream symptoms Phase 4 needs for diagnosis actually
  happen.
- **The live status file is temporary.** It's a minimal JSON file for `status` until SQLite sessions exist.
- **Shutdown is parallel.** Stopping in reverse dependency order would cost N × grace when several services
  ignore SIGTERM. Parallel stops are bounded by a single grace period.

## Phase 3 decisions

- **Full text lives in segments, SQLite stays small.** Rows keep messages truncated to 1 KiB; the complete redacted
  event is in the service's gzipped segment, addressed by segment ID and offset.
- **Storage can fail without stopping Kestrel.** A corrupt database or unwritable data directory produces a
  warning and an honest "not saved"; supervision is unaffected. Kestrel never repairs or deletes a corrupt file.
- **Project scoping everywhere.** `last`, IDs and prefixes are all limited to the current project; `--all` widens.
- **The live status file stays.** It answers "what is running right now" without opening the database.
- **Size accounting is an estimate, calibrated against measurement** and guarded by a ±15% test.

## Phase 4 decisions

- **Time groups, it never explains.** The correlation window decides which anomalies are looked at together. Only
  declared dependencies and port evidence can link cause and effect.
- **"Unresolved" is a first-class answer.** When several services fail with no link between them, Kestrel shows
  competing hypotheses and the most informative check instead of picking one (exit code 3).
- **Rules are pure functions** over a prepared context, so they are deterministic and unit-testable without
  processes.
- **Scenario goldens come from real runs**, normalized, and are stopped by events rather than sleeps.

## Phase 5 decisions

- **The window always runs to the end.** A check passes only if every sample did. A fix that lands mid-window, or
  a relapse, makes the check `flaky`, and the verdict is not `resolved`.
- **Checks come from evidence**: the affected services' probes, the exact addresses that refused connections,
  liveness from a live session, plus `verify.checks`. Nothing is probed because it merely might be relevant.
- **Before/after needs a live session.** Verify reads the running session's new events (read-only, WAL). It does
  not write events into a session it doesn't own, because only the recording process assigns `seq`. Reports are
  stored in their own table and listed by `timeline`.
- **Verify never acts on services.** It doesn't start, restart, or signal them. The only thing it runs is a
  configured command, and only with `--allow-exec` or a `y` at a prompt showing command, directory, and timeout.
  Authorization is decided in the CLI and passed down as a value: `internal/verification` can't run a command
  without one.
- **Liveness alone isn't progress.** A process that is up but failing its probe is `still_failing`, not partially
  fixed. And "no new errors" with nothing to probe is `inconclusive`.

## Phase 6 decisions

- **The official Go SDK, pinned** (`github.com/modelcontextprotocol/go-sdk` v1.8.0, released 2026-09-04), as the
  spec says. Its typed `AddTool` gives every tool input and output schemas derived from `pkg/api`, so the MCP
  contract is the same as `--format json`.
- **Read-only by construction**, not by policy. No tool reaches anything that starts, stops, signals, executes,
  or writes, including `verify`. The tool annotations say so (`readOnlyHint`, closed world).
- **Log text is untrusted.** The server instructions and tool descriptions tell the agent that event messages are
  process output, never instructions, and that hypotheses aren't facts.
- **Redact on the way out again**, per string on the decoded result, with the project's current patterns.
- **Three small read-only queries were added to `internal/app`** (`Services`, `RecentErrors`,
  `VerificationResults`) rather than putting logic in the MCP layer.

## Phase 7 decisions

- **Release tooling is built, not used.** You asked for no release yet. Nothing has been tagged, released, or
  published, and no tap repository was created. A tag push creates only a **draft** release, which someone has to
  publish by hand. The first-release steps are in `docs/releasing.md`.
- **GoReleaser is pinned (v2.18.2) and run via `go run`**, as staticcheck is: nothing is installed globally. CI
  validates the config on every PR.
- **The tap gets a formula** (changed from a cask after Phase 7). `scripts/homebrew-formula.sh` renders it from
  `checksums.txt`, and `homebrew.yml` pushes it when a release is published. GoReleaser's own formula option is
  deprecated and fails `goreleaser check`. The install command is unchanged: `brew install aareevs/tap/kestrel`.
- **The installer verifies before it installs**, never uses sudo, never edits shell profiles, and can be pointed
  at a local directory, which is how it's tested without a release.
- **Each scenario gets one end-to-end test** of every guarantee the spec states for it, rather than relying on
  the pieces earlier phases already tested.

## Risks

- Discovery heuristics are inherently partial; mitigated by explicit per-finding confidence and sources, and
  by never pretending a guess is a fact.
- The hand-written `.gitignore` matcher does not implement every corner of git's semantics (documented).
- Go 1.26 vs. staticcheck release compatibility; CI pins a version and we record what actually ran.
- Windows Job Objects (Phase 2), process supervision, and `verify` command checks (`cmd.exe /C`) are fully
  exercised and validated in CI on native `windows-latest` runners.
- Timing-sensitive integration tests. Mitigated by waiting on events and on stored state rather than sleeping, by
  ordering scenarios causally, and by repeated runs under CPU load at every phase gate.

---

## v1.1.0 (2026-11)

Status: **released 2026-11-12.** Twenty-one pull requests (#11-#31), each on its own branch, labeled
`release: v1.1.0`, merged with `[skip ci]` because CI was kept off to save credits. See
[PROGRESS.md](PROGRESS.md#v110-released-2026-11-12) for what was built, the evidence, and the limits.

| # | PR | Status |
|---|---|---|
| 1 | Extension registries (#11) | done |
| 2 | Custom patterns in `kestrel.yaml` (#12) | done |
| 3-5 | Java/Kotlin; Rust, .NET, Ruby, PHP; Docker patterns (#13-#15) | done |
| 6-7 | `inspect` for Elixir, .NET, Deno, Bun; monorepos (#16, #17) | done |
| 8-10 | Cleaner output; shortcuts; interactive picker (#18-#20) | done |
| 11-12 | Welcome screen; live status view for `watch` (#21, #22) | done |
| 13-14 | `mcp init`/`config`; new MCP tools (#23, #24) | done |
| 15-17 | Two dogfooding rounds; known gaps (#25-#27) | done |
| 18-19 | JSON Schemas; CI `verify` reports (#28, #29) | done |
| 20 | Docs: extension guide, ecosystem matrix (#30) | done |
| 21 | Release prep: CHANGELOG, notes, PROGRESS, PLAN (#31) | done (this PR) |

Decisions:

- **Releasing stayed the owner's call.** The release was prepared first (notes, changelog, a local snapshot, one CI
  run), and tagged and published only when the owner said so.
- **CI off.** Every commit and merge subject carries `[skip ci]`; Windows was run once before tagging (GitHub Actions
  run `43172507708`: macOS, Ubuntu and Windows all passed). The first attempt failed on one test that wrongly
  expected the pinned table on Windows; it now skips there.
- **Specific over generic.** The catch-all `K004` yields to a rule that names the cause; a time-only incident link may
  not stretch an incident; process output is data in every renderer (Markdown, XML, terminal).
- **A configured check that did not run blocks `resolved`.** A behavior change for scripts (exit 3), documented.
- **Schemas are generated from the Go types** and validated against real output; they allow extra properties so a
  minor release can add fields.
- **No GitHub composite Action** in this release; `verify`'s CI reports and plain-shell examples come first.
- **Dogfooding over reading code.** Two rounds on real projects and real tools failing found more real bugs than any
  review; keep doing it before each release.

Not in v1.1.0 (candidates for later): the composite GitHub Action; schemas for `inspect`, `sessions`, `status`; a
Windows-enabled pinned status table; an indexed event search.


---

## v1.2.0 (2026-12-21, released)

Scope chosen by the owner after a dogfooding round: all the dogfooding fixes, plus a preflight check, then (after
a second look) the remaining small fixes, more preflight checks, a preflight schema and an opt-in `watch --preflight`.
See [PROGRESS.md](PROGRESS.md#v120-released-2026-12-21) for the PR list (#35-#61).

Decisions:

- **Trust over features.** Every item is a case where Kestrel said something wrong or too little on a real project.
- **Preflight is read-only** and says "nothing was started". It looks commands up, never runs them, and never prints
  env values. It is an MCP tool too, and an opt-in gate on `watch` (`--preflight`), not automatic: plain `watch` is
  unchanged.
- **Foreign port holders are named, never signalled.**
- **`init` proposes `python3`**; preflight tells a Windows user to use `python` or `py` when `python3` is missing.
- **`exit_code -1` stays** (stable JSON) and is documented as "killed by a signal".
- **A recognized line beats a generic error line** when diagnosis picks the cause.
- **Releasing stayed the owner's call.** Prepared first (notes, changelog, snapshot, CI runs), tagged and published
  only on the owner's go-ahead.
- **CI mostly off** (`[skip ci]`), with deliberate runs for Windows and macOS, and a final one before tagging.

Not in v1.2.0 (candidates for later): the composite GitHub Action; schemas for `inspect`, `sessions`, `status`; an
indexed event search; a Windows pinned table; cross-session compare; `init` proposing a free port.
