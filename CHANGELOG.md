# Changelog

What changed in each release of Kazari, newest first. Each release lists what is new, what behaves differently and what was fixed; the changes that need something from you before or after upgrading are under **Upgrading**. [Upgrading](docs/ops.md#upgrading) describes the upgrade itself.

Versions follow [semantic versioning](https://semver.org/). From 1.0.0, a change that breaks the REST API's wire types, the MCP tools' names and arguments, the error codes, the configuration keys or the audit actions comes only in a major release. Before 1.0.0, a minor release could change behaviour, and the upgrade notes say how.

## 1.7.1

Released 2026-12-13.

### Fixed

- **Kazari is listed in the MCP Registry** as `io.github.PeterBooker/kazari`, a remote at `https://mcp.{base_domain}/`, where `base_domain` is your instance's base domain. Each release is published to it; 1.7.0 was not.

## 1.7.0

Released 2026-12-13.

The server now takes its own backups on a schedule, and any backup can be checked without restoring it. `kazari init` sets up a server from a few answers, and six more DNS providers can get the wildcard certificate, among them your own DNS server. When the server cannot check credentials, it now answers with an error of its own instead of refusing them.

### Upgrading

- **The API, MCP and admin hosts answer `500 internal` when credentials cannot be checked**, such as while the database is down. Before, they answered `401 invalid_token`, which tells an OAuth client to drop a good token. A `401` now always means the credential was refused. A client that treated a `401` as a reason to retry now sees a `5xx`. These requests count as `kazari_auth_result="error"`, a new value, and no longer as `invalid`, so they no longer fire `KazariRefusedAuthentications` ([metrics](docs/ops.md#metrics)).
- **`tls.dns.api_token` must be in the form its provider takes when the configuration loads.** For `route53` that is empty or `ACCESS_KEY_ID:SECRET_ACCESS_KEY`, and for `ovh` `APPLICATION_KEY:APPLICATION_SECRET:CONSUMER_KEY`. A token in another form could not get a certificate before; now the server does not start with it, and the error names each key that is missing or malformed without quoting the token. Run `kazari check --config-only` with the new binary before you restart. The `.deb` and `.rpm` packages run it themselves and leave the old server running when it fails ([validation rules](docs/configuration.md#validation-rules)).
- **`kazari publish` and `kazari deploy` fail on a line of `.kazariignore` that is not a valid pattern**, such as one with an unclosed `[`. Before, such a line matched nothing. Correct the pattern and run the command again ([what is sent](docs/cli.md#what-is-sent)).
- **`kazari admin restore-backup` fails when a `kazari.env` beside the configuration file does not parse**, unless `--data-dir` names the data directory. A missing or unreadable `kazari.env` is still skipped.
- If you copied the alert rules from the docs and turn on scheduled backups, copy them again. The old `KazariJobNotSucceeding` fires for the daily `backup` job, which the new rules watch in `KazariDailyJobNotSucceeding` ([alerts](docs/ops.md#alerts)).

### New

- **Scheduled backups.** With `backup.dir` set, the server writes a backup into that directory every `backup.interval`, `24h` by default, and keeps the newest `backup.keep`, `7` by default. Each backup is a dated directory, such as `kazari-art.example.com-20261121-030000`, which `kazari admin restore-backup` takes as it is. A blob that the previous backup holds is hard-linked rather than copied, after its content is checked against its name. So each backup is a whole restore point that costs the database plus the blobs added since the previous one. The server checks the database copy with SQLite's integrity check before the backup takes its dated name, and removes the oldest backups only once a new one is complete. The directory must lie outside `data_dir`. Under systemd it needs a `StateDirectory=kazari-backups` drop-in, and under Docker Compose the `./backups` mount in `compose.yml`. The work is the new `backup` job, which `kazari admin jobs run backup` and the dashboard's **Run now** start at once, and the dashboard's backup section names the directory ([scheduling backups](docs/ops.md#scheduling-backups)).
- **`kazari admin verify-backup`** checks a backup directory, an archive file, or with `-` an archive on standard input, without restoring it. It runs SQLite's integrity check on the database and confirms that every blob the database refers to is present and still hashes to its name. It names up to 20 missing and 20 damaged blobs, and exits with status 1 when the backup is damaged ([checking a backup](docs/ops.md#checking-a-backup)).
- **`kazari init`** sets up a server. It asks for the base domain, an optional email for Let's Encrypt and the DNS provider with its token, and writes `/etc/kazari/kazari.yaml` and `kazari.env`, with the token in `kazari.env` alone. Then it runs the checks of `kazari check` and, when you agree or pass `--systemd`, installs, enables and starts the service under systemd. Every answer is also a flag, so cloud-init can run `kazari init --yes`. Run it again to change an answer: it replaces the files only while nobody has edited them, unless you add `--force`. The packages and the install script now end by naming `sudo kazari init` ([setting up with `kazari init`](docs/install.md#setting-up-with-kazari-init)).
- **Six more DNS providers for the wildcard certificate**: `porkbun`, `vultr`, `desec`, `bunny` and `ionos`, and `rfc2136` for a DNS server you run, such as BIND, Knot or PowerDNS. `rfc2136` sends dynamic updates to the server that [`tls.dns.endpoint`](docs/configuration.md#tlsdns) names, signed with a TSIG key written `[ALGORITHM:]KEY_NAME:SECRET`, with `hmac-sha256` when the algorithm is left out ([providers](docs/certificates.md#providers), [updating your own DNS server](docs/certificates.md#updating-your-own-dns-server)).

### Fixed

- Failures that a request carries on past are logged, where they were dropped: an audit event that could not be written, a password hash that could not be upgraded, and a temporary file that could not be removed.

## 1.6.0

Released 2026-12-12.

### New

- **Certificates without a DNS token.** With `tls.dns_provider: self`, Kazari answers the DNS-01 challenge itself, so an instance on any DNS host gets its wildcard certificate with no provider token and no DNS change at renewal. It needs one NS record, `_acme-challenge.art.example.com NS art.example.com`, and port 53 open on UDP and TCP. The new key `listen.dns`, `:53` by default, says where it listens; when another program, such as systemd-resolved, holds port 53 on one address, Kazari binds each of the host's addresses instead. While the NS record exists, a provider token can no longer renew the certificate, so add the record when you switch ([answering the challenge without a token](docs/certificates.md#answering-the-challenge-without-a-token)).
- **A `dns challenge` check.** With `tls.dns_provider: self`, `kazari check` and `kazari admin ready` follow the NS record to the server and fetch a test name through the system's resolvers, in place of the `dns token` check, and name the record to add or the port to open. Before each order, Kazari runs the same check for the real record and stops an order that could not succeed, so a missing record or a closed port does not count against Let's Encrypt's limits ([checking the delegation](docs/certificates.md#checking-the-delegation)).

## 1.5.0

Released 2026-12-12.

An upgrade now has a way back, and an instance says when its backups stop. Before it migrates the database, Kazari keeps a copy of it, and an older release that finds a migrated database refuses to start and names the copy to restore. `kazari admin ready` warns when the last backup is too old, and the backup alert keeps firing after a restart. The packages check the configuration before they restart the server, and images get tags that follow a major or a minor version.

### Upgrading

- **`kazari admin ready` warns when no backup is on record.** The new `backup` check warns until the instance has taken a backup with `kazari admin backup`, the dashboard or the admin API, and whenever the last is older than the new `backup.max_age`, `48h` by default. An instance backed up by other means, such as by hand or with volume snapshots, has no backup on record: set `backup.max_age: 0`. The check also warns while `audit.retention` is shorter than `backup.max_age`, since the audit log holds the record of the last backup. It never fails, so the exit status of `admin ready` stays as it was ([`backup`](docs/configuration.md#backup)).
- **A migration needs free space the size of the database.** From this release, Kazari copies the database before it applies a migration, and does not start when the copy cannot be written. 1.5.0 adds no migration, so the upgrade to it takes no copy ([upgrading](docs/ops.md#upgrading)).

### New

- **Going back after an upgrade.** Before it migrates the database, Kazari copies it to `pre-migrate/kazari-<schema>.db` in the data directory and keeps the last two copies. A release that finds the database migrated by a newer one refuses to start, since it would misread the data, and its message names the copy and the command that puts it back: `kazari admin restore-backup <data_dir>/pre-migrate/kazari-0034.db --force`. `restore-backup` takes such a copy as well as a backup: it replaces the database and the staged uploads and keeps the blobs and certificates. For a day after a migration, `gc` deletes no blobs, so the pages that come back still have their files. Releases up to 1.4.0 have neither the copy nor the refusal ([going back after an upgrade](docs/ops.md#going-back-after-an-upgrade)).
- **Image tags that follow a line.** Each release also tags its image with its minor version, such as `1.5`, and its major version, `1`, alongside the exact version and `latest`. `KAZARI_VERSION=1` in `.env` takes every 1.x release on `docker compose pull`, and `1.5` the fixes of 1.5 only. Pre-releases move none of these tags ([pinning a version](docs/install.md#pinning-a-version)).
- **`kazari check --config-only`** loads and validates the configuration and stops, without the DNS, port and data directory checks, so it runs beside a server that holds them. It exits with status 2 for a configuration the binary does not accept ([`check`](docs/cli.md#check)).
- **The `backup` section of the configuration**, with `max_age`: how old the last backup may be before `kazari admin ready` warns. `0` turns the check off, as the `serve --local` preset does ([`backup`](docs/configuration.md#backup)).

### Changed

- **The `.deb` and `.rpm` packages check the configuration before they restart the server.** An upgrade runs `kazari check --config-only` with the new binary, in the environment the service has. When the new release does not accept the configuration, the package leaves the old server running and says what to correct, where the new one failed to start and restarted every ten seconds. After correcting it, run `sudo kazari check --config-only`, then `sudo systemctl restart kazari` ([upgrading](docs/ops.md#upgrading)).

### Fixed

- **The backup alert fires after a restart.** `kazari_backup_last_success_timestamp_seconds` takes the time of the last backup from the audit log when the server starts, so `KazariBackupOverdue` fires when backups stopped before a restart, where the series was absent until the next backup ([alerts](docs/ops.md#alerts)).

## 1.4.0

Released 2026-12-12.

A backup restores straight from its archive, which makes a restore under Docker Compose one command. The comment layer works from the keyboard, and the pages Kazari renders tell a keyboard or screen reader user what happened to a form. Reads no longer wait behind writes, the comment inbox and the instance's view stats stay fast as an instance grows, and two updates made at the same time keep each other's files. An API key is rotated once, and the wait after wrong passwords applies to the address they came from.

### Upgrading

- **An API key is rotated once.** While a rotated key is in its overlap, rotating it again is refused with the new code `409 key_rotated`. Rotate the key that replaced it instead, which has the same label. A script that rotates more often than its `--overlap` lasts must name the newer key. The upgrade marks the keys rotated before it from the `key.rotate` events the audit log still holds ([rotating a key](docs/api.md#rotate-a-key-post-mekeysprefixrotate)).
- **A user who holds an identity of the provider signs in with that account alone.** Another account of the same provider with the user's verified email is refused with "No access" until an admin unlinks the old identity. After a change of `client_id` at a provider that gives each client its own subjects, as Entra does for each app registration, everyone who signed in before arrives under a new subject and is refused, the admins that `admin_emails` names included. Unlink each person's old identity before they sign in again ([changing the account a user signs in with](docs/identity.md#changing-the-account-a-user-signs-in-with)).
- **Take again a backup that was interrupted on 1.3.0.** A directory in which `kazari admin backup` or `--update` was interrupted can hold a file that is cut short. Remove the directory and run the backup again. From this release an interrupted backup cannot be taken for a whole one ([taking a backup](docs/ops.md#taking-a-backup)).
- If you copied the alert rules from the docs, copy them again: `KazariJobNotSucceeding` fired for most of every day ([alerts](docs/ops.md#alerts)).

### New

- **Restoring from an archive.** `kazari admin restore-backup` takes a backup directory, an archive that `kazari admin backup -` or the dashboard wrote, or `-` for an archive on standard input. An archive is unpacked whole inside the data directory before anything there is replaced, so one that is cut short or is no backup leaves the instance as it was; it needs room for the backup beside the data it replaces. Under Docker Compose a restore is `docker compose run --rm -T kazari admin restore-backup - --force < kazari.tar`, in place of a second container that copied the files and changed their owner ([restoring an archive](docs/ops.md#restoring-an-archive)).
- **Commenting from the keyboard.** In comment mode, Enter chooses the focused link, button or field, or the selected words, without following or pressing it. Space does the same, except in a field that takes text and on a list. A press from assistive technology chooses too ([commenting from the keyboard](docs/review.md#commenting-from-the-keyboard)).
- **`rotated_at` on an API key**, the time a rotation replaced it, in `GET /v1/me/keys` and in `replaces` of a rotation's answer. `kazari keys list` and `kazari admin keys list` show it in a new last column, `ROTATED`. The account page and the dashboard mark such a key **Rotated** and offer no **Rotate** link for it.

### Changed

- **Reads no longer wait behind writes.** Writes take their turn before they take a database connection, so page views, API reads and credential checks carry on while a long write, such as a flush of view counts, holds the database. A write waits for its turn no longer than it waited for the database before. Writes that wait no longer count as used connections in `db_client_connection_count`, and the eight connections stay open when idle, which takes up to about 10 MB more memory.
- **The wait after wrong passwords applies to the address they came from.** After more than three wrong passwords for an account from one address, that address waits, and sign-ins to the account from other addresses carry on. Every address waits only after more than thirty wrong passwords for the account within 15 minutes. Recovery codes, the account page's confirmation and a share link's password form are counted by address too ([too many attempts](docs/identity.md#too-many-attempts-try-again-in--seconds)).
- **The comment inbox reads only the caller's threads.** On the account page, in `GET /v1/comments`, `kazari comments inbox` and `list_comments` without a slug, a person with a few pages gets it in under a millisecond on an instance with 300,000 threads, where it took 200 ms. A poll for new comments (`events/poll`) with nothing new answers without reading other people's comments.
- **The instance's most viewed pages read faster.** On the dashboard's overview, in `GET /v1/views?scope=instance`, `get_views` and `kazari views --instance`, the default 30 days take under a fifth of the time at 100,000 pages. A range of a few days takes longer than it did on an instance where most of a million or more pages have no views.
- **Members pages and pages opened through a share link are served faster**, a members page in about two thirds of the time and a share link's page in about half. A repeat view answered `304`, and a compressed file sent from the cache, no longer open the stored file.
- **The dashboard's Pages list has six columns**, where it had ten: a page's address and name, its owner, its status with who it is open to, its views, its open threads, and when it was updated with its next lifecycle step. Versions and size are on the page's own page ([pages](docs/dashboard.md#pages)).
- After signing in with an API key, the account page removes no passkey, and it disconnects only an app that was approved with that key. To do either, sign in with a password or a passkey ([the account page](docs/identity.md#the-account-page)).
- A zip whose directory is larger than twice what `limits.max_files` entries with the longest name take is refused with `422 too_many_files` before any entry is read, in a bundle and in an archive upload ([limits of a bundle](docs/api.md#multipart-body-with-a-bundle)).
- The `gc` job no longer holds up publishes while it looks for blobs to delete. After a large delete its run grows in line with the blobs it deletes: 100,000 among 1.76 million take 8 seconds, where they took over five minutes. An update does not write to disk again the files it keeps.
- The comment layer brings no colour of its own: its buttons, pins and highlights take the text colour and a mid grey, where they were purple.

### Fixed

- **Two updates at the same time keep each other's files.** An update without `expected_version` builds on the latest version at the moment it writes, so the files a version added meanwhile carry over; they were missing from the new version when the update's own files took seconds to store. If other versions keep landing while it is built, the update answers `412 version_conflict` after three tries; send it again. With `expected_version`, `If-Match` or `mirror`, a conflict is reported at once, as before.
- **After a rollback, an update that matches the latest version publishes it.** While an earlier version is published, an update with `base_version` whose files equal the latest version's publishes the latest version, where it answered `unchanged` and left the earlier one live. `kazari update`, `deploy` and `edit` with `--base` print the line of any publish, where they printed "no changes". With `stage: true`, a change to fields with unchanged files is applied, where it was refused ([after a rollback](docs/api.md#after-a-rollback)).
- **A change is finished when its request ends early.** A create or an update whose request ends just as the version is stored still places the comments on the new version, applies a visibility change sent with it, resolves the threads it answers and writes its audit event. It answered `context canceled` and skipped all four.
- **An interrupted backup leaves no `kazari.db`.** `kazari admin backup` gives each file its name once it is whole, and the database last, so neither a restore nor `--update` accepts the directory of an interrupted backup ([taking a backup](docs/ops.md#taking-a-backup)).
- **A secret's `_FILE` variable is read when the plain variable is empty.** With `KAZARI_TLS_DNS_API_TOKEN=` left empty, as in the shipped `kazari.env.example`, and `KAZARI_TLS_DNS_API_TOKEN_FILE` set, the instance starts, where it stopped with `tls.dns.api_token: required` ([reading a secret from a file](docs/configuration.md#reading-a-secret-from-a-file)).
- **Forms state their time limit.** The form of an invite, reset or setup link works for 15 minutes, a share link's password form and a sign-in for 10, and each page now says so. A form sent later answers "This page was open too long" and to open the link again, where it said the link no longer works. A sign-in that ran out of time answers "Sign-in took too long", with a button that opens the page again without asking for the password ([this page was open too long](docs/identity.md#this-page-was-open-too-long)).
- **The comment layer keeps keyboard focus.** After **Comment**, **Hide**, **Delete**, **Cancel**, **Copy as a prompt** and Escape, focus stays on the control or returns to what opened it, where it fell to the top of the page. A pin that takes focus scrolls into view. Escape closes the list of comments when it covers the part of the page that has focus, and a reply or an edit being written is kept when the list closes.
- In comment mode, the click that chooses what to comment on does nothing more on the page: the link is not followed and the form is not sent.
- **A refused form takes the person to its error.** On the account page and the dashboard, focus moves to the first invalid field and the page carries an alert, where the page was drawn again from the top. The message after a cancelled or failed passkey prompt is an alert too, so a screen reader reads it.
- Placeholder text in the pages Kazari renders takes the muted text colour, at 5.2:1 against its field.
- A key that was issued with another key can be rotated after that key was rotated and has ended, where it answered "key not found".
- `publish_version` checks `resolves` before it publishes. An unknown thread, a connection without `artifacts:review` (`forbidden`) and an instance with review off (`review_disabled`) leave the published version as it was.
- The MCP tools take `thread`, `days` and the numbers in `resolves` and `threads` as strings, as they take every other integer.
- `PUT /v1/artifacts/{slug}?create=true` with `"stage": true` never creates: on a free slug it answers `404 not_found`.
- `import_page` keeps a CSS `url(...)` that holds a double quote, such as an inline SVG data URL between single quotes, where it cut the declaration short.
- `kazari comments list --all --claim` claims 100 threads at a time, so it works on an artifact with more than 100 open threads.
- Publish warnings are one printable line each. The server percent-encodes what is not printable in a warning, and `kazari publish`, `deploy`, `edit` and `pull` print warnings and file names on one line, with control characters replaced.
- The forms that issue a key, on the account page and in the dashboard, word `auth.tokens.max_key_ttl` as it is: a limit that is not whole days is named exactly, and under a day the form has no days field and says how long the key lasts.
- The `create_share_link` tool and `kazari share create --help` state the default lifetime the instance gives: 7 days, or `serve.share_link_max_ttl` where that is shorter.
- `kazari keys issue --help` says that its default scopes are those of the key that issues the new one.
- The dashboard's System page describes the `oidc-discovery` job.
- The example alert rules leave the daily jobs out of `KazariJobNotSucceeding`, and a second rule, `KazariDailyJobNotSucceeding`, watches `views-prune` and `audit-prune` over three days ([alerts](docs/ops.md#alerts)).

## 1.3.0

Released 2026-12-08.

Kazari stays fast as an instance grows: lists, view stats, deletes and the API's own reads no longer slow down with the number of artifacts, people, tokens and days of traffic. A backup can bring an earlier one up to date instead of copying every blob again, the audit log has a retention, and pages can be given a request limit per client address. A day's visitors carry across a restart, and an instance can count each visitor once a month. The pages Kazari renders have a new look, and the dashboard's tables sort.

### Upgrading

- **Audit events older than 365 days are deleted.** The new `audit.retention` is `8760h` by default, and the `audit-prune` job deletes older events within a day of the first start. To keep every event, set `audit.retention: 0` before upgrading ([keeping every event](docs/configuration.md#keeping-every-event)).
- **`GET /v1/users` on the admin API answers `{users, next_cursor}`**, where it answered an array, and returns 100 people unless `limit` asks for more, up to 1000. A script that reads the route follows `next_cursor` with the `cursor` parameter. `kazari admin users list` follows the pages and still reads an older server's answer; an older `kazari` against a new server lists only the first 100 people, so upgrade the CLI with the server ([admin API](docs/api.md#admin-api)).
- **The key that tells visitors apart is stored until midnight.** To carry a day's visitors across a restart, Kazari now stores the day's key and a sketch of the day's visitors for each page, share link and the instance, and deletes them at the first flush after midnight. While they are stored, a copy of the database or a backup taken that day can be tested for a given address and user agent ([what is kept](docs/views.md#what-is-kept)).
- On the day of the upgrade, a page's daily visitors stay at the number already stored until the visitors counted after the upgrade pass it.
- The upgrade adds indexes and a table of daily view totals, filled from the existing counts. On an instance with years of view counts the first start may take longer than usual.

### New

- **Backups that copy only what changed.** `kazari admin backup <dir> --update` brings the directory of an earlier backup up to date: the server sends the database and the blobs the directory lacks, and the command removes the blobs the instance has deleted. An interrupted update leaves the earlier backup in place, and the directory restores as any other. A backup without `--update` is unchanged ([updating a backup in place](docs/ops.md#updating-a-backup-in-place)).
- **A retention for the audit log.** `audit.retention` says how long events are kept, at least `24h`, or `0` for all of them. The `audit-prune` job runs once a day and appears on the dashboard's System page and in `kazari admin jobs` ([`audit`](docs/configuration.md#audit)).
- **A request limit for pages.** `serve.requests_per_minute` limits the requests one client address makes to artifact hosts, with a burst of the same size; a request beyond it gets `429` with `Retry-After`. It is `0` by default, which sets no limit. Behind a reverse proxy the address is the one `listen.client_ip_header` names, and IPv6 clients share a budget per `/64` ([limiting requests to pages](docs/configuration.md#limiting-requests-to-pages)).
- **Lists on the dashboard sort by a column.** Click a column's heading to order the rows on the page, and again to reverse the order; on a narrow screen the headings are a row of sort buttons ([dashboard](docs/dashboard.md)).
- **Visitors counted once a month.** `analytics.visitor_window` says how long a visitor is told apart from the others: `day`, the default, or `month`. With `month`, a page's report and the instance's summary carry `unique_visitors`, each browser once a calendar month, in the REST API, `get_views`, the CLI and on the dashboard's page. The key and the sketches are then kept until the month ends and until `analytics.retention` ([counting visitors over a month](docs/views.md#counting-visitors-over-a-month)).
- `POST /v1/backup` takes a list of the blobs the caller already has and leaves them out of the archive ([backup](docs/api.md#backup)).
- The `kazari_views_visitors_uncounted_total` metric counts the views whose new visitor was left out because the memory for the day's visitors was full ([limits](docs/views.md#limits)).

### Changed

- **A new look for the pages Kazari renders.** The dashboard, the account and sign-in pages and the comment layer use Open Sans at 16px or larger, square corners and compact tables.
- **Requests with a credential are faster.** Checking an API key or an OAuth access token takes about a quarter of the time, and reading one artifact over the API about a quarter; a `get_artifact` tool call takes a little over half.
- **Lists read only the page they return.** A member's artifact list, the bin, the comment activity feed and the sweep's queries no longer read every artifact, and the dashboard's People page reads one page of people and sums storage for that page.
- **View stats stay fast with years of traffic.** The instance summary reads one row a day, and a summary for an owner or for some pages starts from those pages.
- **A restart no longer counts the day's visitors again.** The day's visitors are written with each flush and read back at start. A page's daily visitors are exact up to 4,096 and past that an estimate with a standard error of about 0.8%. The limit of 200,000 visitors a day across pages is replaced by about 64 MiB of memory for the day's visitors, of which one page, share link or the instance takes at most 16 KB ([limits](docs/views.md#limits)).
- Purging an artifact removes its view counts by share link, by version and by referring site as well.
- The `views-prune` and `oauth-cleanup` jobs delete in many short writes, so a backlog after downtime or a lowered retention does not hold up other writes. Deleting a share link, revoking an OAuth client and deleting a version no longer take longer as the instance grows.

### Fixed

- A request for a Markdown page that arrives just after another one rendered it is sent the rendered page, where now and then it was sent the stored file.

## 1.2.1

Released 2026-12-07.

### Fixed

- **Approving a connection works with a password manager in the browser.** A password manager filled the consent page's API key field with the person's password, which Kazari refused as a key, and filled it again when the page came back. After a sign-in the consent page now has no key field: **Approve with an API key instead** is a link under the buttons, and the page it opens has the field ([approving with an API key](docs/identity.md#approving-with-an-api-key)).
- The API key fields on the consent and sign-in pages are text fields, which a password manager leaves alone and a phone keyboard does not capitalise.
- A value in the key field that does not start with `kzk_` is refused as "not an API key", with a note that a password manager may have filled it in, and the consent page that asks for a key directly requires one.

## 1.2.0

Released 2026-12-06.

Page views move from an admin-only total to stats that each page's owner reads, on the account page, with `kazari views`, the API and a new `get_views` tool. A page's stats split its views by share link, by version and, when turned on, by referring site, and compare them with the days before. Counting covers pages it used to miss, and days can follow a time zone.

### Upgrading

- **The members who opened a page are kept only for `analytics.retention`.** After the upgrade, the `views-prune` job removes each reader whose last view is older than the retention, 366 days by default, where they were kept while the page existed ([how long counts are kept](docs/views.md#how-long-counts-are-kept)).
- **HTML pages on a version's address are sent with `Cache-Control: no-cache`** while analytics is on, where they were cached with `immutable`, and a version's `_headers` cannot let a browser keep an HTML page: Kazari drops `max-age`, `s-maxage`, `immutable` and the `stale-` directives from a page's `Cache-Control` and adds `no-cache`. A repeat load costs a `304` with the same ETag. A CDN in front of Kazari should pass HTML through or revalidate it on every request ([pages that must be asked for again](docs/views.md#pages-that-must-be-asked-for-again)).

### New

- **Page views for owners.** A page's owner sees its views and daily visitors, its most viewed files, the share links opened with their first and last day, and the versions viewed. An admin sees every page, and the members who opened a members-only page. Another member sees nothing, and a key restricted to some slugs sees only those pages ([who sees what](docs/views.md#who-sees-what)).
- **`kazari views [<slug>] [--days N] [--instance]`** prints the views of your pages or of one page; `--instance` covers every page for an admin key with the `admin` scope ([views](docs/cli.md#views)).
- **`GET /v1/views` and `GET /v1/artifacts/{slug}/views`** on the user API, with `artifacts:read`. `days` defaults to 30, or the retention when that is shorter, and each report carries `previous`, the totals of the same number of days before. `GET /v1/views?scope=instance` covers every page for an admin and adds `instance_visitors` ([page views](docs/api.md#page-views)).
- **The `get_views` tool** reports the caller's pages, one page with `slug`, or every page with `scope: "instance"` for an admin, without a per-day series. It needs `artifacts:read` and is offered only while analytics is on ([page views](docs/mcp.md#page-views)).
- **`views_30d`** on an artifact's record, in `GET /v1/artifacts/{slug}`, the listings, `get_artifact` and `list_artifacts`, for the artifact's owner and for admins.
- **The account page** lists each page's views over the last 30 days with a total, and a page's own page has a Views section with a chart of views and daily visitors ([managing your pages](docs/identity.md#managing-your-pages)).
- **Referring sites.** With `analytics.referrers: true`, Kazari keeps the host a view came from, without its path, port or a leading `www.`, at most 50 hosts a page a day. Off by default ([referring sites](docs/views.md#referring-sites)).
- **`analytics.timezone`**, an IANA time zone such as `Europe/Oslo`, sets the midnight that starts a day. `UTC` by default; set it once, since days already stored keep their zone ([counting days in your time zone](docs/configuration.md#counting-days-in-your-time-zone)).
- **An instance-wide visitor count**, each browser once a day across all pages, in the dashboard's overview and in instance reports. Days counted before 1.2 add up each page's visitors instead.

### Changed

- The dashboard's Views panel and a page's views show a chart of views and daily visitors, split by share link, version and referring site, against the days before ([the dashboard](docs/dashboard.md#page-views)).
- `kazari admin views` and the admin API's views routes default to 30 days, or the retention when that is shorter, and answer as the user API's do.
- Crawlers now include AI assistants that fetch a page for a user, which are not counted ([what counts as a view](docs/views.md#what-counts-as-a-view)).

### Fixed

- Pages with review on, and Markdown pages revalidated with `304 Not Modified`, are counted.
- A browser whose name contains "preview" is counted.
- Views work with an `analytics.retention` shorter than 30 days.

## 1.1.0

Released 2026-12-06.

People can comment on a published page, and an agent reads the comments, changes the page and answers them. CI jobs on GitHub Actions and GitLab CI can publish without a stored key, and the repository is now a GitHub Action. Artifact hosts serve Markdown files as pages, read `_redirects` and `_headers` files, answer pages without their extension and use the nearest `404.html`. Each artifact now keeps 25 versions by default, and the CLI runs on Windows.

### Upgrading

- **Each artifact keeps its 25 newest versions by default.** A new version deletes the older ones past `lifecycle.keep_versions`, sparing the published version and staged ones newer than it, so the next publish to an artifact with more versions removes them and their version addresses. To keep every version, set `lifecycle.keep_versions: 0` before upgrading, or a higher number. An artifact's own `kazari.keep_versions` metadata overrides the instance value, and now also applies when a version is added ([`lifecycle`](docs/configuration.md#lifecycle)).
- **`_redirects` and `_headers` are no longer served as files.** A version published earlier that holds one starts applying it after the upgrade ([redirect rules](docs/api.md#redirect-rules), [response headers](docs/api.md#response-headers)).
- **On a `kazari.spa` artifact, `/about` serves `about.html`** where the artifact holds one, where it served `index.html` before ([addresses of files](docs/api.md#addresses-of-files)).
- **A service worker script in the root directory, such as `/sw.js`, is not served** on a `members` artifact, a staged version or a page with review on. Put the script in a directory, such as `/app/sw.js`, and register it with that scope ([service workers](docs/ops.md#service-workers)).
- **The consent form is answered with a page**, which sends the browser on with a `Refresh` header, in place of a redirect. A script that posts the form and reads `Location` reads `Refresh` instead ([the consent form](docs/identity.md#the-consent-form)).

### New

- **Comments and review.** With review on, a page's own address shows a comment layer: members comment under their name, guests on a `public` or `unlisted` page under a name they type, and a share link made with `comment: true` (`kazari share create --comment`) lets someone outside the instance comment on a `members` page. Review is off for each artifact until `review: true` on `create_artifact` or `update_artifact`, `kazari update --review` or the API turns it on. Agents read and answer the threads with `list_comments`, `add_comment` and `resolve_comments`, resolve them with a version through `resolves` on `update_artifact`, `edit_file` and `publish_version`, and claim threads so that two agents do not answer the same one. `open_threads` counts each artifact's open threads in the API and the tools, `kazari comments` lists them, and the account page has an inbox at `/account/comments`. The comment tools and routes need the new scope `artifacts:review`, which a key or a connection made before the upgrade does not hold: issue a new key, or connect again. `review` in the configuration sets the limits, and `review.enabled: false` turns comments off for the instance ([comments and review](docs/review.md)).
- **Trusted publishers.** An admin names a GitHub or GitLab repository as a publisher of some slugs, as a user, with `kazari admin publishers add`, `POST /v1/publishers` or the dashboard's Publishers page. A CI job of that repository then exchanges its OIDC token for a key restricted to those slugs that expires within the hour, with `kazari ci-key` or `POST /v1/ci/key`. `--ref` and `--environment` hold a publisher to a branch or a deployment environment ([publishing from CI without a stored key](docs/identity.md#publishing-from-ci-without-a-stored-key)).
- **A GitHub Action.** `uses: PeterBooker/kazari@1.1.0` installs the CLI, deploys a directory, keeps one comment with the page's address on the pull request, sets a commit status and marks the page stale when the pull request closes. Without a `token` input, it gets a key through a trusted publisher, which needs `id-token: write` ([GitHub Action](docs/cli.md#github-action)).
- **Markdown files as pages.** A browser that opens a `.md` or `.markdown` file gets it rendered in the instance's look, titled by its first heading; any other request gets the file as stored. A directory without an `index.html` serves its `index.md`. HTML written in the file is left out, and a file above 256 KiB, or one that takes too long to render, is sent as stored ([Markdown files](docs/api.md#markdown-files)).
- **Redirect rules.** A `_redirects` file in a version answers the paths none of its files does, in the subset Netlify and GitLab Pages read alike: `301` and `302` redirects, `200` rewrites to another file of the version, `*` and `:name` segments. At most 1,000 rules and 64 KiB, and each line Kazari does not read is a publish warning ([redirect rules](docs/api.md#redirect-rules)).
- **Response headers.** A `_headers` file in a version adds `Cache-Control`, `Access-Control-Allow-Origin`, `Access-Control-Expose-Headers`, `Link` and `X-Robots-Tag` to the files whose paths it names. Every other header is refused with a publish warning, and `Cache-Control` is held to `lifecycle.tombstone` ([response headers](docs/api.md#response-headers)).
- **Clean URLs and the nearest `404.html`.** `/about` serves `about.html`, `/about/` redirects to `/about`, and a path without a file is answered by the `404.html` in its directory or the closest one above it ([addresses of files](docs/api.md#addresses-of-files)).
- **Per-artifact embedding.** With `serve.allow_embedding` on, an artifact's `kazari.frame_ancestors` metadata names up to 32 origins that may show it in a frame. A `members` artifact and a staged version keep the instance's policy ([per-artifact embedding](docs/configuration.md#per-artifact-embedding)).
- **Checking people at the identity provider.** With `auth.oidc.check_interval` and the new secret `auth.oidc.token_key` set, Kazari asks the OpenID Connect provider to renew each person's sign-in once every interval. A person the provider refuses loses their sessions, OAuth grants and API keys' access until they sign in there again, and shows as `refused` in `kazari admin users` and the dashboard. Off by default ([checking people at the identity provider](docs/identity.md#checking-people-at-the-identity-provider)).
- **Opening a members page with a read-only key.** A test or a screenshot tool opens a `members` page or a staged version with an API key that holds only `artifacts:read`, sent as `Authorization: Bearer`. A key with any other scope gets `403`, and what a key opens is not counted as a page view ([opening a page with an API key](docs/identity.md#opening-a-page-with-an-api-key)).
- **A Windows client.** Releases carry `kazari_<version>_windows_amd64.zip` with `kazari.exe`. Every client command runs on Windows, with its configuration in `%AppData%\kazari\config.yaml`; `serve`, `check` and `admin restore-backup` stay Linux and macOS only ([installing on Windows](docs/cli.md#installing-on-windows)).

### Changed

- Version hosts send `Link: <...>; rel="canonical"` with every file, naming the same path on the artifact's published address ([the canonical address](docs/api.md#the-canonical-address)).
- On an instance that keeps comments, a version host sends its pages with `Cache-Control: no-cache`, so that turning review on or off reaches them; the version's other files are cached as before.
- Client ID Metadata Documents are cached for their `Cache-Control` `max-age`, from 5 minutes to 24 hours, and fetched again when stale. A fetch that fails for a while keeps the cached document; one that fails otherwise refuses the client until a fetch succeeds. A document is at most 5 KiB, holds no `client_secret` or `client_secret_expires_at`, and names its own `client_id`, or the client's grants are revoked. The consent page names the `client_id`'s host ([Client ID Metadata Documents](docs/identity.md#client-id-metadata-documents)).
- The MCP server keeps response streams alive every 30 seconds, `skills/get` answers carry `ttlMs` and `cacheScope`, and `events/poll` reads an `Mcp-Name` header wrapped in Base64.

### Fixed

- An MCP client whose redirect URI forwards to another host, such as Copilot Studio's, gets the answer to the consent form, where the consent page stayed open.

## 1.0.0

Released 2026-11-29.

Kazari 1.0 holds the REST API's wire types, the MCP tools' names and arguments, the error codes, the configuration keys and the audit actions stable: a change that breaks one of them comes only in a major release. Beyond 0.9.0, it fixes the DNS check under the shipped systemd unit and the nginx example.

### Fixed

- **The `dns` readiness check under systemd** compares the records with the host's addresses again, where every record warned that it was "not an address of this host". The shipped `kazari.service` allows the socket that lists them; the packages install the new unit, and a unit copied to `/etc/systemd/system` needs `AF_NETLINK` added to `RestrictAddressFamilies`, or a fresh copy ([running under systemd](docs/install.md#running-under-systemd)). When the addresses cannot be listed, the `dns` lines say so with the reason instead of warning ([checking readiness](docs/ops.md#checking-readiness)).
- **The nginx example** sets `server_name .art.example.com;` alone, which covers the apex and every subdomain. Listing `art.example.com` beside it made nginx ignore the wildcard, so `api.`, `mcp.`, `admin.` and the artifact hosts went to the default server ([proxy examples](docs/certificates.md#proxy-examples)).

## 0.9.0

Released 2026-11-23.

Share links can ask for a password, and `kazari pull` brings a published page back into a directory to change and deploy again, where `kazari deploy` now sends only the files that changed. Artifact hosts compress text files themselves and serve pages faster. Behind a proxy, Kazari reads the client's address from one header, which some proxies need to name in the configuration.

### Upgrading

- **In proxy mode the client's address comes from one header**, `listen.client_ip_header`: `X-Real-IP` by default, or `X-Forwarded-For`, whose last entry is read. The other header is ignored. The `Caddyfile` in `deploy/` and the Caddy and nginx examples set `X-Real-IP`. Behind a proxy that only appends to `X-Forwarded-For`, such as Cloudflare Tunnel, a load balancer or Caddy without `header_up X-Real-IP`, set `client_ip_header: X-Forwarded-For`, or the per-IP limits and the logs see the proxy's address ([running behind a reverse proxy](docs/install.md#running-behind-a-reverse-proxy)).
- **Raise the proxy's request body limit** to a third more than `limits.max_version_bytes`, about 70 MiB for the default 50 MiB, to accept a whole version sent inline in base64. The nginx example now sets `client_max_body_size 70m` ([proxy examples](docs/certificates.md#proxy-examples)).
- **`api`, `mcp` and `admin` are always reserved**, also when `serve.reserved_slugs` leaves them out, and `kazari admin settings` shows the list with them added. An existing artifact with one of these slugs is not served at its version addresses; publish its files under another slug ([reserved slugs](docs/configuration.md#reserved-slugs)).
- **`kazari.csp` refuses every source that matches every host**, such as `https://*`, `wss://*:443` or `*:*`, as it refused `*` and bare schemes. Subdomain wildcards such as `https://*.example.com` are accepted. A page that already sets such a source is served without it, so check the pages that set `kazari.csp` ([per-artifact CSP](docs/configuration.md#per-artifact-csp)).

### New

- **Share link passwords.** `password`, 12 to 256 characters, on `POST /v1/artifacts/{slug}/share-links`, `create_share_link`, `kazari share create --password`, the dashboard and the account page has the link ask for a password before it opens the page. Only a hash is stored. Wrong passwords make the next try from that address wait, up to a minute, and listings and the audit log show which links have a password ([share links](docs/identity.md#share-links)).
- **`kazari pull`** writes the files of the published version, or of `--version N`, to `./<slug>`, so `kazari pull q3-report` and `kazari deploy q3-report` work on the same files; `-` writes the `tar.gz` to standard output. `GET /v1/artifacts/{slug}/bundle?version=N` streams the same archive and names the version in `Kazari-Version` ([pull](docs/cli.md#pull)).
- **Compression on artifact hosts.** Text files from 1 KiB to 4 MiB are sent with Brotli, zstd or gzip, the coding the client weighs highest, and kept compressed in memory up to `serve.compression_cache`: 5% of the memory the server may use by default, at most 1 GiB, and `0` turns it off. The start log and the `compression` line of `kazari check` state the size, and the `kazari_site_compression_*` metrics report hits, evictions and use. A proxy in front needs no compression of its own ([compression](docs/configuration.md#compression)).
- **An orphan sweep.** Once a day the `gc` job also removes files in the blob store that the database has no record of and that were last written more than a day ago, such as those a publish stopped by a crash leaves. `kazari_gc_orphans_removed_total` and `kazari_gc_orphans_removed_size_bytes_total` count them ([sweeping orphan blob files](docs/ops.md#sweeping-orphan-blob-files)).
- **The image checks its own health** with `kazari admin health` every 30 seconds, so a container started with `docker run` shows as `healthy` too. The installation guide describes the image: its tags and platforms, pinning a version or a digest, verifying its signature, reading its SBOM and running it without Compose ([the image](docs/install.md#the-image)).

### Changed

- **`kazari deploy` sends only what changed** since the version it builds on, and reports it as `3 files, 12 KiB; 11 unchanged; removed: assets/index-3fa0c2.js`. `--dry-run` lists the unchanged files too, and a file that changes on disk after the deploy has checked it fails the deploy ([deploy](docs/cli.md#deploy)).
- **Pages are served faster**, however many files a version holds, and the checks after a publish read only the files that changed. Large publishes and garbage collection take less time too.
- **A sign-in handed over from an invite, reset or setup link asks to continue.** The sign-in page asks the person to continue as their handle, and signs the browser in when they press **Continue**.
- **The image is built on distroless `static-debian13`**, in place of `static-debian12`.
- **Inline files over REST are read as MCP reads them**: base64 can be unpadded, contain line breaks, spaces and tabs, and start with a `data:` prefix, and `encoding` is read in any case. A JSON body with files can be a third larger than `limits.max_version_bytes` plus 1 MiB, so a whole version fits in base64, and `limits.max_version_bytes` also bounds the files one request names by URL.
- `update_artifact` with `stage` and no files or edits fails with `invalid_argument`, also when it sets the visibility.
- Every CLI command stops at Ctrl-C or `SIGTERM` and says what it left behind, and `--timeout` covers the admin socket too.
- Sizes in the output of the CLI and `kazari check` have no trailing `.0` (`312 KiB`), and `--quota` takes the units the configuration takes.

### Fixed

- Sign-in no longer waits on an identity provider that does not answer: each request for discovery, the token exchange or the signing keys gives up after 10 seconds.
- After signing in with an API key, the account page revokes only keys no wider than that key, as it rotates them and as `/me/keys` does.
- The admin socket appears at its path only with mode `0600`.
- An import counts once in `kazari_artifact_publishes_total`, as `import`.
- A page name taken from a `<title>` cut to the name limit no longer ends in a space.

## 0.8.0

Released 2026-11-22.

Pages can now be reviewed before they go live, and old versions can be deleted to free quota. Publishing says when a page will not render as intended, members manage their own pages from the account page, and the CLI gains `kazari deploy`, `kazari login` and exit codes for scripts. Running an instance gets stricter checks at start and a server that no longer waits on its identity provider.

### Upgrading

Most of what changes for an instance is in [Upgrading to 0.8](docs/ops.md#upgrading-to-08):

- **Listener addresses are `host:port`.** A bare port such as `8080` in `listen.http`, `listen.https` or `admin.listen` fails validation; write `127.0.0.1:8080` or `:8080`.
- **Placeholder domains stop the server.** A `base_domain` or `tls.email` under `example.com`, `example.org` or `example.net` fails validation, and `tls.email` is optional.
- **One server per data directory.** A second server on the same `data_dir` stops with `another kazari (pid N) is using <data_dir>`.
- **The identity provider no longer stops the start.** Sign-in answers "temporarily unavailable" until the new `oidc-discovery` job reaches it, and `admin_emails` makes its addresses admins whatever `allowed_domains` says ([provisioning policy](docs/identity.md#provisioning-policy)).
- **A change after a rollback names its base.** While an earlier version than the latest is published, `update_artifact`, `edit_file`, `PUT /v1/artifacts/{slug}` and the edit route fail with `published_not_latest` unless they set `base_version`, and `kazari update`, `deploy` and `edit` need `--base` ([after a rollback](docs/api.md#after-a-rollback)). The same holds while a version is staged.
- **`kazari.csp` adds sources to the instance policy** instead of replacing it, directive by directive, and refuses `*` and bare schemes such as `https:` ([per-artifact CSP](docs/configuration.md#per-artifact-csp)). Check the pages that set it.
- **CLI exit codes tell failures apart**: `2` for usage, `3` not found, `4` conflict, `5` rate limited, `6` not signed in or not allowed, and `1` for anything else ([exit codes](docs/cli.md#exit-codes)).
- **The first start runs four migrations.** One records the uploader of every stored file, so on an instance with many versions it takes longer than usual.

### New

- **Staged versions.** `stage: true` on `update_artifact`, `edit_file` and `PUT /v1/artifacts/{slug}`, or `--stage` on `kazari update`, `deploy` and `edit`, adds a version without publishing it. Its version address opens only for people signed in to the instance, never through a share link, until `publish_version` or `kazari rollback` makes it live ([staging a version](docs/api.md#staging-a-version)).
- **Deleting versions.** `DELETE /v1/artifacts/{slug}/versions/{n}`, `POST /v1/artifacts/{slug}/versions/prune` with `keep` and `dry_run`, `kazari versions rm|prune` and **Delete this version** on the dashboard free the quota old versions take. The published and the latest version always stay, and a prune keeps staged versions newer than the published one. A page's `kazari.keep_versions` metadata has every sweep prune it ([versions](docs/cli.md#versions)). Deleting versions of another member's page, or setting the key on it, needs `artifacts:delete`.
- **Warnings after a publish**: a missing root `index.html`, files a page or stylesheet refers to that are not in the version, and origins the page's Content-Security-Policy blocks.
- **`kazari deploy`** makes an artifact match a directory, creating it the first time and deleting files gone from the directory after that, with `--dry-run` and a `.kazariignore`. `kazari publish` takes a single file, and bundles may be zip or tar.gz.
- **`kazari login` and `kazari logout`** keep the API address and a key in the client configuration.
- **Edits to several files in one version**: `update_artifact` takes `edits` per file, as `edit_file` does for one.
- **Members manage their own pages** at `/account/pages/{slug}` on the apex: visibility, share links, versions and taking a page offline. The account page shows the address to connect an agent.
- **`kazari admin restore-backup`** restores a backup into a stopped instance, and `kazari admin backup -` streams one as tar.
- **Configuration sources**: `kazari admin settings`, `GET /v1/settings/sources` and `kazari check` say where each value that is not a default was set.
- **`kazari.env` beside the configuration file** is read by `serve`, `check` and `admin`, as `/etc/kazari/kazari.env` beside `/etc/kazari/kazari.yaml`.
- **One file through an archive URL**: `archive_path` in `POST /v1/uploads` and `begin_upload` sends a single file to `archive_url` without zipping it.
- **Creating on the first deploy**: `PUT /v1/artifacts/{slug}?create=true` creates a missing artifact, and `mirror` deletes the files the request does not carry. `GET /v1/artifacts/{slug}` sends an `ETag` with the latest version number.
- OAuth responses to a client's redirect URI carry `iss`, and the server metadata advertises `authorization_response_iss_parameter_supported`.
- The changelog is published at `/docs/changelog/`, ships in the archives and packages, and is linked from the dashboard.

### Changed

- **A publish whose files match the latest version adds no version**, and says `unchanged`. A version added without a label gets one listing what changed, and a page created without a name takes its `<title>`.
- **The default `serve.csp` allows stylesheets and fonts from cdnjs, jsDelivr and unpkg**, as it already allowed their scripts.
- **The MCP tool list follows the credential's scopes**: a read-only key sees no write tools. The tool descriptions are shorter, `read_file` names the version it read, and arguments in common wrong shapes are read as meant.
- **MCP lists, discovery and resources are cached privately**: `cacheScope` is `private`, with `ttlMs` of five minutes, and zero for an artifact's record and files.
- **Durations accept weeks and days** (`2w`, `3d`) everywhere, including `kazari admin audit --since` and `--until`, and sizes in errors are written in units such as `25 MiB`. A file over the size limit is named with its own size when it is known up front.
- **A change to a page in the bin** says how to restore it, to the people who could restore it.
- **The CLI retries** after `429` and `503` as `Retry-After` says, up to twice, and `--timeout` limits a request.
- **The systemd unit keeps restarting** through a long outage, ten seconds apart.
- `kazari admin … --help` leaves out the flags of the user API.

### Fixed

- An upload given to a publishing call that fails stays open, so the call can be sent again with the same `upload_id`.
- The restore and upgrade steps in the operations guide work as written, including a backup without certificates.
- A forgotten password set with a recovery code returns to the sign-in that asked for it.

## 0.7.0

Released 2026-11-22.

Kazari now runs day to day from a browser and without an identity provider: a dashboard on the admin host, built-in accounts with passwords and passkeys, and page views. Keys can be limited to a few slugs for agents that publish on a schedule, and the MCP server returns smaller results.

### Upgrading

- **Sign-in is a password on instances without `auth.oidc`.** The sign-in page asks for a handle and a password, with **Use an API key instead** under the form. Existing keys keep working. [Upgrading to 0.7](docs/ops.md#upgrading-to-07) says how to give people a password, or how to keep sign-in by API key alone with `auth.local.enabled: false`.
- **The dashboard needs `admin.public_url` when `admin.listen` is set.** Without it, the dashboard stays off ([the dashboard's address](docs/configuration.md#the-dashboards-address)).
- **`GET /v1/audit` answers an object**, `{"events": [...], "next_cursor": "..."}`, instead of an array. The same goes for `kazari --json admin audit`.
- **Client commands read a dotenv file only when `KAZARI_ENV_FILE` names it.** They no longer read `./.env`. For `serve` and `check` with a configuration file, `./.env` fills `${NAME}` references only; `KAZARI_*` overrides come from the process environment or a named env file.
- **Usage counts 4 KiB for each file of each version**, on top of the file sizes, so `used_bytes` rises on upgrade. Check the quotas of people who are close to theirs ([quotas](docs/ops.md#quotas)).
- **Users named `admin` or `scheduler` are renamed** to the first free suffix, such as `admin-2`, at the first start ([users named admin or scheduler](docs/ops.md#users-named-admin-or-scheduler)).
- **The MCP endpoint refuses JSON-RPC batches** with `400 invalid_argument`. Clients on the 2025-03-26 and earlier revisions that batch calls send one per request.
- **The release image has no per-architecture tags.** `<version>-amd64` and `<version>-arm64` are no longer pushed; `<version>` and `latest` cover both platforms.

### New

- **A dashboard** at the root of the admin host: Overview, People, Pages, Activity and System. It does nothing the admin API and the CLI cannot ([dashboard](docs/dashboard.md)).
- **Built-in accounts**: passwords, single-use invite and reset links that need no email server, a setup link for the first admin on a fresh instance, and account pages at `/account/` on the apex. On by default when `auth.oidc` is absent ([built-in accounts](docs/identity.md#built-in-accounts)).
- **Passkeys and recovery codes** for built-in accounts. A person signs in with a passkey, and sets a new password with a recovery code when they forget it, without an admin.
- **Page views**: daily totals per page and per file, daily visitors, views through share links, and which members opened a members page, on the dashboard and with `kazari admin views`. No request log, IP address or user agent is stored. The `analytics` section turns it off or changes the retention, 366 days by default.
- **Keys for agents that run unattended.** A key can be limited to slugs (`--slugs 'weekly-*'`), people issue, rotate and revoke their own keys with `kazari keys`, and a key can sign in an MCP connection with its own scopes and expiry. Token lifetimes are set in `auth.tokens`, and `kazari admin grants` lists and revokes OAuth grants ([scheduled and unattended agents](docs/mcp.md#scheduled-and-unattended-agents)).
- **A built-in backup**, `kazari admin backup`, which needs no `sqlite3` binary.
- **Readiness**: `kazari admin ready` and `GET /v1/ready` run the checks of `kazari check` against the running server.
- **An update check**, a daily job that asks GitHub for the newest release and shows it on the dashboard. `admin.update_check: false` turns it off.
- **New commands**: `kazari restore`, `kazari admin identities link|unlink`, and `kazari admin users show|transfer|invite|reset-password|sign-out`. The artifact list takes a search text and a visibility filter, and the audit log takes action and time filters and a cursor.
- **Anchor inserts**: `after` and `before` in `edit_file`, the API and `kazari edit --after|--before` insert lines next to an anchor.
- **Release provenance**: every released file has a build provenance attestation, and the image carries an SBOM. Archives and packages are reproducible from the commit.

### Changed

- **MCP write tools return a summary** (URL, version, visibility and state) instead of the whole artifact record, and edit excerpts no longer repeat the text the agent sent. The skill and the tool descriptions tell agents to edit from the last result instead of reading the file first.
- **Marking another member's artifact stale needs `artifacts:delete`.** Owners and admins are unaffected. Restoring an artifact without files now clears its stale mark unless `keep_stale` is set.
- **Visibility and share links need the new `artifacts:share` scope.** Every stored credential with `artifacts:write` gets it at upgrade.
- **Refresh tokens last 90 days** by default (`auth.tokens.refresh_ttl`).
- **Signing out moved to the MCP host.** `/oauth/signout` on `mcp.<base>` ends the sign-in on every host of that browser; signing out on an artifact host ends only that host's view.
- **Disabling a user revokes the share links they created.** Enabling them again does not restore the links.
- **File lists come in pages** of whole versions, newest first, up to 5,000 files: `next_files_before` in the response goes back as `files_before`.
- **OAuth limits**: redirect URIs and URL client IDs are limited to 2 KiB and `state` to 1 KiB, and clients that never complete a grant are removed after one day.
- **Imports have a size budget** for what rewriting a page adds, 4 MiB or `limits.max_file_bytes` if lower, and fail with `too_large` past it.
- **Members pages send `Cross-Origin-Opener-Policy: same-origin`** and `Cross-Origin-Resource-Policy: same-origin` on every response.
- **Exported OTLP logs redact identities** in paths and quoted error text, as spans already did. Stderr keeps the full values.
- **`serve --local` runs on `kazari.localhost`**, where passkeys work over plain HTTP.
- Text in MCP results no longer escapes `<`, `>` and `&`.

### Fixed

- A publish that fails partway deletes the files it stored, instead of leaving them for the garbage collector.
- A service worker registered by an artifact is replaced once its author can no longer change the artifact.
- Signing out ends every sign-in of the browser, also those finished in another tab.
- Edits that are refused, reads with anchors and `read_file` windows hold a small, fixed amount of memory, whatever the file size.
- Zip archives whose entries add up to more than the archive are refused.
- Errors from the DuckDNS provider no longer contain the account token.
- The CLI replaces control characters in server text in errors and in the import report.
- The operator's admin token and socket no longer make a user involved in the artifacts they hide or transfer.
- Edit excerpts keep an empty last line, two cases of the import rewriter are fixed, and an aborted response is no longer logged as a panic.
- The dashboard's meters and the website's search, menu, tables and code buttons work with a keyboard and a screen reader.

## 0.6.1

Released 2026-11-02.

### Changed

- The MCP server no longer advertises `list_changed`, so clients do not hold a long-lived event stream open waiting for changes that never come.

## 0.6.0

Released 2026-10-31.

Kazari now reports what it does over OpenTelemetry, so an operator can follow an agent's request through the tracing and metrics tools they already run ([metrics](docs/ops.md#metrics)).

### Upgrading

- **Every metric is renamed** to the OpenTelemetry semantic conventions. [Upgrading from before 0.6](docs/ops.md#upgrading-from-before-06) maps the old names to the new.
- **`/metrics` on the admin host needs a token**, `telemetry.metrics.token`. `admin.listen` and the admin socket stay open.

### New

- **Traces** of requests, MCP tool calls, the store, blobs, outbound fetches, jobs and startup, exported over OTLP with HTTP or gRPC. The control plane is sampled in full and artifact hosts at 1%.
- **Metrics** for HTTP and MCP, sign-ins, rate limits, API errors and artifact actions, with gauges for the census, the connection pool, jobs and the certificate.
- **Optional OTLP log export** (`telemetry.logs.otlp`), without identity fields.
- The `telemetry` keys win; unset ones fall back to the standard `OTEL_*` variables. `kazari check` tests the OTLP endpoint, and the repository has an example collector configuration and a Compose profile.

## 0.5.0

Released 2026-10-30.

Agents in a sandbox can now send a whole site from their shell in one request, and this release carries the fixes from the first review of the code.

### Upgrading

- **An admin signs in through a listed email or a linked identity.** An existing admin links by email only when `auth.admin_emails` names the address; any other admin needs an identity linked through the admin API ([provisioning policy](docs/identity.md#provisioning-policy)).
- **Only an admin transfers an artifact**, and a version counts against the owner's quota whoever adds it.
- **Reserved slugs stop serving.** An artifact whose slug is later added to `serve.reserved_slugs` answers with the instance's 404 page.
- **The handles `admin` and `scheduler` are reserved** for new users.
- **Agents in a sandbox with an egress allow-list** need `api.<base>` on it to use archive uploads.

### New

- **Archive uploads to a signed URL.** `begin_upload` with `archive_sha256` and `archive_bytes` returns a single-use URL that takes a zip or tar.gz archive with `curl`, which the agent then publishes with `upload_id` as before.

### Changed

- Changing an artifact that is offline needs read access to it first, under either write policy.
- An invalid authorization request shows an error page instead of redirecting to the client.
- Reusing an authorization code revokes the tokens it was exchanged for.
- OAuth clients that never complete a grant are removed after seven days.

### Fixed

- The sweep no longer purges an artifact restored after it was listed.
- A chunked upload stores exactly the bytes it recorded.
- A tar entry's declared size counts against the bundle limit before it is read.

## 0.4.0

Released 2026-10-28.

Agents can now copy an existing web page and change it, and work with large files over MCP.

### New

- **`import_page`** copies a page with its stylesheets, fonts, images and media under `assets/`, and returns an outline of its sections for the edits that follow. Over REST it is `source_url` on `POST /v1/artifacts`; on the command line, `kazari import`.
- **Files by URL**: `files[].url` on create and update downloads the file before the publish. The `fetch` section of the configuration controls both.
- **`read_file` windows**: `start_line` and `end_line` read part of a text file of any size, with anchors that `edit_file` accepts.
- **`discard_upload`** removes an upload the agent no longer needs.
- **Restore over MCP**: `update_artifact` takes `restore: true`, and `list_artifacts` takes `deleted`.

## 0.3.0

Released 2026-10-27.

Setting up an instance takes a few copy-and-paste steps: packages, an install script, a preflight check and admin commands that need no token on the server itself.

### Upgrading

- **The CLI is rebuilt on one grammar** for `serve`, `check`, the client and the admin commands. The client's `--config` is now `--client-config`.
- **The module path is `github.com/PeterBooker/kazari`**, so `go install` works.
- **`serve --local` replaces `deploy/dev.yaml`.**

### New

- **`kazari check`** tests the configuration, the data directory, the DNS records, the DNS token and the ports before the first start.
- **An admin socket** in the data directory serves the admin API to `kazari admin` on the same host without a URL or a token.
- **Packages and an install script**: `.deb` and `.rpm` packages, and `install.sh`, which verifies the checksums.
- **More DNS providers**: DigitalOcean, Gandi, OVH, Namecheap and DuckDNS.
- **Secrets from files**: any secret key also reads `KAZARI_<KEY>_FILE`.
- `deploy/kazari.yaml` is the short file an instance starts from, `deploy/kazari.reference.yaml` lists every key, and `deploy/compose.yml` runs the published image.

### Changed

- Edits return the changed content, so agents that read only the text of a result see it.

## 0.2.1

Released 2026-10-25.

### Fixed

- claude.ai connects as a custom connector. Kazari refused clients that list grant types it does not offer; it now requires only the ones it uses.

## 0.2.0

Released 2026-10-25.

Pages can now be limited to the people of the organisation, and agents can change a file without sending all of it.

### New

- **Members-only pages**: the `members` visibility serves a page only to people who sign in to the instance in their browser, and to holders of one of its share links.
- **Share links** with an expiry, for people who cannot sign in.
- **`edit_file`** changes part of a text file by matching text or by line anchors from `read_file`, and publishes the result as a new version.
- **A served skill**: the instance's own guide for agents, generated from its configuration.
- **Confirmation before a purge** over MCP, and a **preview card** of a published page in MCP clients that show apps.

## 0.1.0

Released 2026-10-25.

The first release: one Go binary that serves each artifact as its own site at `<slug>.<base>` under a wildcard certificate.

- Immutable versions stored once by SHA-256, with roll back and forward, and `expected_version` and `If-Match` against lost updates.
- A REST API, an MCP server with twelve tools and the `kazari` CLI over one service layer.
- Inline files, tar.gz bundles and chunked uploads.
- A stale, soft-delete and purge lifecycle that can be undone until the purge, recorded in an audit log.
- An OAuth 2.1 server for MCP clients federated to one OpenID Connect provider, and API keys.
- ACME DNS-01 for Cloudflare, Route 53 and Hetzner, certificate files or a proxy in front; SQLite and a blob directory as the only state; Prometheus metrics, quotas and rate limits.
