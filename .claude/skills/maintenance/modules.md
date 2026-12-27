# Go modules

Direct requirements are deliberate.

## Check

Updates within the current major, for the modules `go.mod` requires (`all` would also list modules of the build graph that are never built), then vulnerabilities:

```sh
go list -m -u -f '{{.Path}} {{.Version}}{{with .Update}} -> {{.Version}}{{end}}{{if .Indirect}} (indirect){{end}}' \
  $(go mod edit -json | jq -r '.Require[].Path') | grep -e '->'
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

`go list -m -u` does not report a new major version, which has its own module path. Ask for the next path: `go list -m -versions github.com/libdns/libdns/v2` prints versions after the path if a v2 exists, the path alone if not.

## Update

```sh
go get -u -t ./...    # latest minor/patch of every requirement, tests included
go mod tidy
git diff go.mod
```

One module: `go get example.com/mod@latest`, or `@vX.Y.Z` to fix a govulncheck finding at the fixed version.

Read the changelog of every direct requirement that moved. These need a closer look:

- **`github.com/modelcontextprotocol/go-sdk`**: Kazari accepts exactly `mcp.SupportedProtocolVersions()`, and `docs/mcp.md` lists them ("The server speaks ..."). Compare the two after an update and fix the docs if they differ:

  ```sh
  grep -A8 '^var supportedProtocolVersions' "$(go list -m -f '{{.Dir}}' github.com/modelcontextprotocol/go-sdk)"/mcp/*.go
  grep 'The server speaks' docs/mcp.md
  ```

  If the first `grep` finds nothing, the SDK moved the list: look for `func SupportedProtocolVersions` in the same directory. Also check changes to the stateless Streamable HTTP handler, tool schemas generated from `jsonschema` tags and resource templates; the `internal/mcpserver` tests cover them.
- **`github.com/caddyserver/certmagic` with `github.com/libdns/*`**: the DNS providers must implement the libdns API version CertMagic expects. Update `libdns/libdns`, the `cloudflare`, `hetzner` and `route53` providers and CertMagic together; if a provider has not caught up with a new libdns release, hold them all back. CertMagic logs through zap (`internal/certs/zaplog.go`), which is why `go.uber.org/zap` is a direct requirement.
- **`github.com/ncruces/go-sqlite3`** moves together with `github.com/ncruces/go-sqlite3-wasm/v6`, which carries the SQLite build. Run the `internal/db`, `internal/artifact` and `internal/blob` tests, and the hot-path benchmarks: a new SQLite can change the cost of a query without changing its plan.
  - Held at v0.35.6 (SQLite 3.53.4). From v0.36.0 (SQLite 3.54) a parameter such as `v.number = ?` in `artifactResolveVersion` marks the statement as one whose plan depends on its bindings, and the driver's `ClearBindings` after every query then expires it: SQLite parses it again on each call. `artifact`'s `Resolve/version` goes from 8.7 µs to 64 µs, `APIGet` and `ToolCall` slow too. Before taking a newer release, check that `BenchmarkResolve/version` is back to the others' cost.
- **`github.com/coreos/go-oidc/v3`, `golang.org/x/oauth2`**: run the `internal/oidc` and `internal/oauth` tests; check that ID token verification options and PKCE support are unchanged.
- **`go.opentelemetry.io/otel` and `go.opentelemetry.io/contrib`** move together: the SDK, the OTLP exporters, the Prometheus exporter, `contrib/instrumentation/runtime` and `contrib/bridges/otelslog`. After an update:
  - Run `go test ./internal/app -run TestMetricNames`. A failure means a rename, from the Prometheus exporter's translation or the runtime instrumentation's semantic conventions: release-note it, update `docs/ops.md`, then rerun with `-update-metrics`.
  - Kazari's own names stay on `go.opentelemetry.io/otel/semconv/v1.40.0`. Moving to a newer semconv package is its own change, never part of an update: it renames attributes on spans and metrics.
  - The SDK reads the standard `OTEL_*` variables wherever Kazari leaves a setting unset, and `internal/telemetry/otlp.go` resolves the OTLP transport variables itself because Kazari builds the HTTP client and gRPC connection. Grep the new exporters for variables it does not handle yet: `grep -rhoE '"[A-Z_]+"' "$(go list -m -f '{{.Dir}}' go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp)"/internal/otlpconfig/envconfig.go | sort -u`, and compare with `otlpEnv`'s callers.
- **`github.com/prometheus/client_golang`** serves `/metrics` and the process collector; `TestMetricNames` covers both.
- **`go.yaml.in/yaml/v4`** (`internal/config`, `internal/cli`) is the YAML organisation's successor to the archived `gopkg.in/yaml.v3`. Kazari uses its classic API (`Unmarshal`, `Marshal`, `yaml.Node`), which keeps v3's output and decoding. Its error texts reach users through `config`'s messages: `TestLoadTypeErrors` and the `internal/cli` tests show a change. A `TextUnmarshaler` takes scalars only, so `config`'s `decodeValue` decodes a mapping into `telemetry.Headers` itself.
- **AWS SDK modules** are indirect, through `libdns/route53`; letting `go get -u` raise them is fine.
- **`github.com/vultr/govultr/v3`** is indirect, through `libdns/vultr/v2`, and `go get -u` raises it past what that provider builds with: v3.26.0 removed `DomainRecordReq`, which `libdns/vultr/v2` v2.0.4 uses. Hold it at v3.25.0 with `go get github.com/vultr/govultr/v3@v3.25.0` until a `libdns/vultr` release builds with the latest; `go build github.com/libdns/vultr/v2` says which.

## Verify

`SKILL.md`'s verification.
