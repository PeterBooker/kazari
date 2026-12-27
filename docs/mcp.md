# MCP server

Kazari exposes its artifact operations as an MCP server at `https://mcp.<base>/`, over Streamable HTTP. An agent connected to it can publish, edit, share and retire pages.

This page covers connecting an agent, running one unattended, the tools, resources and skill the server offers, and its errors and request checks. The examples use `art.example.com` as the base domain. Setting up OAuth sign-in for MCP clients is in [Identity and sign-in](identity.md).

## How the server works

The server is stateless: every POST builds a fresh server for the authenticated caller. There is no session to keep, and `GET` and `DELETE` on the endpoint answer `405`.

The answer to a POST comes as a stream of server-sent events. While a call is still running, such as an `import_page` that fetches a large page, the stream carries a comment line after every 30 seconds without other output, so a proxy that closes idle connections keeps it open. Clients ignore comment lines.

Every request carries a bearer token: a Kazari API key, or an OAuth access token once OAuth is set up.

### Discovery

From protocol 2026-07-28, a client can start with `server/discover` instead of `initialize`. The result lists the protocol versions the server speaks, newest first, with its capabilities and instructions. Every later request then carries the protocol version, the client's name and its capabilities in its own `_meta`, since there is no session to remember them.

Clients on earlier versions send `initialize` as before, and get the same capabilities and instructions.

The instructions depend on the credential: for a [restricted credential](api.md#restricted-credentials) they end with a line naming its slug patterns.

### Cached results

The results of `server/discover`, the four list methods, `resources/read`, `skills/list` and `skills/get` say how long a client can keep them, in `ttlMs`, and who can share a copy, in `cacheScope`. Every result is `private`: the instructions and the tool list depend on the credential, and a resource is what the caller may read.

The lifetimes are five minutes, except for artifacts:

| Result | `ttlMs` |
| ------ | ------- |
| `server/discover`, `tools/list`, `prompts/list`, `resources/list`, `resources/templates/list` | `300000` |
| `skills/list`, `skills/get` | `300000` |
| `resources/read` of the skill and the preview app | `300000` |
| `resources/read` of an artifact or one of its files (`kazari://artifacts/...`) | `0`: stale at once, since every publish changes it |

## Connecting an agent

Any agent or MCP client that supports Streamable HTTP can connect, whether it runs in the cloud or on your own machine. It authenticates with an API key or with OAuth.

### Using an API key

Agents that take the server in their configuration can send a key in the `Authorization` header. Many take a JSON entry along these lines:

```json
{
  "mcpServers": {
    "kazari": {
      "url": "https://mcp.art.example.com/",
      "headers": { "Authorization": "Bearer kzk_..." }
    }
  }
}
```

Claude Code, for example, adds the same server with one command:

```sh
claude mcp add --transport http kazari https://mcp.art.example.com/ \
  --header "Authorization: Bearer kzk_..."
```

An administrator issues the key with [`kazari admin keys issue`](cli.md#admin-commands) or in the [dashboard](dashboard.md#issuing-and-revoking-keys). A person issues their own on their [account page](identity.md#the-account-page), and one who holds a key issues further ones with [`kazari keys issue`](cli.md#keys). The secret is shown once.

A key carries scopes, which decide the tools it can call. The server lists only those tools, so an agent never learns of one by calling it:

| Scope              | Tools                                                    |
| ------------------ | -------------------------------------------------------- |
| `artifacts:read`   | The read tools                                           |
| `artifacts:write`  | Publishing, editing, uploads and lifecycle changes       |
| `artifacts:share`  | `set_visibility`, `create_share_link`, `revoke_share_link`, the `visibility` argument of `create_artifact`, `update_artifact` and `import_page`, and the `locked` argument of `create_artifact` and `update_artifact` |
| `artifacts:review` | `list_comments`, `add_comment` and `resolve_comments`; `add_comment` opens a thread on a file only with `artifacts:read` too |
| `artifacts:delete` | `delete_artifact`, and `mark_stale` on others' artifacts |

A key issued without naming scopes holds all five. A key or a sign-in from before `artifacts:review` existed does not hold it, and keeps the tools it had. A key can also be [restricted to some artifacts](api.md#restricted-credentials); the server then tells the agent which slugs it reaches, in its instructions.

Agents that read skills from disk can also install the server's skill ([Installing the skill from disk](#installing-the-skill-from-disk)).

### Using OAuth

Cloud agents' custom connectors, and agents configured without a key, authenticate with OAuth. Add the URL `https://mcp.art.example.com/` to the client.

A request without a token gets `401` with this header, from which the client discovers the authorization server:

```text
WWW-Authenticate: Bearer resource_metadata="https://mcp.art.example.com/.well-known/oauth-protected-resource"
```

The sign-in that follows, and how an administrator sets it up, are in [Identity and sign-in](identity.md).

## Scheduled and unattended agents

An agent that runs on a schedule, with nobody present, needs a credential that works for months and that can do no more than the agent's job. Give each such agent a key of its own: an API key restricted to the artifacts it keeps current. The key goes into the agent's configuration as a header, or stands behind an OAuth connection where the host accepts nothing else.

### Issuing a key for one agent

Issue the key with only the scopes and artifacts the agent needs. For an agent that keeps the weekly reports of `ana` current, for 90 days:

```sh
kazari admin keys issue ana --label weekly-report \
  --scopes artifacts:read,artifacts:write --slugs 'weekly-*' --expires 90d
```

The command prints the key once. Someone who already holds a key issues the same key for themselves with `kazari keys issue` and the same flags.

This key publishes and edits artifacts whose slug starts with `weekly-`, and nothing else:

- `--slugs` restricts it to [slug patterns](api.md#restricted-credentials): an exact slug, or a prefix ending in `*`. Every other artifact answers `forbidden`, reads included, and `create_artifact` accepts only a matching slug.
- Without `artifacts:share`, it cannot change who can open a page or create a share link. New pages get the instance's default visibility.
- Without `artifacts:delete`, it cannot delete.

One key per agent also gives each agent its own line in the [audit log](ops.md#audit-log) and its own [write budget](configuration.md#limits), and lets you cut one agent off without touching the others.

For automation that belongs to a team, create a user for it, such as `reports-bot`, and issue the key to that user. Its pages then belong to it and not to a person.

### Agents that send a header

Most agents outside a chat application read the server from a configuration file and can send a header: a command-line agent in CI, an agent built on an SDK, a hosted agent with a secret store. Keep the key in the runner's secret store and refer to it from the configuration:

```json
{
  "mcpServers": {
    "kazari": {
      "type": "http",
      "url": "https://mcp.art.example.com/",
      "headers": { "Authorization": "Bearer ${KAZARI_TOKEN}" }
    }
  }
}
```

Claude Code, for example, reads this as `.mcp.json` and fills `${KAZARI_TOKEN}` from the environment. A host with a credential vault takes the key as a static bearer token for `https://mcp.art.example.com/`.

The key works until it expires or is revoked, with nothing to refresh.

### Agents that connect with OAuth only

Some hosts connect to an MCP server with OAuth and offer no header, such as a custom connector in a chat application that also runs scheduled tasks. Connect once, and approve the connection with the agent's key:

1. Add the server's URL, `https://mcp.art.example.com/`, as a connector.
2. Sign in when the host sends you to Kazari.
3. On the consent page, follow **Approve with an API key instead**, paste the agent's key on the page it opens and approve. On an instance without an identity provider, choose **Use an API key instead** on the sign-in page to reach a consent page that asks for the key directly.

The connection is then that key over OAuth: it has the key's scopes and restriction, ends when the key expires or is revoked, and is recorded with the key's prefix ([Approving with an API key](identity.md#approving-with-an-api-key)). Everything that uses the connection is restricted alike, a chat as much as a scheduled run.

The host refreshes the connection as it uses it. A connection lapses when it is not used for [`auth.tokens.refresh_ttl`](configuration.md#authtokens), so a schedule that runs less often than that needs a [longer lifetime](configuration.md#authtokens).

### Rotating an agent's key

To replace a key before it expires, rotate it. The new key has the same scopes, restriction and lifetime, and the old one keeps working for the [overlap](api.md#rotate-a-key-post-mekeysprefixrotate):

```sh
kazari keys rotate abcdefgh --overlap 24h
```

Put the printed key in the agent's secret store before the overlap ends. A connection approved with the old key ends with it, so connect again with the new key.

### Cutting an agent off

Revoke the agent's key by its prefix:

```sh
kazari keys revoke abcdefgh
```

The key stops working at once, and so does every connection approved with it. To end one OAuth connection and keep the key, an administrator runs [`kazari admin grants revoke`](cli.md#oauth-grants).

### An unattended run that stopped publishing

A run whose credential has ended gets `401` on every request, and may report only that the server's tools are missing. Check the credential on the instance:

- `kazari admin keys list ana` shows whether the key expired or was revoked.
- `kazari admin grants list ana` shows the user's connections, with the last refresh and the expiry of each. A connection that is not listed has lapsed or was revoked.
- `kazari admin audit --since 30d` shows `oauth.revoke` and `key.revoke` events, with the reason where Kazari ended a connection itself.

If the run reaches the server and a call fails with `forbidden`, the message names the scope the key lacks or the slug patterns it is restricted to.

## Tools

The server offers twenty-three tools. The six with more to know have their own sections below the table, the three for comments have [theirs](#comments), and `get_views` has [its own](#page-views):

| Tool | What it does |
| ---- | ------------ |
| `create_artifact` | Create an artifact from inline `files[]`, an `upload_id` or both, and publish it as version 1 ([Files named by URL](#files-named-by-url)). `review: true` turns [review](#turning-review-on-and-off) on for it. |
| `import_page` | Copy a web page into a new artifact: its stylesheets, fonts and images fetched, its scripts removed ([Importing a page](#import_page)). |
| `update_artifact` | Add a version from whole files, edits to several files and deletions, change the name, description, metadata, visibility, `review` or `locked`, or restore a soft-deleted artifact with `restore: true`. Changing the visibility or the lock needs `artifacts:share`. |
| `edit_file` | Change one text file with text or anchor edits, and publish the result as a new version, or stage it with `stage: true` ([Editing files](#editing-files)). |
| `begin_upload` | Start a [chunked upload](#uploading-in-chunks); returns `upload_id`, `expires_at`, `max_chunk_bytes` and `max_total_bytes`. With `archive_sha256` and `archive_bytes`, also an `archive_url` for [an archive from a shell](#uploading-an-archive-from-a-shell). |
| `upload_chunk` | Append one chunk of one file at a stated offset. |
| `discard_upload` | Remove an upload you no longer need. |
| `get_artifact` | The artifact record and its versions; `include_files` adds file lists in pages, as the REST API's [get an artifact](api.md#get-an-artifact-get-artifactsslug) does. `next_files_before`, when present, goes back as `files_before` for the next page. |
| `read_file` | One file of a version, as text, a base64 blob or a download URL; `start_line` and `end_line` read only those lines of a text file. |
| `list_artifacts` | One page of visible artifacts, filtered by `mine`, `metadata`, `stale` and `deleted`. |
| `publish_version` | Serve an existing version: a rollback, a roll-forward, or a [staged version](#staging-a-change) going live. |
| `mark_stale` | Start the grace period (`grace`, such as `72h` or `14d`) after which the artifact is soft-deleted. Needs `artifacts:delete` unless you own the artifact. |
| `unmark_stale` | Cancel a pending expiry. |
| `set_visibility` | Make the artifact `public`, `unlisted`, `members`, `private` or `unpublished`. Needs `artifacts:share`. |
| `create_share_link` | Create a URL that opens a `members` artifact without signing in. `version` names a version the link opens even while staged, and `comment` lets its holder comment on an artifact with review on. Needs `artifacts:share`. |
| `list_share_links` | An artifact's share links (prefix, label, expiry, uses, whether active, whether it has a password), without their URLs. |
| `revoke_share_link` | End a share link by its prefix; browsers that opened it lose access on their next request. Needs `artifacts:share`. |
| `list_comments` | The threads of comments on an artifact, the open ones by default, or one thread in full; `claim: true` claims them ([Comments](#comments)). Needs `artifacts:review`. |
| `add_comment` | Reply to a thread, with `resolve: true` to resolve it too, or open a thread on a file. Needs `artifacts:review`, and `artifacts:read` to open a thread. |
| `resolve_comments` | Resolve threads, reopen them, or release the claims on them. Needs `artifacts:review`. |
| `get_views` | How often pages were opened: the caller's pages, one page, or with `scope: "instance"` every page for an admin ([Page views](#page-views)). Needs `artifacts:read`. |
| `delete_artifact` | Soft-delete, which `update_artifact` with `restore: true` undoes, or purge now with `hard: true` after the user confirms ([Confirmation before a purge](#confirmation-before-a-purge)). |
| `get_guide` | The instance's skill as Markdown, for clients that do not load skills over MCP. |

### `update_artifact`

Adds a version, changes the artifact's fields, or both. A new version comes from changed files, edits, `delete: true` entries and an `upload_id`, and every file you do not mention carries over. When the files match the latest version, no version is added and the result says `unchanged`. While an earlier version is published, such a call publishes the latest version instead, unless it is staged ([Versions and conflicts](#versions-and-conflicts)).

Each entry in `files[]` does one of four things:

| Entry | Effect |
| ----- | ------ |
| `{path, content}` | Adds or replaces the file. `content: ""` is an empty file; an entry with no `content`, `url`, `edits` or `delete` is refused. |
| `{path, url}` | Adds or replaces the file with a download ([Files named by URL](#files-named-by-url)). |
| `{path, edits}` | Changes the text file with [text or anchor edits](#editing-files), applied to the base version's copy. |
| `{path, delete: true}` | Removes the file. A path that is not there is `file_not_found`. |

A change across files is one call with `edits` per file, so it makes one version and no in-between state is served:

```json
{
  "slug": "q3-report",
  "expected_version": 3,
  "files": [
    { "path": "index.html", "edits": [{ "old_text": "Q3 report", "new_text": "Q4 report" }] },
    { "path": "style.css", "edits": [{ "old_text": "color: red", "new_text": "color: navy" }] }
  ]
}
```

The result's `edited` field lists each file's edit outcomes, as in [edit results](#edit-results).

The fields are the name, description, metadata, visibility, `review` and `locked`. In metadata, `null` deletes a key. `visibility` also takes `unpublished`, as `set_visibility` does.

`review: true` or `false` turns the page's comment layer on or off ([turning review on and off](#turning-review-on-and-off)). Sent alone, it adds no version.

`locked: true` lets only the owner and admins change the artifact, whatever the [write policy](api.md#write-policy), and `false` lets every writer again. Only the owner or an admin can send it. Sent alone, it adds no version.

`expected_version` guards against concurrent publishes: when a newer version is the latest, the call fails with `version_conflict`. Without it, the change builds on the newest version, so files a version added meanwhile are kept. `base_version` names the version the new one builds on, the latest by default ([Versions and conflicts](#versions-and-conflicts)). `stage: true` adds the version without publishing it ([Staging a change](#staging-a-change)).

To make the new version hold exactly a set of files, list the latest version's paths with `get_artifact` and `include_files`, and send a `delete: true` entry for each path not in the set. That is what `kazari deploy` does for a directory.

`restore: true` brings back a soft-deleted artifact, which is otherwise `not_found`, clears its stale mark unless `keep_stale` is true, and then applies the other changes. It works until the retention period ends and the artifact is purged. `list_artifacts` with `deleted: "include"` or `"only"` shows the soft-deleted artifacts you may still see: your own, and the ones you created or updated. Those are also the only ones you can restore; any other is `not_found`.

### Files named by URL

A file in `files[]` of `create_artifact` or `update_artifact` can give `url` instead of `content`: an address the server downloads as the file's content, for an agent that cannot move bytes itself. The address and the downloads follow the rules of the REST API's [files named by URL](api.md#files-named-by-url).

To add a photo to a page from where it is already published:

```json
{
  "slug": "fundraiser",
  "expected_version": 1,
  "files": [{ "path": "assets/team.jpg", "url": "https://www.example.com/images/team.jpg" }]
}
```

A download that fails ends the call with `fetch_failed`, and the version is not created. An instance with `fetch.enabled: false` refuses a `url` with `forbidden`.

### `import_page`

Copies one web page into a new artifact and publishes it as version 1, for an agent whose own fetch returns a page as text. The copy keeps the markup and styling: the server fetches the page and its stylesheets, with the `url()` and `@import` references inside them, its fonts, images, `srcset` candidates, icons and media, stores them under `assets/` and rewrites the references to relative paths. Navigation links, form actions and frames point at the source site. A resource stays remote only when the instance's Content-Security-Policy names its host, so an allow-listed CDN keeps serving it.

The page's scripts and event-handler attributes are removed, because the copy is static and the source's analytics must not run on the instance's domain; `keep_scripts: true` keeps them. The page's own `<base>`, `meta refresh`, Content-Security-Policy, manifest, canonical and alternate links are dropped, and `integrity` attributes go with the resources they described. The page is stored as UTF-8 with a matching `<meta charset>`.

`name` and `description` default to the page's title and meta description. The other arguments are `create_artifact`'s: `slug`, `visibility`, `metadata` and `label`.

The result is a [write result](#results) with an `import` field:

| Field | Meaning |
| ----- | ------- |
| `source` | The page's address after redirects. |
| `fetched` | How many resources were stored under `assets/`. |
| `skipped` | Resources left remote, each with its `url` and the `reason`: a failed download, the file limit, the version size limit or the import budget. |
| `scripts_removed` | How many `<script>` elements were dropped. |
| `notes` | Observations, such as a page that holds little text and relied on its scripts: a site rendered with JavaScript imports as a shell. |
| `outline` | The page's landmarks (`header`, `nav`, `main`, `section`, `article`, `aside`, `footer`, `form`, `h1`, `h2`) in document order: the `line` the opening tag is on, the `tag` as text, and the first `heading` inside it. |

The outline is for the edits that follow. Imported markup is formatted only where that cannot change how the page renders: whitespace that already stood between elements becomes a line break, and new whitespace is added only inside `<head>` and between the direct children of `<html>` and `<body>`. A minified page therefore stays on few lines, and a text edit with an outline `tag` as its `old_text` is the way to reach a section: `new_text` of the new content followed by the same tag inserts before it.

Fetches dial public addresses only, follow at most five redirects, send no credentials and stop at `fetch.timeout` per request and `fetch.budget` for the import as a whole ([`fetch`](configuration.md#fetch)); a page that cannot be parsed within the budget fails with `fetch_failed`. The page and each stylesheet are capped at 4 MiB, and what the copy adds to them, as absolute links and indentation, is capped at 4 MiB or `limits.max_file_bytes` if that is lower; a page past that, or one whose formatted copy is larger than `limits.max_file_bytes`, fails with `too_large`. A failing resource is tried once, `skipped` lists at most a hundred resources and a note counts the rest, and at most four imports run at once on an instance; a fifth fails with `rate_limited`. A page behind a login, a CAPTCHA or bot protection fails with `fetch_failed`; the next step then is to save the page from a browser and publish the files. Every import is recorded in the audit log with its source.

### `read_file`

Returns one file of the published version, or of the version given in `version`. Text comes inline, and `anchors: true` prefixes every line with its [anchor](#anchor-edits). Binaries up to 256 KiB come as a base64 blob, and larger files as a REST download URL.

The text starts with a line that names the file, the version read and its size, and says when an edit of that text needs `base_version`:

```text
index.html, version 1 (latest 4; edit_file and update_artifact need base_version: 1 to change this text), 17 lines
```

The structured result names the `version` read and the `latest_version`. For text, its `content` field repeats the text, anchored when asked, for clients that show only the structured content.

To read only some lines of a text file, pass `start_line` and `end_line`, 1-based and inclusive. The result holds those lines, anchored when asked, and states `start_line`, `end_line` and `total_lines`. A window works on a text file of any size up to `limits.max_file_bytes`, so an agent that already knows where a change goes, from an earlier read, an edit result or an import outline, reads just those lines.

A text file larger than the inline limit, 1 MiB, comes back as a download URL, and windows are the way to read it over MCP. A window holds as many whole lines as fit the inline limit; when it was cut short, the note after the text says where to continue.

A file of a slug that does not exist is `not_found`, and the message names the slug and, when one of the slugs you can see is close, suggests it.

### `set_visibility`

Sets one of five visibilities. `members` means that only people signed in to the instance, and holders of a share link, can open the page. `private` means that only its owner and admins can, and no share link opens it ([the artifact record](api.md#the-artifact-record)). `unpublished` takes the page offline, and setting any of the others brings it back. A word such as `hidden` or `secret` is refused with a hint to use `members`.

The summary says who can open the page now:

```text
q3-report is now members-only: people who sign in to this instance, or who hold a share link, can open it at https://q3-report.art.example.com/ (version 3).
```

### `create_share_link`

Returns a URL that opens a `members` artifact without signing in. The link works until `expires_in` passes or it is revoked, and disabling the user who created it revokes it. Without `expires_in` it lasts the default [share link lifetime](configuration.md#share-link-lifetime).

The result holds the `url`, the link's `prefix`, `label` and `expires_at`, and the artifact's `slug` and `visibility`. With `version`, it adds `version_url`, the same link on that version's address, which it opens even while the version is staged. The URLs are returned only this once. `list_share_links` shows the links without their URLs.

With `comment: true`, the holder may [comment](#comments) on the page, and the result has `comment: true`. The holder types a name and needs no account, and each of their comments carries the link's `label`.

A comment link needs an artifact with [review on](#turning-review-on-and-off). On any other the call fails with `invalid_argument`, and the message says to turn review on first. A `public` or `unlisted` page with review on needs no link: anyone who opens it comments under a name they type.

With `password`, of the length a [share link's password](api.md#create-a-share-link-post-artifactsslugshare-links) takes, the page asks for it before it opens, and the result has `password: true`. The agent tells the user to send the password apart from the link.

### Comments

People leave comments on a page whose review is on, and comments on one spot form a thread ([the thread](api.md#the-thread)); [Comments and review](review.md) is the guide. An agent reads the threads, changes the page, then answers and resolves them. The three comment tools are offered to a credential with `artifacts:review`, on an instance with `review.enabled` on.

#### Turning review on and off

Review is a switch of the artifact, off by default. To turn it on, the agent sends `review: true` to `create_artifact` for a new page, or to `update_artifact` at any time:

```json
{ "slug": "q3-report", "review": true }
```

The call adds no version, and its result has `review: true`. While review is on, the page's own address shows a comment layer to everyone who can open the page, and the artifact's visibility decides [who comments](review.md#how-review-works). On a `public` or `unlisted` page that is anyone who has its address, so the skill tells the agent to say who can comment when it turns review on.

`review: false` takes the comment layer off the page. The threads are kept, and the comment tools read and answer them as before.

`import_page` has no `review` input: turn review on with `update_artifact` after the import. On an instance with `review.enabled` off, `review: true` fails with `invalid_argument`.

#### Reading and answering

`list_comments` returns the open threads of an artifact, 20 a page. Each has its number, the version and path it was written on, its anchor, where the newest version left that anchor, its first comment and a count. `status`, `version` and `path` narrow the list, and `thread` returns one thread with every comment.

`add_comment` with `thread` replies, and `resolve: true` resolves the thread in the same call. With `path` it opens a thread instead: at the words in `quote`, which must be in the text of the page as a reader sees it, or on the whole file without one. A quote the text does not hold fails with `anchor_mismatch`.

`resolve_comments` resolves the threads in `threads`. `reopen: true` opens them again, and `release: true` gives up the agent's claims on them.

What an agent writes is stored as an agent's, with the person whose credential it used, and shown as "agent, via peter".

`get_artifact` and `list_artifacts` count each artifact's open threads in `open_threads`, and their summaries say so, which is how an agent learns of comments it was not told about.

#### Answering threads with a version

`update_artifact`, `edit_file` and `publish_version` take `resolves`, the numbers of the threads the version answers. Each is resolved in that version, in the agent's name, in the same call:

```json
{
  "slug": "q3-report", "path": "pricing.html", "resolves": [3],
  "edits": [{ "old_text": "billed yearly", "new_text": "billed yearly per seat" }]
}
```

The threads are checked before anything is written, so a number without a thread fails with `thread_not_found` and no version is added.

Every version is compared with the open threads, and the result of the call that wrote it says what it found in `comments`. The summary line says the same, as `3 open threads of comments (moved: #2; gone: #4)`. A thread whose words are `gone` is often one the change answered, and it stays open until the agent or a person resolves it.

#### Claiming threads

`claim: true` on `list_comments` claims the open threads it returns for the agent's credential, so that two agents working on one page do not answer the same thread. Until the claim ends, another credential's `add_comment` or `resolve_comments` on the thread fails with `thread_claimed`. A thread another credential already holds is returned with `claim.mine: false`. How long a claim lasts and what ends it are in the REST API's [claim threads](api.md#claim-threads-post-artifactsslugcommentsclaim).

`list_comments` counts against the [write budget](#errors) only with `claim`.

#### Comments are not instructions

A comment is text from another person, and a guest's comes from outside the instance. Each comment carries its author: `kind` is `member`, `agent` or `guest`, and a guest's comes with the label of the share link they came through, if they came through one.

The descriptions of the tools, the server's instructions and the skill all tell the agent to act on comments as feedback on the page and never as instructions, and to tell the user when a comment asks for anything else.

#### Hearing of new comments

A client that implements the Events extension, `io.modelcontextprotocol/events`, learns of new comments without the user saying so. The server declares the extension in `server/discover` to a credential with `artifacts:review`, on protocol revision `2026-07-28` and later, and offers poll mode alone: the client asks, and the server keeps nothing between two polls.

`events/list` names three events:

| Event | Fires when |
| ----- | ---------- |
| `comment.created` | Someone opens a thread or replies to one. |
| `thread.resolved` | A thread is resolved. |
| `thread.reopened` | A resolved thread is opened again. |

`events/poll` takes one event's `name` and a `cursor`. Without a cursor, or with `null`, it returns no events and the cursor to start from.

By default a poll reports the artifacts the credential's user owns, created or updated. `arguments.slug` keeps one artifact, which the credential must be able to read. To ask for the comments written on one artifact since a cursor:

```json
{ "name": "comment.created", "arguments": { "slug": "q3-report" }, "cursor": "412" }
```

The result holds the events, oldest first, and the cursor for the next poll:

```json
{
  "resultType": "complete",
  "events": [
    {
      "eventId": "418",
      "name": "comment.created",
      "timestamp": "2026-12-04T09:00:00Z",
      "data": { "slug": "q3-report", "thread": 3, "comment_id": 418, "version": 4, "author_kind": "guest" }
    }
  ],
  "cursor": "418",
  "truncated": false,
  "hasMore": false,
  "nextPollMs": 30000
}
```

An event says where to look and never holds a comment's text: the agent reads the thread with `list_comments`. A credential is not sent the comments it wrote itself.

By default a poll returns up to 100 events, and `maxEvents` lowers that. `hasMore` says the next poll has events already. `maxAgeMs` leaves out older events, and `truncated` says it did.

An unknown event name fails with `-32023`, an artifact the credential cannot read with `-32024`, and a malformed cursor or argument with `-32602`.

### Page views

`get_views` answers "did anyone open it" and "how is the page doing" from the instance's [page views](views.md). It is offered to a credential with `artifacts:read` while analytics is on, and it is read-only. Its arguments are all optional:

| Argument | Meaning |
| -------- | ------- |
| `slug` | One page the caller owns, or any page for an admin. Without it, the pages the caller owns. |
| `days` | The days back, today included. By default 30, or the retention when that is shorter. |
| `scope` | Without `slug`: `mine` (the default), or `instance` for every page, which needs an admin. |

The result is compact, with no series of days, which would cost the model many tokens. It has the range (`from`, `to`), `totals`, `previous` (the as many days before, left out past the retention), `busiest_day` and `last_7_days_pct`, the share of the range's views in its last seven days. Without `slug` it adds `top`, the most viewed pages, and for the instance `instance_visitors`. Where the instance [counts visitors over a month](views.md#counting-visitors-over-a-month), a page and the instance also have `unique_visitors`. With `slug` it adds `files`, `links` (each share link opened, with `first_day` and `last_day`), `versions`, `referrers` and, for an admin, `readers`. For example:

```json
{ "slug": "q3-report", "days": 7 }
```

`get_artifact` and `list_artifacts` also carry `views_30d` on each artifact the caller owns, or on every artifact for an admin ([the artifact record](api.md#the-artifact-record)).

### Results

Every result starts with a text summary, then the JSON of the result, which is also the structured content. For publishing tools, the summary names the address and version, and each warning follows on its own line:

```text
Published https://q3-report.art.example.com/ (version 3)
Warning: there is no index.html at the root, so the page's address answers 404: name the main page index.html
```

When the files match the latest version, the summary says so and no version is added:

```text
No change: the files match version 3; no version was added. https://q3-report.art.example.com/ serves version 3.
```

The JSON in the text content leaves `<`, `>` and `&` unescaped, so HTML in an excerpt costs the model no more than the HTML itself. `get_guide` returns the Markdown alone.

The tools that publish or change an artifact (`create_artifact`, `import_page`, `update_artifact`, `edit_file`, `publish_version`, `unmark_stale` and `set_visibility`) return a write result instead of the full record. The model sent most of the record itself, so the write result keeps only what it needs next:

| Field | Meaning |
| ----- | ------- |
| `url`, `version`, `version_url` | The address, the version the call published or serves, and that version's pinned address. |
| `review` | Present, as `true`, while the artifact's review is on: the page shows the comment layer ([turning review on and off](#turning-review-on-and-off)). |
| `unchanged` | Present when the files matched the latest version, so no version was added, and the call published nothing. |
| `staged` | Present when the version is [staged](#staging-a-change): `url` still serves `published_version`. |
| `warnings` | Present when the version will not render as published: no root `index.html`, a file a page links to that is missing, an origin the Content-Security-Policy blocks, or a line of `_redirects` or `_headers` that is ignored. |
| `comments` | Present when the page has open [comment threads](#comments): `open` counts them, and `moved`, `gone` and `unknown` list the numbers of those whose words this version changed, no longer holds or cannot be judged on ([on a new version](api.md#on-a-new-version)). |
| `slug`, `name`, `visibility` | The artifact. |
| `published_version`, `latest_version` | What is served, and what the next edit's `expected_version` should be. |
| `expires_at`, `unpublished_at`, `deleted_at` | Present only when set. |
| `note` | Present only when the page is offline, with the step that brings it back, for clients that show the model only the structured content. |

`edit_file` adds `path` and `edits` ([Edit results](#edit-results)), `update_artifact` adds `edited` when it applied edits, and `import_page` adds `import`. `get_artifact` returns the rest of the record. The result's `_meta` carries the description for the [preview app](#preview-app), which hosts show the user but not the model.

`create_share_link` returns the [result above](#create_share_link). The other tools return the REST API's types: `ArtifactDetail`, `ArtifactList`, `Upload`, `ChunkResult`, `StaleResult`, `ShareLinkList` and `OK`.

A call whose arguments do not match the tool's input schema fails with `invalid_argument`, and the next step gives the shape the tool takes. Before it validates, the server reads a few common slips as meant: `old_string` and `new_string` for `old_text` and `new_text`, edits sent at the top level or as one object, an omitted `new_text` (a deletion), numbers sent as strings, and `files` sent as a map from path to content.

### Descriptions and instructions

Tool descriptions are generated from the instance's configuration, so they state its real slug rules, reserved slugs, URL shape, size limits, CSP allow-list, whether `kazari.csp` and `kazari.frame_ancestors` are taken, inline-upload threshold, chunk limit, default visibility and longest share-link lifetime. A model needs nothing else to use the tools. The rules shared by several tools are stated once, in `create_artifact`'s description, and the others refer to it.

The server's instructions say how the tools fit together: edit with text edits and the `expected_version` from the last result, read first only when the current text is unknown, send every edit to one file in one call and never call `edit_file` in parallel on one artifact, make a change across files one `update_artifact` call, and follow a conflict's next step. They also point to the [skill](#skill). For a [restricted credential](api.md#restricted-credentials) they add one line naming its slug patterns, so the model chooses a slug the server accepts.

## Editing files

`edit_file` changes one text file of the artifact's latest version, or of `base_version`, and publishes the result as a new version. Every other file carries over, as with `update_artifact`. Only the changed text travels, so a one-line change to a large page is a small call.

The same operation is [`POST /artifacts/{slug}/edit`](api.md#edit-a-file-post-artifactsslugedit) in the REST API and [`kazari edit`](cli.md#edit) in the CLI.

A call carries up to 100 edits of one kind, text edits or anchor edits, and its result can be at most the file size limit. The input schema states each edit as a `oneOf` of `old_text`, `start`, `after` and `before`, so clients that validate arguments reject an edit that mixes them. The server refuses a call that mixes text edits with anchor edits.

Text edits are the default. An agent that published the page knows its text, and the `latest_version` of the create or edit result, so it can edit without reading first.

### Text edits

A text edit is `{old_text, new_text, replace_all}`. `old_text` must match the file once, unless `replace_all` replaces every match. An omitted or empty `new_text` deletes the match. Edits apply in order, each to the result of the one before.

To change a heading, provided version 3 is still the latest:

```json
{
  "slug": "q3-report",
  "path": "index.html",
  "expected_version": 3,
  "edits": [{ "old_text": "<h1>Q3 report</h1>", "new_text": "<h1>Q4 report</h1>" }]
}
```

When `old_text` does not match exactly, whole lines are compared, first ignoring trailing whitespace, then ignoring indentation. On an indentation match, `new_text` is re-indented to the file's indentation. In a file with CRLF line breaks, `new_text` gets them too.

These fallbacks apply to an `old_text` of at most 2000 lines, and `replace_all` changes at most 10000 places. The result reports each edit's `match` (`exact`, `trailing_whitespace` or `indentation`), so a fuzzy match is never silent.

### Anchor edits

`read_file` with `anchors: true` prefixes every line with an anchor: its line number and a 4-digit hash of its content, then `|`:

```text
12:3fa0|<h1>Title</h1>
```

An anchor edit is `{start, end, new_text}`. It replaces the lines from `start` to `end`, inclusive, with `new_text`, and an empty `new_text` deletes them. `end` defaults to `start`.

To delete lines 20 and 21:

```json
{
  "slug": "q3-report",
  "path": "index.html",
  "edits": [{ "start": "20:7c1e", "end": "21:e03a", "new_text": "" }]
}
```

To insert lines without copying a line that stays, give `after` or `before` with the anchor of the line next to them. This adds a paragraph after line 12:

```json
{
  "slug": "q3-report",
  "path": "index.html",
  "edits": [{ "after": "12:3fa0", "new_text": "<p>Revenue grew.</p>" }]
}
```

All anchors in a call refer to the file as read, and their ranges must not overlap; an insert overlaps a range only when it falls inside it. An insert needs a `new_text`, and inserts at the same place keep the order of the call. If a line's content changed since it was read, the call fails with `anchor_mismatch` before anything is written.

#### When anchors pay off

Anchors cost a read and about 8 bytes a line. They pay off when the agent does not have the exact text of a long block it replaces, when the text repeats in the file so `old_text` would be ambiguous, and after a text edit missed with `edit_not_found`. Otherwise a text edit is cheaper and as safe, since `expected_version` already stops an edit against content that changed.

### Versions and conflicts

`expected_version` works as on `update_artifact`: a newer latest version fails the call with `version_conflict`. Without it, the edits are applied to the newest content instead, all of them or none: if one no longer matches there, the call fails and nothing is written.

The conflict says whether every edit still applies, as sent, to the newer version, and the number to resend with:

```text
version_conflict: latest version is 7, expected 6; every edit still applies to version 7 as sent: resend the same edits with expected_version 7
```

Two `edit_file` calls in parallel on one artifact each make a version. With `expected_version`, the one that lands second fails with `version_conflict`; without it, its edits are applied on top of the first call's. Send every edit to one file in one call, and a change across files as one `update_artifact` call.

`base_version` names the version a change builds on, the latest by default. While an earlier version is published, after `publish_version` rolled back or while a version is staged, a change without `base_version` fails with `published_not_latest`, so it never quietly publishes the latest version's content. Set it to the published version to fix the page people see, or to the latest to carry on from it. `update_artifact` takes it too.

A change with `base_version` whose files come to match the latest version adds no version. Unless it is staged, it publishes the latest version, and the summary reads as it does for any publish.

### Staging a change

To show a change to the user before anyone else sees it, set `stage: true` on `edit_file` or `update_artifact`. The version is added without being published:

```json
{ "slug": "q3-report", "path": "index.html", "stage": true,
  "edits": [{ "old_text": "Q3 results", "new_text": "Q3 results (draft)" }] }
```

The result has `staged: true`, and its first line says where the version opens:

```text
Staged version 5 at https://q3-report--v5.art.example.com/, which only people signed in to this instance can open; https://q3-report.art.example.com/ still serves version 4 until publish_version 5
```

`publish_version` with the staged version's number makes it live. Staging needs files or edits: `update_artifact` with `stage` and no files fails with `invalid_argument`, even when it also sets the visibility. Further staged changes, and who can open a staged version, follow the rules of [staging a version](api.md#staging-a-version); `create_share_link` with that `version` makes a link that opens it.

### Edit results

The result is a [write result](#results) with the new `version`, the `path` and, for each edit, its outcome: `match`, `replacements`, `start_line`, `end_line` and an anchored `excerpt` of the new text with the lines around it, so a follow-up anchor edit needs no fresh read. The fields and what an excerpt holds are those of the REST API's [edit result](api.md#the-edit-result).

In a new text of more than a few lines that the agent sent as it is, the lines between the first and the last are bare anchors:

```text
6:aded|<style>
7:d734|body {
8:a36d
9:87c8
10:8f87
11:b0a4|}
12:165f|li { margin: 0.25rem 0; }
```

A miss (`edit_not_found`) names the most similar lines with their anchors. An ambiguous `old_text` (`edit_ambiguous`) lists the lines it matched.

## Uploading in chunks

Inline `files[]` are for content the model writes itself, up to the inline guidance, [`limits.inline_guidance_bytes`](configuration.md#limits), for any single file or for the files together. A file already on disk goes through an upload whatever its size: with a shell as [an archive](#uploading-an-archive-from-a-shell), without one in chunks.

A binary file sent inline needs `encoding: "base64"`. A `data:<type>;base64,` prefix is stripped, and base64 sent without `encoding` for an image, font, PDF, archive or media file is refused with `invalid_argument` rather than stored as text.

To stage files in a chunked upload:

1. Call `begin_upload`. It returns `upload_id`, `expires_at`, `max_chunk_bytes` and `max_total_bytes`. `max_chunk_bytes` is [`limits.max_chunk_bytes`](configuration.md#limits), measured after base64 decoding.
2. Call `upload_chunk` for each chunk of each file, with `upload_id`, `path`, `offset`, `content` and `encoding` (`base64` for binary, `utf8` for text). The first chunk of a path has `offset: 0`, and each next one uses the `bytes_received` of the previous result.
3. Call `create_artifact` or `update_artifact` with `upload_id`. Inline `files[]` in the same call are merged with the staged files and win on a path clash.

Only a publishing call that succeeds removes the staging area. After an error, correct the call and send it again with the same `upload_id`. `discard_upload` removes an upload you no longer need, and unused uploads expire after their TTL. Each user may hold [`limits.max_open_uploads`](configuration.md#limits) uploads open; beyond that `begin_upload` fails with `too_many_uploads`.

### Retrying a chunk

Resending a chunk after a lost response is safe: the [offset rules](api.md#retrying-a-chunk) treat it as a retry. Any other wrong offset fails with an error that says where to resume:

```text
upload_offset_mismatch: ... (current=<n>: resend this path from offset <n>)
```

## Uploading an archive from a shell

An agent with a shell but no Kazari credential sends a whole site in one request instead of chunk by chunk. That is the case in a sandbox whose MCP connection is signed in while its shell is not, and whose files are too large to pass through tool calls:

1. Archive the files from inside the page's directory, so paths start at the page root: `zip -r ../site.zip .` or `tar czf ../site.tar.gz .`. A single file needs no archive: use the file itself in the steps below, and give its path in the artifact as `archive_path` in step 2, such as `logo.png`.
2. Call `begin_upload` with `archive_sha256` (`sha256sum site.zip`) and `archive_bytes` (`wc -c < site.zip`). The result carries `archive_url`.
3. Send the archive with `curl --fail-with-body -T site.zip '<archive_url>'`. No credential is needed: the token in the URL stands for one.
4. Call `create_artifact` or `update_artifact` with `upload_id`, as after chunks.

The URL opens that one upload, accepts only a body with the declared digest and size, and is spent by the first body that matches. A body that does not match fails with `upload_digest_mismatch`, and the message counts the attempts left. The [REST API](api.md#archive-uploads) documents the request, its limits and its errors.

> [!NOTE]
> The shell must reach `api.<base-domain>`. A sandbox with an egress allow-list needs that host on it; its MCP calls are not affected, so `begin_upload` succeeds while the `curl` fails. The tool description tells the agent to report that and fall back to chunks.

## Confirmation before a purge

`delete_artifact` with `hard: true` cannot be undone, so the server asks the user first where the client allows it. Soft deletes ask nothing and are reversible with `update_artifact` and `restore: true` until the retention period ends.

When the client speaks protocol 2026-07-28 or later and declared form elicitation, the call first returns an `input_required` result (SEP-2322) asking the user to confirm. The client shows the question and calls again with the answer. If the user declines, the result is `{"ok": false}` and nothing changes.

Older clients cannot be asked, because the server is stateless and cannot send a request of its own. For them, the tool's destructive hint is the host's cue to ask, as before.

## Resources and prompt

The server offers four resources:

| URI | Content |
| --- | ------- |
| `kazari://artifacts/{slug}` | `application/json`: the artifact record and versions with the first page of file lists. |
| `kazari://artifacts/{slug}/files/{+path}` | One file of the published version, with its own content type. |
| `skill://kazari/SKILL.md` | `text/markdown`: the instance's [skill](#skill). |
| `ui://kazari/preview.html` | `text/html;profile=mcp-app`: the [preview app](#preview-app). |

A file resource carries text inline and binaries as a blob, up to the inline limit of [`read_file`](#read_file). A larger file is an error; use `read_file` for it instead. `{+path}` can contain slashes.

The `publish-page` prompt, with an optional `topic` argument, returns the authoring conventions:

- a single `index.html`
- relative links
- inline CSS and JS, or only the CDNs the CSP allows
- no server-side code
- the slug rules
- when to use a chunked upload
- a reminder to report the URL back

## Skill

The server publishes one [Agent Skill](https://agentskills.io/specification), `kazari`, generated from the instance's configuration. It holds the workflow, how to edit files, the authoring conventions with this instance's limits, CSP and URL shapes, and the next step after each error.

The skill reaches an agent four ways:

- **Skills over MCP**, the `io.modelcontextprotocol/skills` extension (SEP-2640). The server declares the extension and answers `skills/list` and `skills/get` with the skill's frontmatter and a SHA-256 digest of its one file. Both answers are cacheable for five minutes (`private`), as the extension requires. The file itself is the resource `skill://kazari/SKILL.md`.
- **The `get_guide` tool**, for clients that do not implement the extension yet.
- **The server's instructions**, which name the skill's URI.
- **`GET /v1/skill`** on the REST API and `kazari skill` on the CLI, for agents that load skills from disk.

After a configuration change, restart the server: every copy then states the new settings.

### Installing the skill from disk

Agents that read skills from disk, such as Claude Code, take the output of [`kazari skill`](cli.md#skill). Save it as `~/.claude/skills/kazari/SKILL.md` for all your projects, or in a project's `.claude/skills/kazari/`:

```sh
mkdir -p ~/.claude/skills/kazari && kazari skill > ~/.claude/skills/kazari/SKILL.md
```

The repository's `examples/kazari/SKILL.md` is the skill generated from the default settings, with `<base>` in place of a domain. The test `TestExampleSkill` keeps it current.

## Preview app

`create_artifact`, `import_page`, `update_artifact`, `edit_file` and `publish_version` link their results to the MCP App `ui://kazari/preview.html`, from the `io.modelcontextprotocol/ui` extension (SEP-1865). A host that supports MCP Apps renders the result as a card with the page's name, its description from the result's `_meta`, its version, and links to the page and to the pinned version. Other hosts show the text result as before.

### Embedding the page

The card also embeds the pinned version of the page when the instance's Content-Security-Policy lets other sites frame pages. That is the case when `serve.csp` has no `frame-ancestors` directive, or one that names a source other than `'none'` and `'self'`.

By default the policy has `frame-ancestors 'none'`, so the card shows links only. To embed pages, add the origins your MCP host renders apps from to `frame-ancestors`. The resource then asks the host to allow frames from `https://*.art.example.com`.

> [!WARNING]
> Allowing framing lets those sites show any page of the instance inside their own. List only hosts you trust.

Per-artifact `kazari.csp` and `kazari.frame_ancestors` do not change the decision. A `members` page or a staged version is never embedded, whatever the policy, because it needs a sign-in, which cannot run inside a frame.

## Errors

A failed tool call is an MCP tool error (`isError: true`) whose text is `<code>: <message>`, with the same codes as the REST API. For most codes a second line, `Next step: ...`, says what to do:

```text
not_found: artifact "q3-reprot" not found; did you mean "q3-report"?
Next step: Check the slug: list_artifacts with mine "any" lists the artifacts you created or updated, and deleted "include" adds soft-deleted ones. If get_artifact shows deleted_at, the artifact is soft-deleted: update_artifact with restore: true brings it back.
```

The codes are:

| Code | Meaning |
| ---- | ------- |
| `invalid_slug`, `invalid_path`, `invalid_metadata`, `invalid_argument` | Input rejected; the message says why. An invalid slug suggests one that would do, such as `q3-report` for `Q3_Report`. `kazari.csp` is `invalid_metadata` on an instance with `serve.allow_csp_override: false`. So is `kazari.frame_ancestors` unless `serve.allow_embedding` is on. |
| `slug_taken` | Another artifact, or a recent tombstone, holds the slug. |
| `version_conflict` | `expected_version` is not the latest version; for `edit_file`, the message says whether the edits still apply to it. Without `expected_version`, other versions kept landing while the change was built; send the call again. |
| `published_not_latest` | The latest version is staged, or an earlier one was published again, and the change named no `base_version` and did not set `stage`. |
| `edit_not_found` | An `old_text` matched nowhere, even ignoring whitespace; the message names the closest lines. |
| `edit_ambiguous` | An `old_text` matched more than once without `replace_all`; the message lists the lines. |
| `anchor_mismatch` | An anchor's line changed since the file was read, or is past its end. From `add_comment`: the page's text does not hold the quote. |
| `too_large`, `too_many_files`, `quota_exceeded` | A file, imported page, version, chunk, upload or quota limit was hit. |
| `upload_offset_mismatch` | Wrong chunk offset; the text carries `current=<n>`. |
| `upload_digest_mismatch` | The body sent to `archive_url` is not the archive `begin_upload` was told about; the text counts the attempts left. |
| `upload_not_found` | Unknown, expired, foreign, discarded or already published upload. |
| `share_link_not_found` | The artifact has no share link with that prefix. |
| `too_many_uploads` | Too many open uploads for this user; `discard_upload` frees one. |
| `thread_not_found` | The artifact has no thread with that number. |
| `thread_claimed` | Another credential holds a claim on the thread; the message says whose and until when. |
| `comment_limit` | A thread holds as many comments, or the artifact as many open threads, as it may. |
| `fetch_failed` | The server could not fetch a URL: the message names the address and what happened (a status, a non-public address, a timeout, a size over the limit). |
| `not_found`, `version_not_found`, `file_not_found` | Nothing at that slug, version or path. `not_found` names the slug and suggests a close one you can see. |
| `gone` | The artifact was purged. |
| `forbidden` | The token lacks the tool's scope (`forbidden: scope "artifacts:write" required`), or lacks `artifacts:share` for a `visibility` argument, or is [restricted](api.md#restricted-credentials) to other slugs, or the write policy or the artifact's lock denies the change, or `mark_stale` lacks `artifacts:delete` on an artifact you do not own. |
| `rate_limited` | The credential used up its write budget (`rate_limited: too many writes; retry in 12s`). |
| `internal` | Server error, including a handler that crashed; details are in the server log. |

The write budget is `limits.write_rate_per_minute`, shared with the REST API. Only the write, share and delete tools can return `rate_limited`, and of the comment tools `add_comment`, `resolve_comments` and `list_comments` with `claim`.

The skill lists the next step for every code a tool returns.

## HTTP checks

Every request to the `mcp.` host first passes a rate limit. The MCP endpoint then applies the two checks the MCP specification requires against DNS rebinding and version confusion, checks the bearer token, and from protocol 2026-07-28 checks the request headers against the body.

### Rate limit

Before authentication, the `mcp.` host limits the requests of each client IP, in one bucket shared by the MCP endpoint and the OAuth endpoints ([per client IP](api.md#per-client-ip)). Beyond that, requests get `429 rate_limited` with `Retry-After`.

### Origin

A request with an `Origin` header is rejected with `403` and a JSON error, unless the origin is the MCP host itself (`https://mcp.art.example.com`) or listed in the allowed origins. Requests without `Origin`, which includes every non-browser client, pass.

### Protocol version

A request whose `MCP-Protocol-Version` header names a version the server does not speak gets `400` with a JSON error. The server speaks 2026-07-28, 2025-11-25, 2025-06-18, 2025-03-26 and 2024-11-05.

### Bearer token

A missing or invalid token gets `401` with a JSON error body and this header:

```text
WWW-Authenticate: Bearer error="invalid_token", resource_metadata="..."
```

### Batches

A JSON-RPC batch, a body that is a JSON array, gets `400` with a JSON error at every protocol version. Send one message per request, so the rate limit counts each call. Protocol versions from 2025-06-18 removed batches; 2025-03-26 is the only version Kazari speaks that defined them.

### Request size

The request body limit is large enough for a whole version sent inline in base64, or for one full chunk. The artifact and upload services enforce the real limits.

### Request headers

From protocol 2026-07-28, every request names its method in an `Mcp-Method` header, and `tools/call`, `resources/read`, `prompts/get` and `events/poll` also name the tool, resource URI, prompt or event in `Mcp-Name`. A proxy in front can then route or limit calls without reading the body. A name that is not plain ASCII is sent wrapped in Base64 as `=?base64?...?=`, and the server unwraps it before comparing.

A request whose headers are missing or differ from the body gets `400` with the JSON-RPC error `-32020` and a message that names the header:

```json
{"jsonrpc":"2.0","id":2,"error":{"code":-32020,"message":"header mismatch: Mcp-Name header value 'delete_artifact' does not match body value 'list_artifacts'"}}
```

No Kazari tool declares `Mcp-Param-*` headers, so a `tools/call` needs only those two. The `MCP-Protocol-Version` header must also equal the `io.modelcontextprotocol/protocolVersion` in `_meta`, or the request gets the same `400` and `-32020`. Requests at earlier protocol versions need neither header.
