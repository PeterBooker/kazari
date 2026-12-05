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
go vet ./...                    # also with GOOS/GOARCH set to linux/arm64 and darwin/arm64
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

The aim: one change lands in one place, and wherever a fact must still be written twice, a test fails when the copies disagree.

- `cmd/kazari` is a thin main over `internal/cli` (kong): `serve` builds `internal/app`, `check` runs `internal/preflight`, every other command is a REST client over `apiclient`. Packages export `New(deps..., Options)`, never read globals or config files, and never register themselves in `init()`.
- Package by feature, not by layer. A feature package owns its types, rules and SQL (`review/db.go`), and in time its routes, tools, commands and pages; files are named for one concept. Shared packages hold mechanisms only (`db`: opening and migrating, transactions, time encoding, spans; `theme`, `errcode`): one that must be edited for each new feature is a layer in disguise. Migrations stay one ordered list in `db`.
- Interfaces need two implementations today, or a process or network boundary (`oauth.IdentityProvider`, `blob.Store`, `site.Resolver`). One method is the goal; a further capability is an optional interface found by type assertion. No store interface for the one SQLite implementation: a feature calls its own queries, tested against real SQLite.
- State each fact once, where it is enforced: a limit or default is a constant in the package that enforces it. A section of the configuration that belongs to one feature is declared there (`review.Config`: yaml tags, `DefaultConfig`, `Validate`), `config` composes it and `app` passes it whole. Where a fact must be written twice, a test fails when the copies disagree: the sections `config` keeps repeat some defaults, and `internal/app`'s `TestConfigDefaultsMatch` checks each against its package; `config`'s `TestDocumentedKeys` finds every key in the tables of `docs/configuration.md`, and `cli`'s `TestDocumentedCommands` every command and flag of the kong model in `docs/cli.md`. A doc comment describes a field at its owner and links it elsewhere.
- An error carries a code and its HTTP status (`errcode.Error`; the code's status is declared in `errcode`'s table). Declare sentinels with `errcode.New`, `Text` or `Shown`; compare with `errors.Is` against the sentinel, never by code. A feature declares its wire types (the JSON request and response structs) beside its domain types: a body is `XBody`, the wire form of a domain type `X` is `XView` (`View` when `X` is the feature's namesake) and comes from a `View` method beside it, or from `artifact.Links` where it needs the instance's URLs; a domain type already in the wire's shape carries the JSON tags itself (`views.Totals`). The server, the MCP tools and `apiclient` share them. `internal/wire` holds only what every answer shares: the error body, `OK` and the health answer.
- An operation's rules live in one `Service` method; its REST handler, MCP tool and `apiclient` call are written by hand beside each other in the feature (`review/http.go`, `mcp.go`, `cli.go`) and only decode, call and encode. There is no `op` package deriving them from one definition: tried on `review`, it made the code longer, because the surfaces differ where it counts. A tool takes the slug in its arguments and writes as an agent, a REST body takes it from the path, rejects unknown fields and says whether it is an agent's; error texts, the tool's description and summary line, the REST status and the CLI's output are each one surface's; `list_comments` is three routes. What was left to share, a route pattern written in the handler and in the client, did not pay for a package.
- Pages Kazari renders (`dashboard`, `account`, the sign-in pages in `signin`, the consent page in `oauth`, the `gate`) are `html/template` on `internal/theme`: no inline style or script, no build step. The dashboard does nothing the admin API and the CLI cannot.
- Time is injected (`Options.Now`). Standard library first: no web framework, ORM, DI container or assertion library; kong for the command line, `go-cmp` in tests.
- SQLite timestamps are INTEGER unix nanoseconds. Migrations are `internal/db/migrations/NNNN_*.sql`, applied at start. Users are referenced by id internally, by handle externally.
- Comments say why, never what; the code is the guide. A package comment states the model in a few lines.
- A bug fix adds a test at the lowest layer that reproduces it, seen to fail without the fix.
- `internal/app/deps_test.go` holds the import rules: a new package gets a row, the rule is not loosened. Every test that walks a registry (routes, tools, templates, error codes) walks the registry, not a hand-kept list.
- Until each fact has one home, a change in behaviour (commands, flags, limits, tools, defaults) updates every file that states it: `docs/`, `site/content/docs/`, `site/layouts/home.html`, `README.md`, `deploy/kazari.yaml`, `deploy/compose.yml`. Generated files are never edited: `deploy/kazari.reference.yaml` comes from the configuration structs, their defaults and their doc comments (a section's text is its struct type's doc comment), so after a change to any of them run `go test ./internal/config -run TestReferenceFile -update`; `examples/kazari/SKILL.md` comes from the skill text, tool descriptions and defaults, `go test ./internal/mcpserver -run TestExampleSkill -update`. After any change under `docs/`, `site/` or `deploy/`, `hugo --source site --gc --minify` prints no WARN or ERROR.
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
