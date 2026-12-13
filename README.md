# Kazari

Kazari is self-hosted publishing for the pages AI agents build. A team's agents, in the cloud or self-hosted, publish HTML pages, dashboards and small sites on the team's own domain, without handing the content to a third party. People comment on a page, clients with a share link included, and the agent that made it reads the comments, publishes the fix and answers them.

One Go binary serves every artifact as its own static site at `<slug>.<base>` under a single wildcard certificate. It takes new artifacts and versions over a REST API, an MCP server and a CLI. Pages nobody needs any more are retired through a reversible lifecycle: stale, then soft-deleted, then purged.

> *Kazari* (飾り) is Japanese for a decoration set out on display, like the dolls and New Year pieces that are brought out for a season and then put away. Kazari does the same for pages: it puts them on show for as long as they are wanted, then retires them.

The documentation and guides are at <https://kazari.io/docs/>.

## Features

- **Comments the agent answers.** Turn [review](docs/review.md) on for a page and people comment on the page itself: members, and a client with a share link under a name they type, with no account. The agent that made the page reads the threads over MCP, publishes the fix and resolves them, and open threads follow the page to each new version.
- **Members-only pages and share links.** A `members` page opens only for people who [sign in](docs/identity.md#viewing-members-pages) to the instance in their browser, on every version's host too. A [share link](docs/api.md#share-links) with an expiry, and a password if you want one, opens it for someone outside, and one call revokes it. No cookie spans artifacts.
- **Three ways in, one service layer.** The [REST API](docs/api.md), the [MCP server](docs/mcp.md) over Streamable HTTP and the [`kazari` CLI](docs/cli.md) all call the same code, and a [GitHub Action](docs/cli.md#github-action) wraps the CLI for previews of pull requests. Over MCP, results are trimmed to what a model needs next.
- **Edits in place.** Agents change a page with exact or line-anchored [edits](docs/mcp.md#editing-files) instead of resending whole files. Whitespace-tolerant matches are reported, and stale anchors are refused before anything is written.
- **Copies of existing pages.** [`import_page`](docs/mcp.md#import_page) fetches a page with its stylesheets, fonts and images onto the instance, removes its scripts and reports an outline of its sections for the edits that follow, so an agent whose own fetch returns text can start from a real page. Any publish can name a URL for a file instead of sending its bytes.
- **A skill per instance.** The server generates an [Agent Skill](docs/mcp.md#skill) with its own limits and CSP, and serves it over MCP, through a tool and from the CLI. Hosts that support MCP Apps show published pages as a [preview card](docs/mcp.md#preview-app).
- **Keys for one job.** An API key can be [restricted](docs/api.md#restricted-credentials) to the artifacts whose slug matches a pattern, issued without the right to share or delete, and given an expiry, so a scheduled agent holds no more than its task needs. People issue and rotate their own keys, and the same key can stand behind an OAuth connection. A CI job of a repository an admin names gets such a key for the OIDC token of its run, so a pipeline stores none ([publishing from CI](docs/identity.md#publishing-from-ci-without-a-stored-key)).
- **One origin per artifact.** `demo.art.example.com` serves the published version, and `demo--v3.art.example.com` pins version 3 until it is pruned. Each artifact is its own browser origin, so one page cannot read another's storage. Text files are sent [compressed](docs/configuration.md#compression) in whatever coding the browser accepts.
- **Immutable, content-addressed versions.** Every publish is a new version, and files are stored once by SHA-256. Stage a version for signed-in reviewers before it goes live, roll back or forward with one call, and let old versions be [pruned](docs/configuration.md#lifecycle) on every publish; `expected_version` and `If-Match` stop lost updates.
- **Large bundles.** Inline JSON for small pages, `multipart` with a `tar.gz` bundle for sites, [chunked uploads](docs/mcp.md#uploading-in-chunks) for MCP clients with no shell, and a one-time [archive URL](docs/mcp.md#uploading-an-archive-from-a-shell) for agents with a shell but no key.
- **Lifecycle.** Mark an artifact stale with a grace period. When the grace period lapses the artifact is soft-deleted, it is purged after the retention period, and its slug is freed after the tombstone period. Every step is reversible until the purge and lands in the audit log ([the lifecycle](docs/ops.md#lifecycle)).
- **Sign-in your way.** An OAuth 2.1 authorization server for MCP clients federates to one OpenID Connect provider, such as Microsoft Entra ID, Google Workspace, Okta, Keycloak or Authentik. Without a provider, people sign in with built-in accounts: a password each, set through an invite link, with no email server needed, and passkeys and recovery codes they add themselves. API keys work everywhere too ([sign-in and identity](docs/identity.md)).
- **An account page.** Each member finds the connector address there with the steps for their agent, and changes their own pages in a browser: who can open them, share links, versions and the bin ([the account page](docs/identity.md#the-account-page)).
- **A dashboard.** An admin runs the instance day to day from a browser on the admin host: people and invites, pages and the bin, [page views](docs/views.md) and who opened a members-only page, the activity log, health checks, jobs and a backup download. It does nothing the `kazari admin` commands cannot ([the dashboard](docs/dashboard.md)).
- **Operations built in.** Wildcard certificates by ACME DNS-01 through a [DNS provider's API](docs/certificates.md#providers), or [with no token](docs/certificates.md#answering-the-challenge-without-a-token) behind one NS record, certificate files with hot reload, or a reverse proxy in front. A preflight check tests the DNS records, the DNS token or delegation, the ports and the identity provider before the first start. SQLite and a blob directory are the only state, and one command backs up both. OpenTelemetry, Prometheus metrics, structured logs, an admin API, quotas and rate limits are included ([operating Kazari](docs/ops.md)).

## Getting started

The [quick start](https://kazari.io/docs/quickstart/) runs Kazari on your own machine from the Docker image, with no domain or certificate, and publishes a first page from an agent, curl or the CLI.

To run it for a team, you need a domain with a wildcard DNS record and either an API token for the DNS provider or one NS record, or a reverse proxy that already holds a certificate. The [installation guide](docs/install.md) covers `kazari init`, which writes the configuration and starts the service, then Docker Compose, the `.deb` and `.rpm` packages and the binary, the preflight check, the first admin and the first publish. The image is published at [`ghcr.io/peterbooker/kazari`](https://github.com/PeterBooker/kazari/pkgs/container/kazari) ([the image](docs/install.md#the-image)).

Two short files configure an instance: `kazari.yaml` names the domain and the DNS provider, and a dotenv file holds the secrets. The [configuration reference](docs/configuration.md) lists every key with its default.

## Connecting an agent

Kazari works with any agent that can use a remote MCP server over Streamable HTTP, whether it runs in the cloud or on your own machine. The server is at `https://mcp.art.example.com/`. A cloud agent adds it as a custom connector and signs in through OAuth; a self-hosted agent takes it in its configuration, with an API key or through OAuth.

[Publish with an agent](https://kazari.io/docs/publish-with-an-agent/) walks through connecting one, and the [MCP server reference](docs/mcp.md) covers the tools, resources and authoring conventions. For agents that read skills, `examples/kazari/SKILL.md` is the skill an instance with the default settings serves.

## CLI

The `kazari` binary is also the client: it publishes and deploys directories, pulls and edits pages, rolls back, shares and retires them. On the server, `sudo kazari admin ...` administers the instance over its socket with no token, and the [dashboard](docs/dashboard.md) does the same from a browser. The [CLI reference](docs/cli.md) covers installing the client, with the install script or the Windows zip, and every command.

In GitHub Actions, the repository is an action that wraps the same commands: it deploys a directory, comments the address on the pull request and retires the page when the pull request closes ([the action](docs/cli.md#github-action)).

## Developing Kazari

[Developing Kazari](docs/development.md) covers running the server from source, the tests and the checks CI runs, building a stamped binary, releasing, and building the website.

## Documentation

The documentation, with guides for publishing with an agent and from code, is published at <https://kazari.io/docs/>. Its reference pages are the files in `docs/`:

| Page                                         | Contents                                                       |
| -------------------------------------------- | -------------------------------------------------------------- |
| [Installing Kazari](docs/install.md)         | `kazari init`, Compose, packages, the binary, the first admin |
| [DNS and certificates](docs/certificates.md) | DNS records, DNS-01 providers, other providers, proxy examples |
| [Configuration](docs/configuration.md)       | YAML keys, `${}` references, dotenv files, overrides, validation |
| [Operating Kazari](docs/ops.md)              | Data layout, backup, upgrades, logs, metrics, tracing, jobs, abuse |
| [Dashboard](docs/dashboard.md)               | The web dashboard: people, pages, views, activity and system   |
| [REST API](docs/api.md)                      | REST reference for the user and admin APIs                     |
| [MCP server](docs/mcp.md)                    | MCP tools, resources, prompt and chunked uploads               |
| [CLI](docs/cli.md)                           | The `kazari` server and client commands                        |
| [Identity and sign-in](docs/identity.md)     | Built-in accounts, OAuth, OpenID Connect providers and provisioning |
| [Comments and review](docs/review.md)        | Comments on a page, inviting a client, agents that answer them  |
| [Page views](docs/views.md)                  | What counts as a view, what is kept, who sees it, share links  |
| [Developing Kazari](docs/development.md)     | Running from source, tests, releases, the website              |

## Status

Kazari is at 1.0. The REST API's wire types, the MCP tools' names and arguments, the error codes, the configuration keys and the audit actions are stable: a change that breaks one of them comes only in a major release ([changelog](CHANGELOG.md)).

## Licence

Kazari is released under the [MIT licence](LICENSE).
