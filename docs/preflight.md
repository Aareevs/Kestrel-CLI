# Preflight

`kestrel preflight` (alias `pre`) checks that your services can start, **without starting anything**. Run it before
`kestrel watch` to catch the failures that otherwise show up as a confusing crash: a port that is taken, a command
that isn't installed, a missing `node_modules`.

```bash
kestrel preflight            # human output
kestrel preflight --format json
```

Exit codes: `0` nothing would stop a start (warnings are allowed), `1` at least one check failed.

To check first and start only if nothing would fail, add `--preflight` to `watch`:

```bash
kestrel watch --preflight            # all services
kestrel watch --preflight api web    # only api, web and what they depend on
```

It is opt-in; plain `kestrel watch` behaves as before. Problems and warnings print to stderr; a failure exits 1
before anything is started (no session is recorded), warnings alone go on. With `--json`, stdout stays the event
stream, except that a failed preflight prints the report there (the same JSON as `kestrel preflight --json`,
described by [schemas/preflight.schema.json](schemas/preflight.schema.json)).

Agents can call it too: the MCP server has a read-only `preflight` tool (see [mcp.md](mcp.md)) that returns the same
report as `--format json`.

## What it checks

| Check | Fails when | Warns when |
| :--- | :--- | :--- |
| `command` | the program isn't on `PATH`, a relative path doesn't exist, or it isn't executable | |
| `script` | `npm/yarn/pnpm/bun run X` names a script that isn't in `package.json` | |
| `dependencies` | | a Node service has a `package.json` but no `node_modules` here or in a parent (hoisted installs count) |
| `port` | the port a service's health probe targets is already held, or two services expect the same port | an observed-only service (no command) has nothing listening yet |
| `env` | a `${VAR}` used in a service's `env` isn't set in your environment | |
| `env-file` | | the service's directory has `.env.example` (or `.sample`/`.template`) but no `.env` (names only; contents are never read) |
| `docker` | | a service runs `docker`/`docker-compose` and no engine socket is found (`DOCKER_HOST`, `/var/run/docker.sock`, Docker Desktop, Colima, OrbStack, Rancher Desktop, rootless). A warning, since engines keep their socket in different places; not checked on Windows |
| `host` | | a health probe targets another host and its name doesn't resolve from here (a DNS lookup only; offline or VPN down) |

If `python3` isn't on `PATH` but `python` or `py` is (Windows), the `command` failure says to use that instead.

When a port is held, the holder is named (command and PID) using the same read-only lookup as diagnosis
(`lsof` on macOS and Linux, `netstat` and `tasklist` on Windows). Only `localhost`, `127.0.0.1`, `::1` and `0.0.0.0`
probes are port-checked, because a probe of another machine says nothing about this one.

## What it never does

- It never starts, runs or signals anything. Commands are looked up, not executed. Kestrel never signals a process
  it didn't start, so a port holder is reported, never stopped.
- It never prints environment values, only the names of missing variables.
- It reads `package.json` as data; nothing in it is executed.

Limits: commands built from variables (`$RUNNER app.js`) or subshells can't be resolved without running the shell,
so they are skipped. The check is a snapshot: a port that is free now can still be taken before `watch` starts.
