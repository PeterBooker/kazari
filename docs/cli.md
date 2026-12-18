# CLI

The `kazari` binary is both the server and the client. `kazari serve` runs the server and `kazari check` tests its setup ([server commands](#server-commands)); every other command talks to a running instance over the [REST API](api.md).

This page covers installing and setting up the client, the server commands, then every client command with its flags. The artifact commands need the instance's API address and an API key (`kzk_...`); the admin commands need the admin socket on the server's host, or the admin address and a token.

## Usage

Every command has the same shape:

```text
kazari [flags] <command> [arguments] [flags]
```

Flags can come before or after the command and its arguments, so `kazari publish ./site --slug x` and `kazari --json publish --slug x ./site` are the same. `kazari --help` lists the commands, `kazari <command> --help` lists a command's flags, and `kazari help admin keys` does the same for any command.

## Installing the client

On a laptop, the install script puts the latest release into `/usr/local/bin`, after checking it against the release's checksums:

```sh
curl -fsSL https://kazari.io/install.sh | sh
```

`KAZARI_BINDIR=~/.local/bin` before `sh` installs it there instead, without `sudo`. With Go, `go install github.com/PeterBooker/kazari/cmd/kazari@latest` builds it from source. On a server the binary is already there: the package, the archive and the Docker image each carry it ([installing Kazari](install.md)).

### Installing on Windows

Releases after 1.0.0 carry `kazari_<version>_windows_amd64.zip`, which holds `kazari.exe`. Download it from the [releases page](https://github.com/PeterBooker/kazari/releases), unpack it and put `kazari.exe` in a directory on your `PATH`.

To check the download, compare its SHA-256 with its line in the release's `checksums.txt`:

```powershell
Get-FileHash kazari_*_windows_amd64.zip -Algorithm SHA256
```

The Windows build is the client: every command that talks to an instance works. `kazari serve`, `kazari check` and `kazari admin restore-backup` refuse to run, because the server runs on Linux and macOS; on Windows, run it in Docker or WSL. `kazari login` shows the key as you paste it.

## Configuring the client

The client needs two settings: the instance's API address and an API key. You create a key on your [account page](identity.md#the-account-page), `https://<base>/account/`.

### Signing in

To save both settings in the [config file](#the-config-file), run `kazari login` with the API address and paste the key when it asks:

```sh
kazari login --url https://api.art.example.com
```

The command checks the key against the instance before it saves anything, then prints who you are, such as `logged in to https://api.art.example.com as peter (member)`. It writes the file readable by you alone. Without a terminal, it reads the key from the first line of stdin, so `kazari login --url https://api.art.example.com < key.txt` works in a script.

`kazari logout` removes the key from the config file and leaves the URL. The key itself keeps working until you revoke it with [`kazari keys revoke`](#keys).

### Settings

Each setting comes from the first of these that is set: the flag, the environment variable, the config file. The settings are:

| Flag              | Variable              | Config key     | Meaning                                       |
| ----------------- | --------------------- | -------------- | --------------------------------------------- |
| `--url`           | `KAZARI_URL`          | `url`          | User API root, such as `https://api.art.example.com` |
| `--token`         | `KAZARI_TOKEN`        | `token`        | API key (`kzk_...`)                           |
| `--admin-url`     | `KAZARI_ADMIN_URL`    | `admin_url`    | Admin API root, such as `https://admin.art.example.com` |
| `--admin-token`   | `KAZARI_ADMIN_TOKEN`  | `admin_token`  | Admin token, or an admin user's key with the `admin` scope |
| `--admin-socket`  | `KAZARI_ADMIN_SOCKET` | `admin_socket` | Admin socket of a server on this host         |
| `--client-config` |                       |                | Config file path                              |
| `--json`          |                       |                | Print the JSON response instead of text, and API errors as JSON |
| `--timeout`       |                       |                | Give up on a request after this long, such as `5m` |
| `--allow-http`    | `KAZARI_ALLOW_HTTP=1` |                | Send the key to an `http://` URL on another machine |

The client takes a URL as people write it. A URL without a scheme means `https://`, or `http://` for `localhost`, a `*.localhost` name or a loopback address. A trailing `/` or `/v1` is dropped, since the client adds `/v1` itself.

By default, a request has no overall time limit, so a large upload can take as long as it needs, but the server must accept the connection within 10 seconds and start answering within 60. `--timeout` bounds the whole request, over the admin socket too.

Ctrl-C, or `SIGTERM`, stops a command at its request or prompt, and it says what it left behind, such as the files a `pull` had written; a prompt that hides the typing shows it again. A second Ctrl-C ends the command at once.

The client sends a key over plain `http://` only to this machine. For another host it stops with an error that names `--allow-http`, which lets the request through.

When no admin URL is set and the user URL starts with `api.`, the client derives the admin URL as `admin.<base>`. When no admin token is set, the client tries the user token on the admin host.

### The admin socket

On the server's own host, the admin commands need no URL and no token: the server serves the admin API on a Unix socket in its data directory, and the `kazari` command finds it through the server's configuration, from `$KAZARI_CONFIG` or `/etc/kazari/kazari.yaml` with the `kazari.env` beside it, or `$KAZARI_DATA_DIR`, else in `./.data` under `serve --local`. The socket's permissions are the credential, so run the command as the service user or as root (`sudo kazari admin ...`), or inside the container (`docker compose exec kazari kazari admin ...`).

An explicit `--admin-socket` wins over everything, an admin URL with a token wins over a socket that was merely found, and a command that finds neither says so. `admin health` needs no token even over a URL.

### Environment variables and `.env`

The environment variables can also come from a dotenv file you name with `$KAZARI_ENV_FILE`, with one `KEY=VALUE` line each, as for the server:

```sh
# ~/.config/kazari/client.env
KAZARI_URL=https://api.art.example.com
KAZARI_TOKEN=kzk_...
```

```sh
export KAZARI_ENV_FILE=~/.config/kazari/client.env
```

A variable already set in the process environment wins over the file.

The client commands never read `./.env` on their own. The working directory can be a repository someone else wrote, and a URL from a file in it would receive the token in your config file. For the same reason, give `$KAZARI_ENV_FILE` an absolute path: a relative one is looked up in whichever directory you run `kazari` from.

### The config file

The config file is `$XDG_CONFIG_HOME/kazari/config.yaml`, else `~/.config/kazari/config.yaml`, else, on Windows, `%AppData%\kazari\config.yaml`. [`kazari login`](#signing-in) writes it; to write it by hand, use these keys:

```yaml
url: https://api.art.example.com
token: kzk_abcdefgh_...
admin_url: https://admin.art.example.com   # optional
admin_token: ""                            # optional
```

The file is optional unless you name it with `--client-config`. An unknown key in it is an error that lists the known ones, such as `unknown key "api_key" in ~/.config/kazari/config.yaml (known: url, token, admin_url, admin_token, admin_socket)`.

A config file that holds `token` or `admin_token` must be readable by you alone. If other users can read it, the client stops and names the fix, `chmod 600 ~/.config/kazari/config.yaml`.

> [!WARNING]
> A dotenv file holding a token contains a credential too. Make it readable by you alone with `chmod 600`.

## Output and exit codes

By default, commands print short human-readable text on stdout: the result line after a publish, and aligned tables for lists. Notes, warnings and summaries go to stderr, so stdout stays the part to pipe.

For scripts, `--json` prints the API's JSON response instead, pretty-printed. It works as a global flag or after the command:

```sh
kazari --json get q3-report | jq -r '.artifact.published_version'
```

When the server refuses a command, stderr shows `kazari: <code>: <message>`, often followed by a line with the next step. Under `--json`, stderr carries the API's error object instead, on one line:

```json
{"error":{"code":"slug_taken","message":"slug \"q3-report\" is already taken"}}
```

A response that is not the API's, such as a web page or a proxy's error, is never printed. The message says which address answered and that the API usually is `https://api.<base>`.

### Exit codes

The exit code tells the kinds of failure apart, so a script can branch without matching text:

| Exit code | Meaning | API error codes |
| --------- | ------- | --------------- |
| `0` | Success | |
| `1` | Any other failure of the command or the server | |
| `2` | Usage or configuration error, such as a bad flag, a missing URL or token, a missing directory or a bad config file | |
| `3` | Not found | `not_found`, `version_not_found`, `file_not_found` |
| `4` | Conflict | `slug_taken`, `version_conflict`, `published_not_latest`, `anchor_mismatch` |
| `5` | Rate limited, after the retries | `rate_limited` |
| `6` | Not signed in, or not allowed | `unauthorized`, `forbidden` |

For example, a deploy job can tell a conflict from an outage:

```sh
kazari deploy ./dist --slug q3-report
case $? in
  0) echo deployed ;;
  4) echo "someone else published; try again" ;;
  *) exit 1 ;;
esac
```

### Retries

When the server answers `429` or `503`, the client waits as long as its `Retry-After` header says, at most 30 seconds, and tries again, up to two more times. It retries reads, and writes that name the version they expect, such as `update --expected`, which the server refuses rather than repeats. Uploads of a directory are not retried.

## Server commands

`serve`, `check` and `init` read or write the server's configuration rather than the client's, so the flags above do not apply to them, and their help leaves them out.

### serve

```text
kazari serve [--config PATH] [--env-file PATH]
kazari serve --local
```

Runs the server until it is interrupted. `--config` names the configuration file and `--env-file` the dotenv file of secrets; without them, the server looks where [how configuration is loaded](configuration.md#how-configuration-is-loaded) and [the `.env` file](configuration.md#the-env-file) say. An invalid configuration exits with status 2 and lists every problem; any other failure, such as a port in use or a data directory another server holds, exits with status 1.

`--local` runs the preset for your own machine instead, with no DNS, certificate or token: `http://<slug>.kazari.localhost:8080/`, data in `./.data` ([the local preset](configuration.md#the-local-preset)).

To run the server on your own machine:

```sh
kazari serve --local
```

The log ends with a `serving` line that names the addresses and, on a fresh instance, a `no users yet` line with the next step. With built-in accounts, the default without an identity provider, that step is the setup link printed beside it on standard error ([creating the first admin](install.md#creating-the-first-admin)).

### check

```text
kazari check [--config PATH] [--env-file PATH] [--config-only]
kazari check --local [--config-only]
```

Loads the configuration as `serve` would, then checks what the first start depends on: that the data directory is writable, that the base domain, `api.` and a random subdomain resolve to this host, that the DNS provider token can write and remove a TXT record in the zone or, with `tls.dns_provider: self`, that the NS record leads to this server and the resolvers reach it on port 53, that `tls.cert_file` and `tls.key_file` open and cover the base domain, that the listener ports are free, whether a server is listening on the admin socket, and that the identity provider answers discovery. Its first line names the configuration file and the dotenv files read, and an `override` line follows for each key a `KAZARI_*` variable set. It exits with status 2 for an invalid configuration, 1 if a check failed and 0 otherwise.

`check --local` checks the `--local` preset of `serve` in the same way.

`--config-only` stops after loading and validating the configuration, so it runs beside a server that holds the ports and the data directory. It prints the configuration lines (`config`, `env file` and `override`), sends no telemetry, and exits with status 2 for a configuration this binary does not accept, 0 otherwise. The `.deb` and `.rpm` packages run it with the new binary before they restart the server ([upgrading](ops.md#upgrading)).

With an OpenTelemetry endpoint set ([`telemetry.otlp`](configuration.md#telemetryotlp), or `OTEL_EXPORTER_OTLP_ENDPOINT`), it also sends one record of each signal that exports: a span and a log record named `kazari check`, and a gauge `kazari.check`. That tests the protocol, the path, TLS and the headers in one go:

```text
telemetry    ok    http/protobuf https://otlp.example.com/otlp: traces, metrics accepted
```

A refusal names what to fix: `401` and `403` point at `telemetry.otlp.headers`, a refused connection or a certificate error at the endpoint and `ca_file`. The test records stay in the backend like any other. `check` also says, as a `skip` line, when `/metrics` is not served on the public admin host because `telemetry.metrics.token` is empty.

To check a server's setup, run it on the server:

```sh
sudo kazari check
```

It prints one line per check; [checking the setup](install.md#checking-the-setup) shows the output and what each line means.

### init

```text
kazari init [--config PATH] [--base-domain DOMAIN] [--email ADDRESS] [--dns-provider NAME]
            [--dns KEY=VALUE ...] [--systemd | --no-systemd] [--no-check] [--yes] [--force]
```

Writes the server's configuration file and the `kazari.env` beside it from a few answers, runs the checks of `check`, and installs and starts the service under systemd. [Setting up with `kazari init`](install.md#setting-up-with-kazari-init) walks through it. On a terminal it asks for each answer no flag gives; without one, or with `--yes`, it asks nothing and exits with status 2, naming the flag, when an answer is missing or invalid. It exits with status 1 if a check failed and 0 otherwise.

The flags are:

| Flag                     | Answer                                                                                         |
| ------------------------ | ---------------------------------------------------------------------------------------------- |
| `--config PATH`          | The file to write, `/etc/kazari/kazari.yaml` by default; `kazari.env` goes beside it           |
| `--base-domain DOMAIN`   | [`base_domain`](configuration.md#top-level)                                                    |
| `--email ADDRESS`        | [`tls.email`](configuration.md#tls), optional                                                  |
| `--dns-provider NAME`    | [`tls.dns_provider`](certificates.md#providers), or `self`                                     |
| `--dns KEY=VALUE`        | A key of [`tls.dns`](configuration.md#tlsdns), such as `user=apiuser`; repeat it for each key, as a `;` stays in the value |
| `--systemd`              | Install the unit unless one is installed, enable it, and start the service; needs root         |
| `--no-systemd`           | Leave the service alone, without asking                                                        |
| `--no-check`             | Validate the configuration but skip the other checks, such as before the DNS records exist     |
| `--yes`, `-y`            | Ask nothing, as when standard input is not a terminal                                          |
| `--force`                | Replace files that someone edited after a package installed them or `init` wrote them          |

A key of `tls.dns` that `--dns` does not give comes from its variable, such as `KAZARI_TLS_DNS_API_TOKEN` or `KAZARI_TLS_DNS_USER`, which keeps a secret off the command line. A secret key, such as `api_token`, goes in `kazari.env`, and `kazari.yaml` refers to it. On a terminal, the token is read without being shown.

Every answer must arrive in the server's configuration as given, so `kazari init` loads the files it is about to write and refuses, before writing anything, an answer that would not: one with a line break or another control character, or a secret with a `'`.

By default, `kazari init` replaces `kazari.yaml` and `kazari.env` only as a package installed them or as `init` wrote them, so an edited configuration survives a second run. A package's unit is used as it is. `--systemd` refuses when the unit would not start this binary: the unit finds `kazari` in `/usr/local/bin` or `/usr/bin`, so a binary installed elsewhere, such as with `KAZARI_BINDIR`, must be copied there first. When a check fails, `--systemd` enables the service without starting it.

## Artifact commands

The commands in this section use the user URL and token, except `kazari version`, which needs neither.

### publish

```text
kazari publish <dir|file> [--slug <slug>] [--name N] [--description D] [--label L]
               [--visibility public|unlisted|members] [--meta key=value ...] [--review] [--dry-run]
```

Creates an artifact from a directory, or from one file. Without `--slug`, the slug is the directory's or the file's name, lower-cased, with other characters as hyphens: `./Q3 Report` becomes `q3-report`. Without `--visibility`, the artifact gets the instance's default visibility, `serve.default_visibility`.

To publish a directory as a new artifact:

```sh
kazari publish ./site --slug q3-report --name "Q3 report" --meta team=finance
```

The command prints what it sent on stderr, then the result on stdout:

```text
14 files, 312 KiB; skipped: .env (dotfile), logo.png (symlink)
q3-report v1 → https://q3-report.art.example.com/ (pinned: https://q3-report--v1.art.example.com/)
```

The second address serves version 1 whichever version is published later, until newer versions push it past the number the page keeps. When the server finds something that stops the page rendering, such as no `index.html`, it adds a `warning:` line on stderr.

A slug that is already taken fails with `slug_taken`. To publish over an existing artifact, use [`kazari deploy`](#deploy).

#### Publishing one file

To publish a single page, name the file instead of a directory:

```sh
kazari publish ./q3-report.html
```

An HTML file is published as `index.html`, so it opens at the artifact's address. Any other file keeps its name.

#### What is sent

The directory is streamed as a tar.gz bundle of its regular files. A symlink as the directory itself is followed, so `./dist` can point at the build output. These are left out and listed as skipped:

- symlinks inside the directory;
- every file or directory whose name starts with a dot, except `.well-known`;
- files that look like secrets: `*.pem`, `*.key`, `*.p12`, `*.pfx`, `*.kdbx`, `id_rsa*`, `id_ed25519*`, `id_ecdsa*`, `credentials*`, and any file that contains a Kazari API key.

A missing directory is a usage error with exit code 2.

#### Leaving files out

To leave more files out, list them in a `.kazariignore` file at the top of the directory, in the style of `.gitignore`:

```text
# build leftovers
*.map
node_modules/
/drafts/
docs/**/draft-*
!.htaccess
```

A pattern without a `/` matches a name at any depth, a leading `/` or a `/` inside anchors it at the top, a trailing `/` matches directories only, and `**` matches any number of directories. A line starting with `!` sends what the lines above, or the rules in [what is sent](#what-is-sent), leave out, such as a dotfile the site needs. The last matching line wins. A line that is not a valid pattern, such as one with an unclosed `[`, fails the command instead of matching nothing.

#### Checking before you publish

To see what would be sent without sending anything, add `--dry-run`:

```sh
kazari publish ./site --slug q3-report --dry-run
```

It prints one line per file sent or skipped and needs no URL or key. With `--json`, it prints the list as JSON.

#### Turning review on

By default a new artifact has review off, and its page is served with no comments. To let people [comment](#comments) on the page from the start, add `--review`:

```sh
kazari publish ./site --slug q3-report --review
```

The page then shows the comment layer to everyone who can open it, which on a `public` or `unlisted` page is anyone who has its address ([Comments and review](review.md#how-review-works)). [`kazari update`](#update) turns review on or off later.

### deploy

```text
kazari deploy <dir|file> [--slug <slug>] [--base N] [--stage] [--name N] [--description D] [--label L]
              [--visibility public|unlisted|members] [--meta key=value ...] [--review | --no-review]
              [--dry-run]
```

Makes an artifact match a directory, which is what a redeploy needs. If the slug does not exist, `deploy` creates it as `publish` would. If it does, `deploy` adds a version that holds exactly the directory's files: files that are gone from the directory are deleted from the new version, so a build's old hashed assets do not pile up.

To deploy a build, the first time and every time after:

```sh
kazari deploy ./dist --slug q3-report --label "numbers fixed"
```

A deploy onto an existing artifact sends only what changed. Each file is read once, for its checksum and the secret check, and a file whose path and content match the base version's stays as it is without being sent. The new version holds it all the same.

The summary counts what was sent, then the files left unchanged and the files removed, such as `3 files, 12 KiB; 11 unchanged; removed: assets/index-3fa0c2.js`. When nothing changed, the smallest file is sent all the same, so the server answers as it does for any deploy: when the files equal the latest version's, no version is added and stderr says `no changes: version 5 is already this content`.

`--review` and `--no-review` turn [review](#turning-review-on) on and off. Without either, a new artifact has review off, and an existing one keeps the setting it has.

The slug, what is sent, `.kazariignore` and `--dry-run` work as for [`publish`](#publish). With `--dry-run`, the lines also list the files left unchanged and the files the new version would delete. A file that changes on disk after the deploy has checked it fails the deploy, which nothing then publishes; run it again.

`deploy` fails with `version_conflict` if someone else published between its read and its write. After a [rollback](#rollback), or while a version is staged, it needs `--base` or `--stage` to say which version to build on, and the error prints the commands to choose from.

#### Staging a deploy

To put a build where reviewers who sign in can see it, without changing the page everyone else sees, add `--stage`:

```sh
kazari deploy ./dist --slug q3-report --stage
# prints q3-report v6 staged → https://q3-report--v6.art.example.com/ (members only; https://q3-report.art.example.com/ serves v5 until kazari rollback q3-report 6)
```

The version opens at its pinned address only for people signed in to the instance, and for a [share link](#share) made with `--version`. A staged deploy builds on the latest version, so the next `--stage` carries on from it, and [`kazari rollback`](#rollback) with its number makes it live. `--stage` needs an existing artifact: a new one is always published as version 1. [Staging a version](api.md#staging-a-version) has the full rules.

`publish --update` is the same command under its old name.

### import

```text
kazari import <url> --slug <slug> [--name N] [--description D] [--label L]
               [--visibility public|unlisted|members] [--meta key=value ...] [--review] [--keep-scripts]
```

Copies a web page into a new artifact and prints its URL. The server fetches the page with its stylesheets, fonts and images, stores them under `assets/`, points links at the source site and removes the page's scripts; `--keep-scripts` keeps them. Without `--name` and `--description`, the page's title and meta description are used. `--review` turns [review](#turning-review-on) on for the copy, as it does for `publish`.

To copy a page as the starting point for a campaign site:

```sh
kazari import https://www.example.com/ --slug fundraiser
```

The command prints the artifact's address, then what the copy holds: how many files came from the source, which resources stayed remote and why, and any notes, such as a page that renders with JavaScript. With `--json` it prints the publish result, whose `import` field [the API reference](api.md#importing-a-web-page) describes.

A page behind a login or bot protection fails with `fetch_failed`. Save it from a browser instead and publish the files with `kazari publish`.

### update

```text
kazari update <slug> [dir] [--label L] [--expected N] [--base N] [--stage] [--keep-stale] [--dry-run]
              [--name N] [--description D] [--meta key=value ...] [--review | --no-review]
              [--delete path ...]
```

Adds files from a directory as a new version, changes fields, or both.

Files in `dir` are added, or replace the files at the same paths. Files you do not send are **kept**: remove them with `--delete path`, or use [`kazari deploy`](#deploy) to make the artifact match the directory. Without a directory, `update` changes only the fields you name.

`--expected N` fails with `version_conflict` unless `N` is the latest version. After a [rollback](#rollback), `--base N` names the version to build on. `--stage` adds the version without publishing it, as [`deploy --stage`](#staging-a-deploy) does. A new version clears the stale mark unless you give `--keep-stale`. `--dry-run` lists what would be sent and deleted.

To add files, change fields or delete a file:

```sh
# add the files in ./site as a new version, if version 2 is still the latest
kazari update q3-report ./site --label "add appendix" --expected 2

# change fields only
kazari update q3-report --name "Q3 report (final)" --meta status=final

# turn review on, so people can comment on the page
kazari update q3-report --review

# delete one file
kazari update q3-report --delete drafts/notes.html
```

`--meta key=` sets an empty value. The CLI cannot delete a metadata key; send `null` through [`PATCH /artifacts/{slug}`](api.md#change-fields-patch-artifactsslug) instead.

`--review` shows the comment layer on the page, to everyone who can open it, and `--no-review` takes it off and keeps the threads. Alone, either adds no version. [Turning review on](review.md#turning-review-on) says who can then comment.

### files ls

```text
kazari files ls <slug> [--version N]
```

Lists the files of the published version, or of version `N`, with their size, type and hash.

To see what version 1 held:

```sh
kazari files ls q3-report --version 1
```

### files cat

```text
kazari files cat <slug> <path> [--version N] [--anchors]
```

Writes one file of the published version, or of version `N`, to stdout. `--anchors` prefixes every line of a text file with its anchor (`12:3fa0|`), which `edit --start`, `--end`, `--after` and `--before` take.

To save version 1 of a page:

```sh
kazari files cat q3-report index.html --version 1 > old-index.html
```

### pull

```text
kazari pull <slug> [dir|-] [--version N] [--force]
```

Writes the files of the published version, or of version `N`, to a directory, to change them locally and [`deploy`](#deploy) the directory again. The directory defaults to `./<slug>`, so `kazari pull q3-report` and `kazari deploy q3-report` work on the same files. It must be empty or not exist yet.

To edit the published page locally and publish the result:

```sh
kazari pull q3-report
kazari deploy q3-report --label "fix chart"
```

It prints `pulled version 5 of q3-report to q3-report: 14 files, 312 KiB`. A staged version can be pulled by its number. The files of an unpublished or soft-deleted artifact can be pulled by the same people who can [read them](api.md#read-a-file-get-artifactsslugfilespath).

`--force` writes into a directory that is not empty: the files the version holds replace those at the same paths, and other files stay. A symlink on the way to a pulled path stops the pull instead of being written through.

If the version holds files that `deploy` would leave out, such as dotfiles or names that look like secrets, stderr lists them. A mirrored deploy would delete them from the artifact, so list them with `!` in `.kazariignore` to keep sending them ([what is sent](#what-is-sent)).

To write the archive to standard output instead, as `tar.gz`, pass `-`:

```sh
kazari pull q3-report - > q3-report.tar.gz
```

### edit

```text
kazari edit <slug> <path> --old TEXT --new TEXT [--all] [--expected N] [--label L] [--stage] [--keep-stale]
kazari edit <slug> <path> --start ANCHOR [--end ANCHOR] --new TEXT [flags]
kazari edit <slug> <path> --after ANCHOR | --before ANCHOR --new TEXT [flags]
kazari edit <slug> <path> --edits FILE [flags]
```

Changes text in one file of the latest version and publishes the result as a new version. Every other file carries over. After a [rollback](#rollback), `--base N` names the version whose file to change, and `--stage` adds the new version without publishing it, as [`deploy --stage`](#staging-a-deploy) does. The same operation is [`POST /artifacts/{slug}/edit`](api.md#edit-a-file-post-artifactsslugedit) in the REST API and [`edit_file`](mcp.md#editing-files) over MCP.

`--expected N` fails unless the latest version is `N`. The command prints the new version and its address, then one line per edit with where it landed and how it matched.

#### Replacing text

`--old` must match the file once, or everywhere with `--all`. When it does not match exactly, it matches as a [text edit](mcp.md#text-edits) does, ignoring whitespace.

To change a heading:

```sh
kazari edit q3-report index.html --old "<h1>Q3 report</h1>" --new "<h1>Q4 report</h1>"
```

It prints:

```text
https://q3-report.art.example.com/
edit 1: lines 12-12 (exact)
```

#### Replacing lines by anchor

`--start` and `--end` replace whole lines, named by the anchors that `files cat --anchors` prints. `--new ""` deletes them.

To delete two paragraphs, first find their anchors:

```sh
kazari files cat q3-report index.html --anchors | sed -n 20,22p
```

It prints:

```text
20:7c1e|    <p>Revenue grew.</p>
21:e03a|    <p>Costs fell.</p>
22:41b9|  </main>
```

Then replace lines 20 to 21 with nothing:

```sh
kazari edit q3-report index.html --start 20:7c1e --end 21:e03a --new ""
```

It prints:

```text
https://q3-report.art.example.com/
edit 1: removed at line 20 (anchor)
```

#### Inserting lines

`--after` and `--before` insert `--new` as new lines next to the line with that anchor, which stays as it is. To add a paragraph after line 21:

```sh
kazari edit q3-report index.html --after 21:e03a --new "    <p>Margins held.</p>"
```

It prints:

```text
q3-report v4 → https://q3-report.art.example.com/ (pinned: https://q3-report--v4.art.example.com/)
edit 1: lines 22-22 (anchor)
```

#### Several edits at once

`--edits` reads a JSON array of edits from a file, or from stdin with `-`. Each edit is `{"old_text", "new_text", "replace_all"}`, `{"start", "end", "new_text"}`, or `{"after", "new_text"}` or `{"before", "new_text"}`.

### get

```text
kazari get <slug> [--files]
```

Shows the record and its versions, with the published one marked `*` and [staged ones](#staging-a-deploy) marked `staged`. The record has the line `review: on` while the artifact's [review](review.md#how-review-works) is on, and a `comments` line counts the open threads when there are any. `--files` adds file lists for the newest versions, one [page of files](api.md#get-an-artifact-get-artifactsslug), and says where it stopped; older ones are on the API's [next page](api.md#get-an-artifact-get-artifactsslug).

To see the newest versions' files:

```sh
kazari get q3-report --files
```

### list

```text
kazari list [--mine created|updated|any] [--meta key=value ...] [--search TEXT]
            [--visibility public|unlisted|members|unpublished] [--stale include|exclude|only]
            [--deleted include|exclude|only] [--limit N] [--cursor C] [--all]
```

Lists the artifacts you can see, newest-updated first. Flags you leave out take the server's defaults: no `--mine` filter, stale artifacts included, deleted ones excluded, and 50 per page.

The `COMMENTS` column counts each artifact's open threads of [comments](#comments), with `-` for none and for a key without `artifacts:review`.

`--search` keeps the artifacts with the text in their slug or name, ignoring the case of ASCII letters. `--visibility` keeps those with that visibility; `unpublished` means the ones taken offline.

When more pages exist, stderr prints the next `--cursor`. `--all` follows the cursors and prints everything.

To list the stale artifacts you created or updated, or every artifact with the metadata `team=finance`:

```sh
kazari list --mine any --stale only
kazari list --meta team=finance --all
```

An admin sees every artifact, with its owner, through `kazari admin artifacts list`, which takes the same flags plus `--owner` for one user's ([admin commands](#admin-commands)).

### rollback

```text
kazari rollback <slug> <version>
```

Serves an existing version again. It moves a pointer rather than copying anything, so it can also move forward to a newer version, such as a [staged one](#staging-a-deploy).

To serve version 1 again:

```sh
kazari rollback q3-report 1
```

The command prints `q3-report now serves version 1:` and the address.

While an earlier version is published, `update`, `deploy` and `edit` need `--base` to say which version they build on: the published one, to change what is served, or the latest, to carry on from it. Without it they fail with `published_not_latest`, so the next change does not quietly undo the rollback, unless it is staged with `--stage`. Publishing the latest version again lifts this.

With `--base`, a change whose files come to equal the latest version's adds no version. Unless it is staged, it publishes the latest version and prints the same line as any publish.

### versions

```text
kazari versions rm <slug> <version>...
kazari versions prune <slug> --keep N [--dry-run]
```

Deletes versions for good, to free the quota they take: every version counts in full, so a page edited often fills its owner's quota. Neither command deletes the published version or the latest one. Deleting versions of an artifact you do not own needs a key with `artifacts:delete`.

To keep the 20 newest versions and delete the rest, check first, then prune:

```sh
kazari versions prune q3-report --keep 20 --dry-run
# prints would delete versions 1, 2, 3 of q3-report
kazari versions prune q3-report --keep 20
```

A prune also keeps the published version and staged versions newer than it, however old. To delete particular versions instead, name them:

```sh
kazari versions rm q3-report 4 7
```

Each deleted version's address answers `410`, or `404` on a `members` page, and the next `gc` removes the files no other version holds. You rarely need to prune by hand: each new version already deletes those past the instance's [`lifecycle.keep_versions`](configuration.md#lifecycle). To keep a different number of one page, set its metadata: `kazari update q3-report --meta kazari.keep_versions=20`. [Deleting versions](api.md#delete-a-version-delete-artifactsslugversionsn) in the API reference has the full rules.

### visibility

```text
kazari visibility <slug> public|unlisted|members|private|unpublished
```

Sets who can see the artifact. The values are:

- `public`: appears in everyone's listings and is served to anyone with the URL.
- `unlisted`: served to anyone with the URL, but left out of other people's listings.
- `members`: opens only for people who sign in to the instance in their browser, and for holders of a [share link](#share).
- `private`: opens only for its owner and admins after they sign in, and is left out of everyone else's listings. No share link opens it, and other members cannot change it.
- `unpublished`: offline (`404`), with nothing deleted. Setting any of the other four brings the page back.

To make a page members-only:

```sh
kazari visibility q3-report members
```

The command prints `q3-report is now members`.

### lock, unlock

```text
kazari lock <slug>
kazari unlock <slug>
```

`lock` lets only the artifact's owner and admins change it, even when the instance's [write policy](configuration.md#auth) is `shared`. Other members can still open it as its visibility allows. `unlock` lets every writer change it again. Only the owner or an admin can run either, and the key needs `artifacts:share`.

To keep a finished report as it is:

```sh
kazari lock q3-report
```

The command prints `q3-report is locked: only its owner and admins can change it`, and `kazari get` shows the artifact as locked.

### share

```text
kazari share create <slug> [--label L] [--expires 14d] [--password] [--comment] [--version N]
kazari share list <slug>
kazari share revoke <slug> <prefix>
```

`create` prints a URL that opens a `members` artifact without signing in, for someone outside the instance. The link works until it expires or is revoked, and disabling the user who created it revokes it. `--expires` takes a duration such as `72h` or `14d`; without it, and at most, a link lasts the [share link lifetime](configuration.md#share-link-lifetime).

The URL holds the link's secret and is printed only this once. It goes to stdout while the prefix and expiry go to stderr, so `kazari share create q3-report --label "Acme" | pbcopy` copies only the URL.

To have the link ask for a password before it opens the page, add `--password`. On a terminal the command asks for it twice without showing it; otherwise it reads the first line of stdin, as in `kazari share create q3-report --password < password.txt`. The password is never an argument, so it stays out of the shell's history.

To collect feedback on a `members` page from someone outside the instance, add `--comment`. The link then opens the page with its comments, and the holder [comments](review.md#inviting-someone-outside-the-instance) under a name they type. The artifact must have review on: otherwise the command fails with `review is off for q3-report`, and `kazari update q3-report --review` turns it on.

`--version` names a version, which the link opens even while it is staged, so a client can comment on a change before it is published:

```sh
kazari share create q3-report --label "Acme" --comment --version 5
```

`list` shows each link's prefix, label, creator, expiry, uses, whether it has a password, whether its holder may comment, the version it names and its state (`active`, `expired` or `revoked`), never its URL. `revoke` ends a link at once.

To make a page members-only, share it with a reviewer for two weeks, then end the link:

```sh
kazari visibility q3-report members
kazari share create q3-report --label "Acme review" --expires 14d
kazari share revoke q3-report ab2cd3ef
```

### comments

```text
kazari comments list <slug> [--status open|resolved|all] [--version N] [--path P] [--limit N] [--cursor C] [--all] [--claim]
kazari comments show <slug> <thread>
kazari comments add <slug> (--thread N | --path P [--quote TEXT] [--version N]) -m TEXT [--resolve] [--agent] [--idempotency-key K]
kazari comments resolve <slug> <thread>... [--reopen | --release] [--version N] [--agent]
kazari comments inbox [--limit N] [--cursor C] [--all]
```

These commands read and answer the [comments](api.md#comments) on an artifact; [Comments and review](review.md) is the guide. They need a key with `artifacts:review`, which a key issued before that scope existed does not hold.

People write comments on the page itself while the artifact's review is on, which [`kazari update --review`](#update) turns on. These commands work whether it is on or off.

`list` prints one line a thread, the open ones by default: its number, its state, the version and file it was written on, what it points at, who wrote the first comment and its first words. An open thread whose words the newest version no longer holds as written says so, as `open, moved in v5` or `open, gone in v5`. The count of the artifact's open threads goes to stderr. For example:

```sh
kazari comments list q3-report
```

It prints:

```text
THREAD  STATE  VERSION  PATH          ON               BY                        COMMENTS  CLAIM  FIRST COMMENT
#3      open   v4       pricing.html  "billed yearly"  Ana (guest, Acme review)  1         -      Is this per seat or per team?
```

`show` prints one thread with every comment, and who resolved or reopened it:

```sh
kazari comments show q3-report 3
```

`add` writes a comment. To reply to a thread, name it with `--thread`, and add `--resolve` to resolve it in the same step:

```sh
kazari comments add q3-report --thread 3 -m "Per seat. The heading says so now." --resolve
```

To open a thread, name the file with `--path`. `--quote` gives the words of the page the comment is about, as the page shows them, and without it the comment is about the whole file. `--version` names the version, which is the published one by default:

```sh
kazari comments add q3-report --path pricing.html --quote "billed yearly" -m "Should this say per seat?"
```

`-m` is short for `--body`, and `-m -` reads the comment from stdin. `--agent` stores the comment as written by an agent with this key and not by you, for a script or an agent that uses the CLI. `--idempotency-key` makes a second run with the same key write nothing.

`resolve` resolves the threads named, in the latest version or in `--version`. `--reopen` opens them again:

```sh
kazari comments resolve q3-report 3 4
kazari comments resolve q3-report 4 --reopen
```

`list --claim` claims the open threads it lists for this key, so that another key's reply or resolve is refused with `thread_claimed` until the claim runs out, after `review.claim_ttl`. `resolve --release` gives the claims up without resolving.

`inbox` lists the open threads on every artifact you own, created or updated, the thread with the newest comment first.

### views

```text
kazari views [<slug>] [--days N] [--instance]
```

`views` prints how often the pages you own were opened: the totals, the most viewed pages and each day with views. Name a page to see its own numbers, its most viewed files, the share links it was opened through, the versions viewed and the sites that sent readers:

```sh
kazari views q3-report --days 7
```

`--days` defaults to 30, or to the days of `analytics.retention` when that is shorter. `--instance` covers every page of the instance, and needs an admin's key with the `admin` scope. Only a page's owner and the admins see its views, and only admins see the members who opened it. With analytics off, the command fails with `analytics is off on this instance` ([page views](views.md)).

### stale, unstale

```text
kazari stale <slug> [--grace 72h]
kazari unstale <slug>
```

`stale` starts the grace period after which the artifact is soft-deleted, and the page keeps serving meanwhile. `--grace` is a duration such as `72h`, `3d` or `2w`; without it, the server's `lifecycle.default_grace` applies. `unstale` cancels the grace period. A key without `artifacts:delete` can mark only its own user's artifacts stale.

To retire a page in three days:

```sh
kazari stale q3-report --grace 3d
```

The command prints when the artifact became stale and when it expires.

### rm

```text
kazari rm <slug> [--hard [--yes]]
```

Soft-deletes an artifact, which stays restorable until the retention period ends. `--hard` purges it now. Both need a key with the `artifacts:delete` scope.

On a terminal, `--hard` asks you to type the slug before it purges. Without a terminal, as in a script, it needs `--yes` instead.

To delete a page:

```sh
kazari rm q3-report
```

The command prints `deleted q3-report`, or `purged q3-report` with `--hard`.

> [!WARNING]
> `--hard` cannot be undone: it purges the artifact at once, with no retention period.

A deleted artifact keeps its slug. Publishing to the slug fails with `slug_taken`, and the message says to restore it with `kazari restore`. A purged artifact keeps its slug for a while longer, and the message names the day it is free again.

### restore

```text
kazari restore <slug>
```

Restores a soft-deleted artifact, which serves again at its address. A purged artifact cannot be restored, and the command fails with the server's error.

To bring a deleted page back:

```sh
kazari restore q3-report
```

The command prints `restored q3-report:` and the page's address. `kazari list --deleted only` shows what can still be restored.

### skill

```text
kazari skill
```

Prints the instance's Agent Skill: a `SKILL.md` generated from its configuration, with the MCP workflow, authoring conventions, limits and error recipes.

To install it for Claude Code:

```sh
mkdir -p ~/.claude/skills/kazari && kazari skill > ~/.claude/skills/kazari/SKILL.md
```

### keys

```text
kazari keys [list]
kazari keys issue [--label L] [--scopes a,b] [--slugs a,b] [--expires 90d]
kazari keys rotate <prefix> [--overlap 24h]
kazari keys revoke <prefix>
```

Lists, issues, rotates and revokes your own API keys. `kazari keys list`, or `kazari keys` alone, lists them: prefix, label, scopes, slug patterns, the key each was issued with, created, last used, expiry, revocation and rotation.

The key in `--token` bounds the other three commands. It issues, rotates or revokes only a key that holds no scope it lacks and reaches no artifact it does not. [Your own keys](api.md#your-own-keys-mekeys) has the rules in full.

To issue a key for an agent that keeps the weekly reports current, for 90 days:

```sh
kazari keys issue --label weekly-report --scopes artifacts:read,artifacts:write \
  --slugs 'weekly-*' --expires 90d
```

The key is printed once on stdout, and a line describing it on stderr. Without `--scopes`, `--slugs` or `--expires`, the new key gets the scopes, restriction and expiry of the key that issues it.

- `--slugs`: a comma-separated list of [slug patterns](api.md#restricted-credentials) the key is restricted to: an exact slug, or a prefix ending in `*`. Quote the value, so the shell leaves `*` alone.
- `--expires`: a lifetime such as `720h` or `90d`.

To replace a key, rotate it:

```sh
kazari keys rotate abcdefgh --overlap 24h
```

`rotate` prints a new key with the same label, scopes, restriction and lifetime. The old key keeps working for `--overlap`, the [overlap](api.md#rotate-a-key-post-mekeysprefixrotate) of the rotation; `--overlap 0` ends it at once. The new key expires no later than the key in `--token`, so a key that rotates itself gets a new secret and no more time.

A key is rotated once. `keys list` shows under `ROTATED` when a key was rotated, also after it has ended. While the old key is in its overlap, rotating it again fails with `key_rotated`: rotate the key that replaced it, which has the same label and was created at that time.

`revoke` ends a key at once, with every key that was issued with it and every OAuth connection approved with one of them.

A person holds 50 live keys at most. At that number, `issue` fails with `too_many_keys` until a key is revoked or expires. `rotate` still works, because the key it replaces does not count against the limit.

The [account page](identity.md#the-account-page) does the same from a browser, with no key in hand.

### ci-key

```text
kazari ci-key [--token-env KAZARI_ID_TOKEN]
```

Prints an API key that lasts the CI job it runs in, in exchange for the job's OIDC token. It needs `KAZARI_URL` and no token, and works for a repository that an admin has made a [trusted publisher](identity.md#publishing-from-ci-without-a-stored-key).

To use the key for the rest of a job:

```sh
export KAZARI_TOKEN=$(kazari ci-key)
kazari deploy ./dist --slug site-pr-42
```

On GitHub Actions, the command asks the runner for the token itself, which needs the job permission `id-token: write`, and masks the key in the job's log. Elsewhere it reads the token from the variable `--token-env` names, by default `KAZARI_ID_TOKEN`. The token's audience must be the API's address without a path, such as `https://api.art.example.com`.

A token that Kazari refuses exits with code `6`, and the message says why, such as `no publisher names the repository acme/site`. With `--json`, the command prints the issued key as [`POST /ci/key`](api.md#a-key-for-a-ci-job-post-cikey) returns it.

### me, version

These two commands print information about you and this binary:

```text
kazari me        # handle, role, scopes, credential source, slug patterns, expiry, storage used of quota
kazari version   # version, commit, the commit's date and Go version of this binary
```

An admin whose key lacks the `admin` scope sees `role: admin (this key has no admin scope)`: the key acts as a member's.

## GitHub Action

The repository is also a GitHub Action that wraps the client for a workflow: it installs the CLI, runs [`deploy`](#deploy), posts the page's address as a pull request comment and a commit status, and runs [`stale`](#stale-unstale) when the pull request closes. [Deploying previews from GitHub Actions](publish-from-code.md#deploying-previews-from-github-actions) has a whole workflow.

To deploy a directory from a job:

```yaml
- uses: PeterBooker/kazari@1.1.0
  with:
    url: https://api.art.example.com
    token: ${{ secrets.KAZARI_TOKEN }}
    dir: ./dist
```

The action runs on Linux and macOS runners, and uses `gh` and `jq`, which GitHub's runners have; a job in a container needs both in its image. What it does depends on the event:

- On a `pull_request` event, it deploys the directory. It then creates or updates one comment on the pull request with the address, and sets the status `kazari / <slug>` on the pull request's last commit. A page that went to the bin after its pull request closed is restored first.
- On a `pull_request` event of type `reopened`, it also ends the page's grace period.
- On a `pull_request` event of type `closed`, it marks the page stale, with `grace` as the grace period, and says so in the comment. A pull request that never deployed has nothing to retire, and the step succeeds.
- On any other event, such as `push`, it deploys and sets the commit status. It needs `slug` then.

The comment needs the job permission `pull-requests: write`, and the status `statuses: write`. Without one, the step warns and still deploys.

The action takes these inputs:

| Input | Default | Meaning |
| ----- | ------- | ------- |
| `url` | | The instance's API address, such as `https://api.art.example.com`. Required. |
| `token` | | An API key of the instance, from a secret. Without it, the action gets a key for the job ([deploying without a stored key](#deploying-without-a-stored-key)). |
| `dir` | `.` | The directory to deploy. |
| `slug` | `<repository>-pr-<number>` on a pull request | The artifact's slug. Required on every other event. |
| `visibility` | | `public`, `unlisted` or `members`. Without it, an existing page keeps its visibility and a new one takes the instance's default. |
| `label` | The commit's short hash | A note on the version. |
| `grace` | `3d` | How long the page stays up after its pull request closes. |
| `comment` | `true` | Whether to comment on the pull request. |
| `status` | `true` | Whether to set the commit status. |
| `version` | The release the action is pinned to | The release of the CLI to install. Pinned to a commit, the action installs the release that commit follows. |
| `github-token` | The job's token | The token that posts the comment and the status. |

It sets these outputs for later steps:

| Output | Meaning |
| ------ | ------- |
| `slug` | The artifact's slug. |
| `url` | The page's address. |
| `version` | The number of the version the run published. |
| `version-url` | The pinned address of that version. |

A warning from the publish, such as a file the page refers to that is missing, shows as a warning on the workflow run.

### Deploying without a stored key

For a repository that an admin has made a [trusted publisher](identity.md#publishing-from-ci-without-a-stored-key), the action needs no `token`. Give the job the permission `id-token: write` and leave the input out:

```yaml
permissions:
  contents: read
  id-token: write
  pull-requests: write
  statuses: write
steps:
  - uses: PeterBooker/kazari@1.1.0
    with:
      url: https://api.art.example.com
      dir: ./dist
```

The action runs [`ci-key`](#ci-key) and uses the key it prints for every command of the step, masked in the job's log. The key works only for the publisher's slugs, so the slug the action deploys to, `<repository>-pr-<number>` by default, must match one of them.

With neither a `token` nor the permission, the step fails and says so. A pull request from a fork gets neither. A repository that is not a trusted publisher fails with the exit code and the reason `ci-key` gives ([when a job is refused](identity.md#when-a-job-is-refused)).

## Admin commands

Admin commands manage users, invites, keys, trusted publishers, identities, OAuth grants, artifacts and the server, and read the audit log and page views. On the server's host they use [the admin socket](#the-admin-socket) and need no token; elsewhere they use the admin URL and token from [configuring the client](#configuring-the-client). `admin health` needs no token either way.

The [dashboard](dashboard.md) does the same from a browser: it has no task that these commands lack.

| Command                                                                 | Does                                                        |
| ----------------------------------------------------------------------- | ----------------------------------------------------------- |
| `admin users list`                                                      | List users with usage, quota, state (`active`, `invited`, `refused` or `disabled`) and last activity |
| `admin users show <handle>`                                             | One user: whether a password is set, passkeys, unused recovery codes, live keys, browser sessions, last activity and a refusal by the [identity check](identity.md#checking-people-at-the-identity-provider) |
| `admin users create <handle> [--email E] [--name N] [--role member\|admin] [--quota 500MiB]` | Create a user                        |
| `admin users invite <handle> [--email E] [--name N] [--role R] [--quota Q] [--replace]` | Create a user and print the link that lets them set a password; `--replace` prints a new link for an existing user |
| `admin users reset-password <handle> [--revoke-all]`                    | Print a link that lets a user set a new password            |
| `admin users sign-out <handle>`                                         | End every browser session of a user; keys and connected apps stay |
| `admin users update <handle> [--disable\|--enable] [--role R] [--quota Q] [--email E] [--name N]` | Change a user; `--disable` also revokes every key, OAuth grant and share link they created, and their unused invite and reset links |
| `admin users transfer <handle> <owner>`                                 | Give every artifact a user owns to another user             |
| `admin invites list`                                                    | List the invite, reset and setup links that still work      |
| `admin invites revoke <id>`                                             | End a link before it is used                                |
| `admin setup-link`                                                      | Print a link that creates the first admin of a fresh instance |
| `admin publishers list`                                                 | List the trusted publishers, with their conditions and when a job last used each |
| `admin publishers add <repository> --user <handle> --slugs a,b [--issuer github] [--ref refs/heads/main] [--environment production] [--scopes a,b] [--ttl 1h]` | Let the CI jobs of a repository publish those slugs as that user; `--ref` and `--environment` admit only the jobs on that ref or in that environment |
| `admin publishers remove <id>`                                          | Remove a trusted publisher                                  |
| `admin keys list <handle>`                                              | List a user's keys                                          |
| `admin keys issue <handle> [--label L] [--scopes a,b] [--slugs a,b] [--expires 90d]` | Issue a key; prints the key once on stdout     |
| `admin keys rotate <handle> <prefix> [--overlap 24h]`                   | Replace a key with a new one; prints the new key once       |
| `admin keys revoke <handle> <prefix>`                                   | Revoke a key and every key issued with it                   |
| `admin identities list <handle>`                                        | List the identities a user signs in with at the identity provider |
| `admin identities link <handle> --issuer URL --subject SUB [--email E]` | Link an identity to a user, moving it from any other user   |
| `admin identities unlink <handle> --issuer URL --subject SUB`           | Remove one of a user's identities                           |
| `admin grants list <handle>`                                            | List a user's OAuth grants                                  |
| `admin grants revoke <id>`                                              | Revoke an OAuth grant                                       |
| `admin artifacts list [list flags] [--owner H]`                         | Every artifact with its owner; same flags as `list`, plus `--owner` for one user's |
| `admin transfer <slug> <handle>`                                        | Give an artifact to another user                            |
| `admin hide <slug>`                                                     | Unpublish an artifact (abuse response)                      |
| `admin settings`                                                        | Effective server configuration, secrets redacted, with where each value that is not a default was set |
| `admin jobs list`                                                       | Scheduler jobs: interval, last and next run, last error     |
| `admin jobs run <name>`                                                 | Run a job now and wait for it                               |
| `admin audit [--since T] [--until T] [--slug S] [--actor H] [--subject H] [--action A ...] [--limit N] [--cursor C]` | Audit log, newest first                |
| `admin views [<slug>] [--days N]`                                       | Page views of the instance, or of one artifact with its files and the members who opened it; `--days` defaults to 30, or the retention when shorter |
| `admin backup <dir> [--no-certs] [--update]`                            | Write a backup of the database and every blob into a directory, or as tar to standard output with `-`; `--update` brings an earlier backup's directory up to date |
| `admin restore-backup <backup> [--data-dir PATH] [--force]`             | Restore a backup directory, an archive file, with `-` an archive on standard input, or a database copy from `pre-migrate/` into the data directory of a stopped server on this host |
| `admin verify-backup <backup>`                                          | Check a backup directory, an archive file, or with `-` an archive on standard input, without restoring it; exits 1 when it is damaged |
| `admin ready [--fresh]`                                                 | Check the running server is set up correctly; exits 1 when a check fails. Also says when a newer release is known |
| `admin health`                                                          | Server status and version                                   |

### Flag values

The admin flags take these values:

- `--quota`: a whole number of bytes, or with a unit as the configuration writes sizes (`B`, `KiB` to `TiB`, `KB` to `TB`), such as `500MiB` or `2GB`; `0` means unlimited. A new user's quota defaults to `limits.default_user_quota`.
- `--name`: the person's display name, such as `"Ana Lima"`. On `users update`, `--name ""` clears it. A name is kept on one line: runs of white space, line breaks included, become one space, control and format characters are dropped, and it is cut to 200 characters.
- `--scopes`: a comma-separated list from `artifacts:read`, `artifacts:write`, `artifacts:share`, `artifacts:review`, `artifacts:delete` and `admin`, which only admin users can hold. By default, a key gets the five artifact scopes.
- `--slugs`: a comma-separated list of [slug patterns](api.md#restricted-credentials) that restricts the key to some artifacts, such as `'weekly-*'`. By default, a key is not restricted.
- `--expires`: a lifetime such as `720h` or `90d`. By default, a key never expires, or gets `auth.tokens.max_key_ttl` when that is set.
- `--overlap`: how long a rotated key keeps working, such as `24h` or `0`, within the [overlap](api.md#rotate-a-key-post-mekeysprefixrotate) a rotation allows.
- `--since` and `--until`: an RFC 3339 time, or a duration meaning "that long ago", such as `24h`, `3d` or `2w`. `--until` leaves out events at or after its time.
- `--action`: an exact action such as `key.issue`, or a prefix ending in a dot such as `artifact.`. Repeat it to match several.

For example, to create a user with a 1 GiB quota, issue a CI key valid for 90 days, run the sweep job, then read the last day's audit entries for one artifact:

```sh
kazari admin users create ana --email ana@example.com --quota 1GiB
kazari admin keys issue ana --label ci --scopes artifacts:read,artifacts:write --expires 90d
kazari admin jobs run sweep
kazari admin audit --since 24h --slug q3-report
```

### Page views

To see how often pages were opened in the last 30 days, run `admin views`. It prints the totals, the most viewed artifacts and each day with views:

```sh
kazari admin views
```

To see one artifact over the last week, with its most viewed files and the members who opened it, name it:

```sh
kazari admin views q3-report --days 7
```

`--days` runs from 1 to the days of `analytics.retention`, today included, and defaults to 30 or the retention when that is shorter. With analytics off, both forms fail with `analytics is off on this instance` ([page views](views.md)).

### OAuth grants

An OAuth grant is one MCP client's connection for one user. List a user's grants, then revoke one by its id:

```sh
kazari admin grants list ana
kazari admin grants revoke 17
```

`list` prints, for each grant, its id, the client, the scopes, the API key it was approved with if any, the last refresh and the expiry. The id is the number in the `oauth:<id>` credential of the [audit log](ops.md#audit-log), and stays the same across refreshes. `revoke` ends the connection at once; the client must sign in again.

### Invites and reset links

On an instance with [built-in accounts](identity.md#built-in-accounts), a person sets their password through a link. These commands print one:

```sh
kazari admin users invite ana --email ana@example.com --name "Ana Lima"
kazari admin users invite ana --replace
kazari admin users reset-password ana
kazari admin setup-link
```

Each prints the link alone on stdout, and on stderr a line saying it works once and until when. The link is never shown again: a lost one is replaced with the same command, or `--replace` for an invite, which ends the link before it.

- `invite` creates the user and their invite link. The flags are those of `users create`.
- `invite --replace` is for a user who has not set a password yet. For a user who has one it fails with `invalid_argument`, and `reset-password` is the command to use.
- `reset-password` is for a user who exists. With `--revoke-all`, using the link also revokes the user's API keys, removes their passkeys and recovery codes, and disconnects their apps.
- `setup-link` works only while the instance has no user, and fails with `setup_done` afterwards.

To see the links that still work, or end one before it is used:

```sh
kazari admin invites list
kazari admin invites revoke 12
```

`list` prints each link's id, user, purpose, who made it, when, and its expiry, never the link itself. A link leaves the list when it is used, replaced, revoked or expired, when its user sets or changes their password another way, and when its user is disabled. On an instance with built-in accounts off, the commands that make a link fail with `forbidden`.

### Identities

On an instance with an identity provider, an identity is one account at the provider, named by its issuer and subject, that signs in as a user. Kazari links one at a person's first sign-in; these commands link one ahead of that, or pin a user to an account whatever its email ([admin-created users](identity.md#admin-created-users)):

```sh
kazari admin identities list jdoe
kazari admin identities link jdoe --issuer https://accounts.google.com --subject 1234567890
kazari admin identities unlink jdoe --issuer https://accounts.google.com --subject 1234567890
```

`list` prints each identity's issuer, subject, email and last sign-in, which is `-` for an identity that was linked here and has not signed in yet. `link` moves an identity that another user holds to this one. `unlink` fails with `not_found` for an identity the user does not have. `--issuer` is the provider's issuer URL as in `auth.oidc.issuer`, and `--subject` the person's `sub` claim there.

### Backups

`admin backup` writes the database and every blob into a directory that is empty or does not exist yet:

```sh
sudo kazari admin backup /backup/kazari/2026-11-21
```

It prints the number of files, their size and the directory. Over the admin socket the backup includes `certmagic/`, the certificate and its private key, unless `--no-certs` is given; over an admin URL it never does, and the command says so. [Backing up and restoring](ops.md#backing-up-and-restoring) covers scheduling and restoring.

The command checks the directory before it asks the server. A directory that holds anything, or a path that is a file, ends it with exit status 2 and no backup is started.

To bring the directory of an earlier backup up to date instead of writing a new one, add `--update`:

```sh
sudo kazari admin backup /backup/kazari/latest --update
```

The server then sends the database and only the files the directory lacks, and the command removes the files the instance no longer has. It prints what it wrote and removed, and what the directory holds afterwards. A directory that is empty or does not exist yet gets a whole backup; one that holds files but no `kazari.db` ends the command with exit status 2. [Updating a backup in place](ops.md#updating-a-backup-in-place) explains when to use it.

To send the archive elsewhere, such as out of a container, name `-` for standard output:

```sh
docker compose exec -T kazari kazari admin backup - > kazari-2026-11-21.tar
```

`admin restore-backup` puts a backup back. It runs on the server's host with the server stopped, and needs no server: it reads the data directory from the server's configuration, or from `--data-dir`:

```sh
sudo kazari admin restore-backup /backup/kazari/2026-11-21 --force
```

The backup is a directory that `admin backup` wrote, an archive that `admin backup -` or the dashboard wrote, or `-` for an archive on standard input:

```sh
docker compose run --rm -T kazari admin restore-backup - --force < kazari-2026-11-21.tar
```

A database file, such as the copy in `pre-migrate/` that Kazari takes before it migrates, replaces only the database and the staged uploads; the blobs and certificates stay, so the data directory must hold the instance the copy came from ([going back after an upgrade](ops.md#going-back-after-an-upgrade)).

An archive is unpacked whole inside the data directory before anything there is replaced, so one that is cut short or is no backup leaves the instance as it was; it needs room for the backup beside the data it replaces. It refuses, with exit status 2, while a server holds the data directory, and refuses a data directory that already holds an instance unless `--force` is given. The restored files belong to the data directory's owner. [Restoring from a backup](ops.md#restoring-from-a-backup) has the steps for each way of running Kazari.

`admin verify-backup` checks a backup without restoring it. It runs SQLite's integrity check on the database and reads every blob the database refers to, and needs no server:

```sh
sudo kazari admin verify-backup /backup/kazari/2026-11-21
```

It takes the same directories and archives as `restore-backup`, `-` included. It prints one line each for the database and the blobs, naming up to 20 missing and 20 damaged blobs, and exits with status 1 when the backup is damaged. It refuses, with exit status 2, a path that is no backup and the data directory of a running server. With `--json` it prints `ok`, `integrity`, `blobs_checked`, `blobs`, `bytes`, `missing` and `damaged`. [Checking a backup](ops.md#checking-a-backup) explains when to run it.

With `--json` it prints `dir`, `files`, `bytes` and `certificates`, which is `true` when the directory holds `certmagic/`. With `--update` it adds `written_files`, `written_bytes` and `removed_files`.

### Readiness

`admin ready` asks the running server to check its configuration, DNS records, DNS token or delegation, certificate, identity provider and disk, and the age of the last backup:

```sh
sudo kazari admin ready
```

It prints one line per check and exits with status 1 when one fails. The server answers from its last run of the checks ([checking readiness](ops.md#checking-readiness)); `--fresh` runs them now, which can take a minute. [Checking readiness](ops.md#checking-readiness) lists the checks.

When the server's [update check](ops.md#the-update-check) knows of a newer release, the command prints one more line that names it. With `--json`, the answer is under `update`.
