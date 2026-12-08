# Kazari

Self-hosted artifact host: one Go binary serves each artifact as a static site at `<slug>.<base-domain>` under a wildcard certificate, plus a REST API (`api.`), an MCP server with OAuth 2.1 and the sign-in pages (`mcp.`), an admin API and a web dashboard (`admin.`, and a Unix socket in the data directory for the CLI on the same host), account pages on the apex (`/account/`) and a CLI. `docs/` is the operator documentation, `site/` the Hugo website at <https://kazari.io/>, which also publishes `docs/` and the files in `deploy/` under `/deploy/`.

## Commands

No Makefile; run from the repository root.

```sh
# build (pure Go, no CGO; release builds also stamp internal/buildinfo.version)
CGO_ENABLED=0 go build -o kazari ./cmd/kazari

# tests, always with the race detector
go test -race ./...

# rewrite a generated file after a change to its source; the same test without -update fails while it is stale
go test ./internal/config -run TestReferenceFile -update     # deploy/kazari.reference.yaml, from the config structs and their doc comments
go test ./internal/mcpserver -run TestExampleSkill -update   # examples/kazari/SKILL.md

# what CI runs on every pull request (.github/workflows/ci.yml, which pins the tools' versions in its env)
test -z "$(gofmt -l .)"
go mod tidy -diff
go fix -diff ./...
go vet ./...                    # also with GOOS/GOARCH set to linux/arm64, darwin/arm64 and windows/amd64
go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest run    # the linters in .golangci.yml, staticcheck among them
go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest fmt --diff    # import groups: standard, third-party, this module
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
shellcheck site/static/install.sh deploy/packaging/*.sh .github/scripts/*.sh
go run github.com/goreleaser/goreleaser/v2@latest check
go test -race -count=1 -shuffle=on -timeout=5m ./...
CGO_ENABLED=0 go test -count=1 -shuffle=on -timeout=5m ./...      # the configuration that ships
CGO_ENABLED=0 go test -run='^$' -bench=. -benchtime=1x ./...      # every benchmark once
.github/scripts/smoke.sh ./kazari                                 # the built binary: serve --local, publish, fetch, pull, deploy
.github/scripts/action-test.sh                                    # action.yml's script (.github/scripts/action.sh), against stand-ins for kazari and gh

# after a change to code a request runs: the hot-path benchmarks against the baseline (see Performance)
.github/scripts/bench.sh > new.txt
go run golang.org/x/perf/cmd/benchstat@latest .claude/bench/hot-paths.txt new.txt

# what scheduled.yml adds daily: every fuzz target for a count of executions, and the sign-in pages
# and the comment layer in a real browser (skipped unless the variable names a Chromium or Chrome
# command; KAZARI_TEST_AXE names axe-core's axe.min.js, for the layer's accessibility audit)
.github/scripts/fuzz.sh 20000
KAZARI_TEST_CHROMIUM=chromium go test -count=1 -run '^TestChromium' ./internal/app

# only when .github/ or action.yml changed (workflows.yml)
pipx run zizmor==1.32.0 .
go run github.com/rhysd/actionlint/cmd/actionlint@latest
gh actions-lock --verify

# only when deploy/, go.mod, go.sum or .goreleaser.yaml changed (package.yml): the release dry run
# below, and the image started with .github/scripts/smoke-image.sh
docker build --file deploy/Dockerfile --tag kazari:dev . && .github/scripts/smoke-image.sh kazari:dev

# local server: http://*.kazari.localhost:8080 in proxy mode, data in ./.data, no token. A fresh
# ./.data prints a setup link on stderr that creates the first admin with a password; then the
# dashboard is http://admin.kazari.localhost:8080/ and the account page (passkeys, keys)
# http://kazari.localhost:8080/account/. Passkeys work here, not on a bare localhost base domain.
# The admin commands find its socket in ./.data: go run ./cmd/kazari admin setup-link, or
# admin users create peter --role admin, then admin keys issue peter. The kazari-dev server
# in .mcp.json needs such a key exported as KAZARI_DEV_TOKEN before Claude Code starts. If
# port 8080 is taken, move the local server and point .mcp.json at it, also before Claude Code starts:
#   export KAZARI_LISTEN_HTTP=127.0.0.1:18080 KAZARI_DEV_URL=http://mcp.kazari.localhost:18080/
go run ./cmd/kazari serve --local
docker compose up --build -d    # the same from the Docker image (serve --local), data in the volume kazari_data;
                                # restarts with Docker until docker compose stop/down, and holds port 8080
go run ./cmd/kazari check       # preflight: config, DNS, DNS token, ports (--local for the preset)

# release dry run (real releases run in GitHub Actions from a version tag without a v, such as 0.3.0)
goreleaser release --snapshot --clean --skip=publish,sign,sbom

# before tagging a release (the release skill prepares the pull request): print the release notes the tag will
# publish from CHANGELOG.md, and record the schema, which TestMigrateFromEveryRelease migrates from then on
.github/scripts/release-notes.sh 0.8.0
go test ./internal/db -run TestMigrateFromEveryRelease -dump-schema 0.8.0
```

## Configuration

- YAML: `deploy/kazari.yaml` is the short file an instance starts from (the required keys), `deploy/kazari.reference.yaml` every key with its default, generated from the configuration structs. Found by `serve --config PATH`, else `$KAZARI_CONFIG`, else `/etc/kazari/kazari.yaml`, else environment only; `serve --local` uses the preset `config.Local()` instead.
- No secrets in the file: `${NAME}` and `${NAME:-default}` read the environment. A dotenv file (`--env-file`, `$KAZARI_ENV_FILE`, else `./.env`) loads first; real environment variables win. Beside a config file an unnamed `./.env` fills `${NAME}` only, not `KAZARI_*` overrides; the client commands read only `$KAZARI_ENV_FILE`, never `./.env`. `deploy/kazari.env.example` lists the secrets. A secret key also reads `KAZARI_<KEY>_FILE`.
- Every key is overridable as `KAZARI_<SECTION>_<KEY>` (lists comma-separated).
- `deploy/compose.yml` is the production Compose file (published image, `kazari.yaml` and `.env` beside it); the root `compose.yml` is the development one.

## Conventions

One change lands in one place; where a fact must be written twice, a test fails when the copies disagree.

- `cmd/kazari` is a thin main over `internal/cli` (kong): `serve` builds `internal/app`, `check` runs `internal/preflight`, every other command is a REST client over `apiclient`. Packages export `New(deps..., Options)`, never read globals or config files, never register in `init()`.
- Packages are features, not layers; files are named for one concept. A feature owns its types and rules (a `Service`), SQL (`db.go`, no store interface), wire types (`wire.go`), routes (`http.go`), tools (`mcp.go`), client commands (`cli.go`) and `Register`, as `review` does. `httpapi`, `mcpserver`, `cli` and `dashboard` serve the features that do not register.
- Shared packages hold mechanisms, never feature content; one edited for each new feature is a layer in disguise. `db`: opening, the one ordered list of migrations, transactions, time encoding, spans. `httpx` and `mcpx`: routes and tools with their scope and write budget, errors as the JSON body or the next step. `clix`: a client command's IO, API client, tables and exit codes. `wire`: the error body, `OK`, health. Also `errcode`, `theme`, `instrument`, `scheduler`, `middleware`, `auth`, `units`.
- A feature's `Register(Deps, ...)` adds routes to an `httpx.Registry` and tools to an `mcpx.Registry` (`dashboard.Registry` and `scheduler.Registry` take pages and jobs). The only central lists are `app`'s `register`, one `Register` call per feature, and `app.Commands`, one kong struct per feature. A surface never imports a feature that registers.
- `internal/app/deps_test.go` lists every package bottom up, one row each; a package imports only rows above its own, so features import each other only downwards (`review` may import `artifact`, never the reverse). It also confines `database/sql` to packages with queries, go-sqlite3 to `db`, kong to `cli`, `config` to where it is composed, go-cmp and `testing` to support packages, and a leaf's tests to it and support packages. A new package gets a row; a rule is not loosened.
- Interfaces need two implementations today, or a process or network boundary (`oauth.IdentityProvider`, `blob.Store`, `site.Resolver`). One method is the goal; a further capability is an optional interface found by type assertion.
- A limit or default is a constant in the package that enforces it. A feature declares its configuration section (`review.Config`: yaml tags, `DefaultConfig`, `Validate`); `config` composes the sections, `app` passes each whole. A doc comment describes a field at its owner; elsewhere, link it.
- Copies are checked: `app`'s `TestConfigDefaultsMatch` (defaults repeated by `config`'s own sections), `config`'s `TestDocumentedKeys` (keys in `docs/configuration.md`), `cli`'s `TestDocumentedCommands` (commands and flags in `docs/cli.md`), `errcode`'s `TestCodesListsEveryCode`. A test of a registry (routes, tools, templates, error codes) walks the registry, not a hand-kept list.
- Generated files are never edited; rewrite them with the `-update` commands above. `deploy/kazari.reference.yaml` comes from the configuration structs, defaults and doc comments (a section's text is its struct type's doc comment); `examples/kazari/SKILL.md` from the skill text, tool descriptions and defaults.
- A feature's prose is its page under `docs/`; `README.md` and `site/` link to it rather than repeat limits and defaults. A change in behaviour (commands, flags, limits, tools, defaults) updates that page and every example that shows it (`README.md`, `site/`, `deploy/kazari.yaml`, `deploy/compose.yml`). After a change under `docs/`, `site/` or `deploy/`, `hugo --source site --gc --minify` prints no WARN or ERROR.
- An error carries a code (`errcode.Error`); `errcode`'s table gives each code its HTTP status. Declare sentinels with `errcode.New`, `Text` or `Shown`; compare with `errors.Is` against the sentinel, never by code: two sentinels with one code stay apart.
- Wire types sit beside the domain types, shared by the server, the MCP tools and `apiclient`: a body is `XBody`; the wire form of `X` is `XView` (`View` for the feature's namesake), from a `View` method or from `artifact.Links` where it needs the instance's URLs; a domain type already in the wire's shape carries JSON tags itself (`views.Totals`).
- An operation's rules live in one `Service` method; its handler, tool and `apiclient` call are hand-written beside each other and only decode, call and encode. There is no `op` package deriving them from one definition: tried on `review`, it made the code longer, because the surfaces differ where it counts (where the slug comes from, who writes, unknown fields, error texts, statuses, output; `list_comments` is three routes), and the route pattern left to share did not pay for a package.
- Pages Kazari renders (`dashboard`, `account`, sign-in in `signin`, consent in `oauth`, the `gate`) are `html/template` on `internal/theme`: no inline style or script, no build step; `internal/session` is the browser session of the admin host and the apex. The dashboard does nothing the admin API and the CLI cannot.
- Time is injected (`Options.Now`). Standard library first: no web framework, ORM, DI container or assertion library; kong for the command line, `go-cmp` in tests.
- SQLite timestamps are INTEGER unix nanoseconds. Migrations are `internal/db/migrations/NNNN_*.sql`, applied at start. Users are referenced by id internally, by handle externally.
- Comments say why, never what; a package comment states the model in a few lines.
- A bug fix adds a test at the lowest level that reproduces it, seen to fail without the fix.
- Commits are scoped to one package where possible (`review: own its queries`), each green.

## Tests

- Tests are in `package x_test` through the public API; what they need from inside is in `export_test.go`. Assert at the layer where the rule lives. They run against real SQLite in `t.TempDir()` (a copy of the package's `dbtemplate`, migrated once per binary), a real `blob.FS` and `httptest`, with a fixed clock and the scheduler's `Trigger`, never sleeps.
- A failure names the function, the input, what it got and what it wanted: `ParseHost(%q) = %q, want %q`. Structures are compared with `cmp.Diff` and printed as `(-want +got)`; errors with `errors.Is`, by their text only where the text is the product (a configuration message, CLI output, a tool's error).
- `t.Error` and carry on; `t.Fatal` only when the rest cannot run, and never from a goroutine the test started.
- A table is a slice of structs with a `name`, for cases that share their logic. Subtest names are short phrases.
- A helper that can fail takes `t` first and starts with `t.Helper()`; one that checks returns a value or an error and the test reports it. Teardown goes in `t.Cleanup`. New tests use `t.Context()`, `t.TempDir()`, `t.Setenv()` and `t.Chdir()`.
- Hermetic: loopback only, no wall clock, no home directory, no keyring, no fixed port. A test that needs more is gated by an environment variable and skips with a message that names it, as `TestChromiumSignIn` does.
- Pure timer and goroutine logic runs in a `testing/synctest` bubble; a wait on real I/O is a poll with a deadline that says what it waited for. Every goroutine a test starts is stopped and waited for: `internal/app` and `internal/scheduler` fail on a leaked one (`leaktest.Main`).
- A function that parses text from outside the process has a fuzz target in `fuzz_test.go` that asserts properties (no panic, round trip, idempotence). A failing input is committed under `testdata/fuzz/` with the fix.
- No retries and no skipped test without a reason. Coverage finds untested code and gates nothing.
- A lint finding is fixed, or silenced on its line with `//nolint:<linter> // why`; a linter is not switched off to pass.

## Performance

The hot paths are what every request pays: a page view (`site`, its two lookups in `artifact`, the `middleware` chain), the check of a credential (`auth`, `user`, `oauth`), an API read and a tool call. `.github/scripts/bench.sh` runs their benchmarks, about ten minutes for eight runs of each; `.claude/bench/hot-paths.txt` is its output on main, the baseline, and the table its medians.

- After any change to code a request runs (these packages, and what they call: `db`, `httpx`, `mcpx`, `gate`, `views`, `blob`, `ratelimit`, a `Service` method behind a route or tool), run the script and compare with the baseline, with the two commands under Commands. A change to documentation, the CLI, the dashboard or a scheduled job needs no run.
- Report every regression, in the summary of the work and in the pull request's description, next to the benchmark's name and both numbers: any rise in allocs/op, which are exact and the same on every machine, and a rise in sec/op above 5% that benchstat gives p < 0.05. Report one that is intended too, with what it buys; never leave one out because the tests pass.
- Times compare only on the machine the baseline was taken on, the `cpu:` line of the file. On another, compare allocs/op with the file, and for times run the script on main first (a `git worktree`) and compare with that.
- A regression is fixed or justified before the change is proposed. A statement run on every request is prepared (`db.Prepared`, or the `statements` of `artifact.Store`): SQLite parsing it costs several times running it. A header every response carries is assigned from a shared value under its canonical key, as `site` does.
- A change that moves the numbers on purpose rewrites the baseline file, with the command in the script's comment, and this table in the same pull request. A new path that every request takes gets a benchmark, added to the script.

Baseline of 2026-12-08, Ryzen AI MAX+ 395, Go 1.27.4, linux/amd64:

| Benchmark | Time/op | B/op | Allocs/op |
| --- | ---: | ---: | ---: |
| `app` `SiteServe/off` | 18.0 µs | 17759 | 106 |
| `app` `SiteServe/files-2000` | 15.4 µs | 6728 | 101 |
| `app` `APIGet` | 35.8 µs | 14076 | 295 |
| `artifact` `Resolve/published` | 4.0 µs | 1520 | 39 |
| `artifact` `Resolve/version` | 4.8 µs | 1632 | 40 |
| `artifact` `Resolve/file` | 2.7 µs | 872 | 22 |
| `artifact` `Resolve/file-missing` | 2.2 µs | 768 | 18 |
| `auth` `RequireBearer` | 322 ns | 544 | 3 |
| `mcpserver` `ToolCall` | 123 µs | 61602 | 872 |
| `middleware` `Chain` | 1.6 µs | 1296 | 12 |
| `oauth` `Authenticate` | 7.9 µs | 3552 | 104 |
| `ratelimit` `Reserve` | 84.3 ns | 0 | 0 |
| `site` `Serve/page` | 3.3 µs | 739 | 14 |
| `site` `Serve/asset` | 3.2 µs | 728 | 13 |
| `site` `Serve/not-modified` | 2.6 µs | 660 | 9 |
| `site` `Serve/version` | 3.5 µs | 865 | 18 |
| `site` `Serve/not-found` | 846 ns | 331 | 10 |
| `site` `ParseHost/published` | 114 ns | 0 | 0 |
| `site` `ParseHost/version` | 209 ns | 0 | 0 |
| `site` `CleanPath/root` | 11.3 ns | 0 | 0 |
| `site` `CleanPath/file` | 34.3 ns | 0 | 0 |
| `site` `CleanPath/directory` | 26.3 ns | 0 | 0 |
| `site` `CompressedJS/br/hit` | 6.2 µs | 7842 | 36 |
| `site` `CompressedJS/zstd/hit` | 5.3 µs | 7540 | 36 |
| `site` `CompressedJS/gzip/hit` | 5.5 µs | 7539 | 36 |
| `user` `Authenticate` | 5.1 µs | 2808 | 81 |
| `views` `Record` | 451 ns | 0 | 0 |
