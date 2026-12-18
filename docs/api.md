# REST API

Kazari has two REST APIs, each on its own host:

| API                     | Base URL                  | What it is for                                |
| ----------------------- | ------------------------- | --------------------------------------------- |
| [User API](#user-api)   | `https://api.<base>/v1`   | Publishing and managing artifacts             |
| [Admin API](#admin-api) | `https://admin.<base>/v1` | Users, invites, keys, jobs, settings, backups and the audit log |

`<base>` is the instance's base domain, such as `art.example.com`. Both APIs speak JSON (`Content-Type: application/json`) unless a route says otherwise. The MCP server and the CLI use the same wire types, so an artifact looks the same everywhere.

This page covers authentication, the artifact record and its rules, every route of both APIs, rate limits and error codes.

## Authentication

Every user API route needs a bearer credential in the `Authorization` header:

```http
Authorization: Bearer kzk_abcdefgh_<52 characters>
```

The credential is one of these:

- An API key in the form `kzk_<8-character prefix>_<secret>`, issued by an admin or by its owner with [another key](#your-own-keys-mekeys).
- An OAuth access token issued to an MCP client. [Sign-in and identity](identity.md) explains how clients get one.

### Scopes

Every credential carries scopes, which decide the routes it can call:

| Scope              | Allows                                                                  |
| ------------------ | ----------------------------------------------------------------------- |
| `artifacts:read`   | `GET` routes                                                            |
| `artifacts:write`  | Create, update, edit, publish, stale, uploads                           |
| `artifacts:share`  | Who can open an artifact: its `visibility`, and creating and revoking share links. Who can change it: its `locked` |
| `artifacts:review` | The [comments](#comments) on an artifact: reading them, replying, resolving and claiming. Opening a thread on a file needs `artifacts:read` too |
| `artifacts:delete` | `DELETE /artifacts/{slug}`, soft and hard                               |
| `admin`            | The admin API. Held only by admin users, and implies every other scope  |

A credential without `artifacts:delete` can mark stale, delete versions of, or set `kazari.keep_versions` on only the artifacts its user owns, because each ends in deleting for good.

A credential without `artifacts:share` cannot send `visibility`: a new artifact gets `serve.default_visibility`, and an existing one keeps what it has. A key issued without naming scopes holds all five artifact scopes.

A key or token issued before `artifacts:review` existed does not hold it. It keeps every route it had, and the comment routes answer it `403 forbidden` until a new key or a new sign-in replaces it.

### Restricted credentials

A key can be restricted to some artifacts with `slugs`, a list of up to 20 slug patterns. A pattern is an exact slug (`weekly-report`) or a prefix ending in `*` (`reports-*`). The restriction is set when the key is issued and never changes.

A restricted credential sees and changes only artifacts whose slug matches a pattern:

- Every route that names another slug answers `403 forbidden`, and the message names the patterns. This holds for reads too, and whether or not the slug exists.
- `POST /artifacts` accepts only a matching slug.
- `GET /artifacts` lists matching artifacts only.
- [Uploads](#chunked-uploads) are not restricted: an upload names no slug until a create or update publishes it.

A restriction only narrows. The scopes, the [write policy](#write-policy) and the rules for offline artifacts apply as they do to any credential. An OAuth connection [approved with a restricted key](identity.md#approving-with-an-api-key) carries the same restriction. [`GET /me`](#who-am-i-get-me) shows the restriction of the credential in use.

A missing or invalid credential gets `401` with `WWW-Authenticate: Bearer error="invalid_token"`. A valid credential without the scope gets `403 forbidden`.

### Admin credentials

The admin API accepts the instance admin token (`auth.admin_token`), or any credential of an admin user that carries the `admin` scope. A valid credential of anyone else gets `403`.

## The artifact record

Every response that returns an artifact uses this shape:

```json
{
  "slug": "q3-report",
  "name": "Q3 report",
  "description": "Revenue by region",
  "owner": "peter",
  "visibility": "public",
  "metadata": { "team": "finance", "kazari.spa": "true" },
  "url": "https://q3-report.art.example.com/",
  "review": true,
  "locked": true,
  "open_threads": 2,
  "views_30d": 140,
  "published_version": 2,
  "latest_version": 3,
  "size_bytes": 184320,
  "stale_at": "2026-10-24T09:00:00Z",
  "expires_at": "2026-11-07T09:00:00Z",
  "unpublished_at": "2026-10-24T09:30:00Z",
  "deleted_at": "2026-10-24T10:00:00Z",
  "purged_at": "2026-11-23T10:00:00Z",
  "created_at": "2026-10-01T12:00:00Z",
  "updated_at": "2026-10-24T09:00:00Z"
}
```

Timestamps are RFC 3339 in UTC. The lifecycle timestamps (`stale_at`, `expires_at`, `unpublished_at`, `deleted_at` and `purged_at`) are left out when unset. `size_bytes` is the sum of every version's size.

`review` says whether the artifact's review is on. While it is `true`, the page shows a comment layer to everyone who can open it, where they read and write [comments](#comments). By default it is `false` ([turning review on](#turning-review-on-and-off)).

`locked` says that only the artifact's owner and admins can change it, whatever the [write policy](#write-policy). It is left out when the artifact is not locked.

`open_threads` counts the artifact's open threads of comments. Getting one artifact and the two listings, the user API's and the admin API's, fill it in; other responses leave it out. It is also left out when the artifact has no open thread, and for a credential without `artifacts:review`.

`views_30d` counts the artifact's [page views](views.md) over the default range: 30 days, or the retention when that is shorter. The same three responses fill it in, for the artifact's owner and for admins alone. It is left out when there are none.

`visibility` decides who can open the page and who sees it listed:

| Visibility | Who can open the page                                              | Listings                            |
| ---------- | ------------------------------------------------------------------ | ----------------------------------- |
| `public`   | Anyone                                                             | Listed                              |
| `unlisted` | Anyone with the URL                                                | Left out of other people's listings |
| `members`  | People signed in to the instance, and holders of a [share link](#share-links) | Listed to members        |
| `private`  | Its owner and admins, after signing in                             | Listed to its owner and admins      |

A `private` artifact is the owner's alone. Other members get `404 not_found` for it from the API and the tools, as if it did not exist, and cannot change it under either [write policy](#write-policy), even if they changed it before. No share link opens it: creating one is `422 invalid_argument`, and existing links stop working until the artifact is `members` again. Admins still read and change it, and [backups](ops.md#taking-a-backup) hold it like any other page. Its slug stays taken, so another member who tries it gets `slug_taken`.

Taking a page offline sets `unpublished_at` and keeps `visibility` for when the page comes back.

### Versions

A version has the fields `number`, `label`, `created_by`, `created_at`, `size_bytes`, `staged`, `url` and `files`:

- `staged` is `true` for a version added without being published that has not been published since ([staging a version](#staging-a-version)). It is left out otherwise.
- `url` is the version's pinned address, `https://<slug>--v<N>.<base>/`.
- `files` is included only on request. It lists `{ "path", "hash", "size", "content_type" }` for each file, where `hash` is the hex SHA-256.

#### The canonical address

Every file a version's address serves carries a `Link` header with `rel="canonical"` that names the same path at `https://<slug>.<base>/`. It tells a search engine that finds a pinned version of a page whose [`kazari.indexable`](#metadata) is `true` to list the page's own address instead. The header is a hint, sent whether or not the published version has a file at that path, and a staged version sends none.

### The publish result

Create, update, publish, unstale and visibility changes return a publish result:

```json
{
  "url": "https://q3-report.art.example.com/", "version": 3,
  "version_url": "https://q3-report--v3.art.example.com/",
  "warnings": ["index.html refers to logo.png, which is not in this version"],
  "artifact": { ... }
}
```

The fields say what happened:

- `version` is the version the call created or moved to, and `version_url` is its pinned address. For a change to fields only, it is the published version.
- `unchanged` is `true` when an update sent files that match the latest version exactly and published nothing. No version is added, and `version` is the latest. While an earlier version is published, such an update publishes the latest version unless it is staged, and `unchanged` is left out ([after a rollback](#after-a-rollback)).
- `comments` says what `version` did to the artifact's open [comment threads](#on-a-new-version). It is left out when there are none, and for a credential without `artifacts:review`.
- `staged` is `true` when `version` is staged: `url` still serves the published version, and `version_url` opens only for people signed in to the instance.
- `warnings` lists what will stop the version rendering as it should. The version is published anyway. The checks cover a missing root `index.html`, files a page or stylesheet refers to that are not in the version, and scripts, stylesheets, fonts, images, frames and media from origins the page's Content-Security-Policy blocks. A line of [`_redirects`](#redirect-rules) or [`_headers`](#response-headers) that Kazari ignores is a warning too.
- A create with `source_url` adds an `import` field ([Importing a web page](#importing-a-web-page)).

A create without a `name` takes the `<title>` of its `index.html` as the name. A version added without a `label` gets one that lists what changed, such as `~index.html +logo.png -old.css`, or `edit index.html (2 edits)` for an edit.

### Rules

Every artifact follows these rules, whichever way it was published.

#### Slugs

A slug matches `^[a-z0-9]([a-z0-9-]*[a-z0-9])?$` and is 3 to 63 characters long. It cannot contain `--`, which is reserved for version hosts, or be one of `serve.reserved_slugs` or Kazari's own hosts `api`, `mcp` and `admin`. A slug is fixed when the artifact is created. The `invalid_slug` message suggests a slug made from the one given when it can, such as `q3-report` for `Q3_Report`.

#### File paths

A file path is relative and slash-separated, and Kazari cleans it with `path.Clean`. A leading `/` is dropped, so `/index.html` is the file at the root. A path cannot have:

- a trailing `/`, or nothing but slashes;
- a `..` that escapes the bundle;
- control characters or backslashes;
- a segment longer than 255 bytes, or more than 1024 bytes in all;
- a place under the top-level `.kazari/` directory, which every artifact host keeps for sign-in and share links.

A path can appear only once per request.

#### Addresses of files

Every file of a version is served at its path on the artifact's hosts: `assets/app.js` at `/assets/app.js`. A request for a path without a file is answered by the first of these that applies:

1. A directory serves the `index.html` inside it: `/` serves `index.html`, and `/docs/` serves `docs/index.html`. A directory without one serves its `index.md` instead, as a [Markdown file](#markdown-files). A request for `/docs` is redirected to `/docs/`.
2. A page answers without its extension: `/about` serves `about.html`, and `/about/` is redirected to `/about`. Where a version has both `docs.html` and `docs/index.html`, `/docs` is the directory. A `404.html` is the exception: `/404` is a path without a file.
3. A [redirect rule](#redirect-rules) that matches the path answers it.
4. On an artifact with `kazari.spa`, `index.html` answers a path that has no extension.
5. The nearest `404.html` answers with status `404`: the one in the directory of the path, else the one in the closest directory above it, up to the root. Kazari looks at most eight directories deep. A version without one gets the instance's page.

The address with the extension keeps working, so `/about.html` serves the page too. The publish checks know the second rule: a page that refers to `widget` gets no warning when the version has `widget.html`.

#### Content types

A file's content type is the one given with the file, else the one its extension implies, else one sniffed from its first 512 bytes. It never comes from the request that later reads the file.

A given type must be a parseable media type of at most 255 printable ASCII bytes. Anything else is `422 invalid_argument`.

#### Redirect rules

A file named `_redirects` at the root of a version answers the paths that no file of the version does. Each line is one rule: the path to match, the target and, optionally, the status. By default, the status is `301`:

```text
# a page that moved, for good and for now
/pricing        /plans
/summer-sale    /offers/2026      302

# everything below a path
/blog/*         /news/:splat

# one named segment
/team/:name     /people/:name     302

# another site
/status         https://status.example.com/

# another file of the version, at the address asked for
/app/*          /app.html         200
```

Kazari applies the rules of the version it serves, so a pinned version keeps the rules it was published with. The first rule that matches wins. A file always wins over a rule: `/pricing` redirects only while the version has no file at `pricing`, no `pricing/index.html` or `pricing/index.md`, and no `pricing.html`.

Netlify and GitLab Pages read the file the same way. Cloudflare Pages redirects with `302` when a rule has no status, and applies a rule even where a file exists, so write the status in a file that both hosts read.

A rule is made of these parts:

| Part | Meaning |
| ---- | ------- |
| `*` | As the last segment of the path, matches the path before it and everything below. The target names what is below `:splat`. |
| `:name` | As a whole segment of the path, matches one segment. The target names it `:name`; a `:name` there that the path does not have stays as text. |
| `301`, `302` | Redirects to the target: a path in the site, or an `http` or `https` URL. The request's query is carried over, unless the target has its own. |
| `200` | Serves the file at the target, a path in the same version, without changing the address. A target that is a directory serves its `index.html`, else its `index.md`, a target without its extension serves the page, and a target without a file is a miss. |
| `#` | Starts a comment that runs to the end of the line. |

A path matches with or without a trailing slash, and matching is case-sensitive. On an artifact with `kazari.spa`, the rules come before `index.html` answers a missing path.

Kazari ignores a line that uses what other hosts read in this file and it does not: a forced rule (`301!`), another status, a rule for a host, a query parameter to match, a condition by country, language or role, and a `200` rule whose target is another host. The publish result names each ignored line in `warnings`.

A file holds at most 1,000 rules, and a file above 64 KiB is ignored whole. The file itself is not a page: a request for `/_redirects` is answered as one for a path without a file.

The publish checks know the rules: a page that refers to a path which a rule answers with a file of the version, or with another site, gets no warning for it.

#### Metadata

Metadata keys match `[a-zA-Z0-9_.-]{1,64}`, and values can be up to 4096 bytes. An artifact holds at most `limits.metadata_max_pairs` pairs.

The server interprets keys under `kazari.` itself, and accepts only these:

| Key                | Values                    | Effect                                                               |
| ------------------ | ------------------------- | -------------------------------------------------------------------- |
| `kazari.spa`       | `true`, `false`           | `true` serves `index.html` for any missing path without an extension |
| `kazari.indexable` | `true`, `false`           | `true` drops `X-Robots-Tag: noindex`                                 |
| `kazari.csp`       | Fetch directives and origins, such as `frame-src https://www.youtube.com` | Adds those origins to the instance CSP, when `serve.allow_csp_override` is on ([per-artifact CSP](configuration.md#per-artifact-csp)) |
| `kazari.frame_ancestors` | Origins separated by spaces, such as `https://intranet.example.com` | Lets those sites show the page in a frame, when `serve.allow_embedding` is on ([per-artifact embedding](configuration.md#per-artifact-embedding)) |
| `kazari.review_theme` | `dark`, `light` | `light` gives the [comment layer](review.md#giving-the-comments-a-light-theme) of a page with review on its light theme; it is dark otherwise |
| `kazari.keep_versions` | A whole number from `1` to `10000`, such as `20` | Each new version and the sweep delete older versions as a [prune](#prune-versions-post-artifactsslugversionsprune) keeping that many does, in place of the instance's `lifecycle.keep_versions`; `10000` keeps a page's whole history |

#### Response headers

A file named `_headers` at the root of a version adds response headers to the version's files. A path stands on a line of its own, and the headers for the requests that match it follow:

```text
# fonts that other sites load
/fonts/*
  Access-Control-Allow-Origin: *
  Cache-Control: public, max-age=86400

# the front page
/
  Link: </fonts/inter.woff2>; rel=preload; as=font; crossorigin
```

A request for `/fonts/inter.woff2` is answered with the first two headers, and a request for `/` with the third. Kazari applies the file of the version it serves, so a pinned version keeps the headers it was published with.

A line that starts with `/` is a path, however it is indented, and every other line is a header of the path above it. A path is the one in the request, so `/` and `/index.html` are two paths, as are `/about` and `/about.html`. In a path, `*` as the last segment matches the path before it and everything below, and a segment such as `:name` matches any one segment. Every path that matches applies, in the order of the file, and the values that several of them give one header are joined with `, `.

A file can set these headers:

| Header | Effect |
| ------ | ------ |
| `Cache-Control` | Replaces the `no-cache` of the page's address and the `immutable` policy of a version address. On an HTML page, while the instance counts [page views](views.md) or has [review](review.md) on, the directives that let a cache keep the page (`max-age`, `s-maxage`, `immutable` and the `stale-` ones) are dropped and `no-cache` is added, so that every load is counted and turning review off reaches it; `no-store` and `private` stay. |
| `Access-Control-Allow-Origin`, `Access-Control-Expose-Headers` | Let pages on other origins read the file with a `GET` request. |
| `Link` | Added to the response, for preloads and the like. |
| `X-Robots-Tag` | Added beside the `noindex` that Kazari sends unless `kazari.indexable` is `true`. |

Kazari takes no other header. The Content-Security-Policy stays with the instance and [`kazari.csp`](configuration.md#per-artifact-csp), and a line that removes a header (`! Link`) is not read. A value is printable ASCII, and a value that names a placeholder of its path, such as `:splat`, is not taken: Kazari does not fill placeholders in. A line that is not taken is ignored, and the publish result names it in `warnings`.

A `Cache-Control` value is a list of the directives `public`, `private`, `no-cache`, `no-store`, `no-transform`, `must-revalidate`, `proxy-revalidate`, `must-understand`, `immutable`, `max-age`, `s-maxage`, `stale-while-revalidate` and `stale-if-error`. Kazari cuts the time the value gives a cache to [`lifecycle.tombstone`](configuration.md#lifecycle), and to a year at most: the longer of `max-age` and `s-maxage`, and the stale time after it, together.

> [!WARNING]
> A lifetime on the page's address also delays what you do to the page next. Until it runs out, browsers and caches that hold a file keep serving it after a new version, an unpublish, a delete or a change to `members`. Give long lifetimes to files whose names change with their content, and none to pages.

On a `members` artifact and on a staged version, `Cache-Control` and the two `Access-Control` headers are not sent: such a page is never kept by a shared cache or read from another origin.

The headers go out with the version's files, also on a `304`, and not with a redirect or a `404`. A file holds at most 100 paths and lines of 2,000 bytes, and a file above 64 KiB is ignored whole. The file itself is not a page: a request for `/_headers` is answered as one for a path without a file.

#### Write policy

By default (`auth.write_policy: shared`), anyone with `artifacts:write` can change an artifact. Under `owner`, only the artifact's owner and admins can.

A locked artifact (`"locked": true`) follows the `owner` rule under either policy. Only its owner and admins can lock or unlock it, and sending `locked` needs `artifacts:share`. A transfer keeps the lock, so it then holds for the new owner. An unpublished or soft-deleted artifact is the exception under both: only the people who can [read it](#get-an-artifact-get-artifactsslug) can change, republish or restore it. Marking an artifact stale, deleting its versions and setting its `kazari.keep_versions` are the other exception: unless you own it or are an admin, they also need `artifacts:delete`.

#### Markdown files

A file whose name ends in `.md` or `.markdown` opens as a page. When a request asks for HTML, as a browser does that opens the address, Kazari renders the file and sends it in the instance's look, titled by the file's first heading. Any other request gets the file as stored:

```sh
# the Markdown itself; a browser at the same address gets the page
curl https://q3-report.art.example.com/notes.md
```

The stored file never changes, so `kazari pull`, the bundle and `read_file` return the Markdown too. The two answers have their own `ETag`, and both carry `Vary: Accept`.

Kazari renders CommonMark with tables, task lists, strikethrough, footnotes and bare links. HTML written in the file is left out, and so is a link whose scheme could run a script. A link to another Markdown file of the version opens that file as a page.

The page is rendered when it is first asked for and kept, with its compressed forms, in the [compression cache](configuration.md#compression). It is sent with the artifact's Content-Security-Policy and counts as a [page view](views.md#what-counts-as-a-view).

Rendering is bounded, so that no file costs the server more than a moment. A file outside the bounds is sent as stored to every request:

- A file above 256 KiB, or one that renders to more than 3 MiB.
- A file with more than 5,000 opening brackets, which links, images, footnotes and task items each spend one of.
- A file whose tables hold more than 50,000 cells, counted as its widest row times its rows.
- A line that opens more than 32 quotes and list items.
- A paragraph, table or numbered list with more than 4,000 of the markers `*`, `_`, `~` and `` ` ``. A heading and each item of a bulleted list count on their own.
- A file that takes more than two seconds to render.

Kazari renders one file at a time. A request that arrives while another file is being rendered gets its file as stored, and the page on the next request.

> [!NOTE]
> The address answers with the page or with the file, depending on the request's `Accept` header. A CDN in front must keep the two apart, as `Vary: Accept` asks, or it serves one of them to everyone.

To publish an artifact of Markdown alone, name its main file `index.md`. A directory without an `index.html` serves its `index.md`, so `/` answers with the rendered `index.md` and `/docs/` with `docs/index.md`. A browser gets the page and any other request the file as stored, as at the file's own address. Where a directory has both, `index.html` wins.

Only `index.md` stands in for `index.html`: `index.markdown` is a Markdown file like any other, opened at its own address. Nor does a Markdown file answer without its extension, so `/notes` serves `notes.html`, never `notes.md`. The `kazari.spa` fallback serves `index.html` only.

The publish checks know this too: a version with a root `index.md` gets no warning about a missing `index.html`.

## User API

The user API's base URL is `https://api.<base>/v1`. These are its routes, with the scope each needs and its response on success:

| Method   | Path                                     | Scope  | Success                     |
| -------- | ---------------------------------------- | ------ | --------------------------- |
| `POST`   | `/artifacts`                             | write  | `201` publish result        |
| `GET`    | `/artifacts`                             | read   | `200` list page             |
| `GET`    | `/artifacts/{slug}`                      | read   | `200` artifact and versions |
| `PUT`    | `/artifacts/{slug}`                      | write  | `200` publish result        |
| `PATCH`  | `/artifacts/{slug}`                      | write, or share for `visibility` alone | `200` publish result |
| `DELETE` | `/artifacts/{slug}`                      | delete | `204`                       |
| `POST`   | `/artifacts/{slug}/edit`                 | write  | `200` edit result           |
| `POST`   | `/artifacts/{slug}/publish`              | write  | `200` publish result        |
| `DELETE` | `/artifacts/{slug}/versions/{n}`         | write  | `200` deleted versions      |
| `POST`   | `/artifacts/{slug}/versions/prune`       | write  | `200` deleted versions      |
| `POST`   | `/artifacts/{slug}/stale`                | write  | `200` stale result          |
| `DELETE` | `/artifacts/{slug}/stale`                | write  | `200` publish result        |
| `GET`    | `/artifacts/{slug}/files/{path...}`      | read   | `200` file bytes            |
| `GET`    | `/artifacts/{slug}/bundle`               | read   | `200` `tar.gz` of a version |
| `POST`   | `/artifacts/{slug}/share-links`          | share  | `201` new share link        |
| `GET`    | `/artifacts/{slug}/share-links`          | read   | `200` share links           |
| `DELETE` | `/artifacts/{slug}/share-links/{prefix}` | share  | `204`                       |
| `GET`    | `/artifacts/{slug}/comments`             | review | `200` threads               |
| `GET`    | `/artifacts/{slug}/comments/{number}`    | review | `200` thread                |
| `POST`   | `/artifacts/{slug}/comments`             | review, and read to open a thread | `201` thread |
| `POST`   | `/artifacts/{slug}/comments/resolve`     | review | `200` threads               |
| `POST`   | `/artifacts/{slug}/comments/claim`       | review | `200` threads               |
| `GET`    | `/comments`                              | review | `200` threads               |
| `POST`   | `/uploads`                               | write  | `201` upload                |
| `PATCH`  | `/uploads/{id}/files/{path...}`          | write  | `200` chunk result          |
| `PUT`    | `/uploads/{id}/archive`                  | none   | `200` archive result        |
| `DELETE` | `/uploads/{id}`                          | write  | `204`                       |
| `GET`    | `/skill`                                 | read   | `200` the instance's skill  |
| `GET`    | `/me`                                    | any    | `200` caller                |
| `GET`    | `/me/keys`                               | any    | `200` caller's keys         |
| `POST`   | `/me/keys`                               | an API key | `201` issued key        |
| `POST`   | `/me/keys/{prefix}/rotate`               | an API key | `201` issued key        |
| `DELETE` | `/me/keys/{prefix}`                      | an API key | `204`                   |
| `POST`   | `/ci/key`                                | none   | `201` issued key            |

In the scope column, `read`, `write`, `share`, `review` and `delete` stand for `artifacts:read`, `artifacts:write`, `artifacts:share`, `artifacts:review` and `artifacts:delete`, `any` means any valid credential, `an API key` means a key with any scopes but not an OAuth token, and `none` means no credential: the token in the URL of an [archive upload](#archive-uploads) stands for one, as the CI's token in the body of [`/ci/key`](#a-key-for-a-ci-job-post-cikey) does. Any route that takes `visibility` in its body also needs `artifacts:share` when it is sent.

### Create an artifact: `POST /artifacts`

Creates an artifact and publishes its first version at once. The response is `201 Created` with a [publish result](#the-publish-result). The body is either JSON with the files inline, or a multipart request carrying a tar.gz bundle.

#### JSON body with inline files

A JSON body lists the files in `files`. `content` is UTF-8 text by default; set `"encoding": "base64"` for binary files. For example, this creates `hello` from an HTML page and a PNG image:

```sh
curl -sS https://api.art.example.com/v1/artifacts \
  -H "Authorization: Bearer $KAZARI_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{
    "slug": "hello",
    "name": "Hello",
    "description": "A first page",
    "visibility": "public",
    "metadata": { "team": "docs" },
    "label": "first draft",
    "files": [
      { "path": "index.html", "content": "<!doctype html><h1>Hello</h1>" },
      { "path": "logo.png", "content": "iVBORw0KGgo...", "encoding": "base64", "content_type": "image/png" }
    ]
  }'
```

The body takes these fields:

| Field         | Type   | Notes                                                                       |
| ------------- | ------ | --------------------------------------------------------------------------- |
| `slug`        | string | Required                                                                    |
| `name`        | string | At most 256 bytes, one line                                                 |
| `description` | string | At most 4096 bytes; can contain line breaks and tabs                        |
| `visibility`  | string | `public`, `unlisted`, `members` or `private`; defaults to [`serve.default_visibility`](configuration.md#serve). Sending it needs `artifacts:share` |
| `metadata`    | object | String to string                                                            |
| `review`      | bool   | `true` turns review on: the page shows the comment layer ([turning review on](#turning-review-on-and-off)); `false` by default |
| `locked`      | bool   | `true` lets only you and admins change the artifact ([write policy](#write-policy)); `false` by default. `true` needs `artifacts:share` |
| `label`       | string | Label of version 1; at most 256 bytes, one line                             |
| `files`       | array  | `{ path, content, encoding?, content_type? }`, or `{ path, url, content_type? }` ([Files named by URL](#files-named-by-url)) |
| `upload_id`   | string | Staged files from a [chunked upload](#chunked-uploads), merged with `files`, which win a path clash |
| `source_url`  | string | A web page to copy as the artifact ([Importing a web page](#importing-a-web-page)) |
| `keep_scripts` | bool  | With `source_url`: keep the page's scripts; by default they are removed |

At least one file is required.

Text fields must be valid UTF-8, without control characters (C0, DEL, C1) and without the bidirectional override and isolate characters (U+202A to U+202E, U+2066 to U+2069). `description` can contain newlines and tabs. The same rules apply to updates and over MCP, and a violation is `422 invalid_argument`.

Base64 content can be unpadded, can contain line breaks, spaces and tabs, and can start with a `data:<type>;base64,` prefix, which is dropped. `encoding` is read in any case, and `utf-8` and `text` also mean UTF-8. An unknown encoding or invalid base64 is `422 invalid_argument`.

A JSON body with files is capped at the base64 size of `limits.max_version_bytes` plus 1 MiB, a third more than that sum, so a whole version fits inline in base64. Base64 still costs a third more to send than a bundle: send anything large as a bundle or a chunked upload.

#### Files named by URL

A file can give `url` instead of `content`: an `http` or `https` address on a public host, without credentials, that Kazari downloads as the file's content. One download is capped at `limits.max_file_bytes`, all of a request's together at `limits.max_version_bytes`, and they share the request's `fetch.budget`. `content_type` comes from the response when the file does not give one. To publish a page with an image that is already online:

```json
{
  "slug": "hello",
  "files": [
    { "path": "index.html", "content": "<!doctype html><img src=\"team.jpg\">" },
    { "path": "team.jpg", "url": "https://www.example.com/images/team.jpg" }
  ]
}
```

Every URL is downloaded before anything is published. A download that fails is `502 fetch_failed`, and nothing is created; a file with both `url` and `content` is `422 invalid_argument`. Updates take `url` the same way. An instance with `fetch.enabled: false` answers `403 forbidden`.

#### Importing a web page

With `source_url`, Kazari copies that page into the new artifact: the HTML with its stylesheets, fonts, images, icons and media fetched and stored under `assets/`, links made absolute to the source, scripts removed unless `keep_scripts` is `true`. `files` are added to the copy and win on a path clash. The other fields are the same, and `name` and `description` default to the page's title and meta description. To copy a page:

```sh
curl -sS https://api.art.example.com/v1/artifacts \
  -H "Authorization: Bearer $KAZARI_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{ "slug": "fundraiser", "source_url": "https://www.example.com/" }'
```

The publish result carries an `import` field with the source, how many resources were fetched, which stayed remote and why (`skipped`), how many scripts were removed, `notes` and an `outline` of the page's sections. [The MCP server page](mcp.md#import_page) describes each field and what the copy contains. `source_url` cannot be combined with `upload_id`.

#### Multipart body with a bundle

A multipart request carries the files as an archive: a gzip-compressed tar, a plain tar or a zip, told apart by their first bytes. The first part must be `manifest`, JSON with the fields `slug`, `name`, `description`, `visibility`, `metadata`, `review` and `label`. The second part is `bundle`, the archive:

```sh
tar -czf site.tar.gz -C site .
curl -sS https://api.art.example.com/v1/artifacts \
  -H "Authorization: Bearer $KAZARI_TOKEN" \
  -F 'manifest={"slug":"q3-report","name":"Q3 report","label":"v1"};type=application/json' \
  -F 'bundle=@site.tar.gz;type=application/gzip'
```

Kazari keeps only the regular files in the archive. It skips directories, links and devices, and strips a leading `./` from each name.

When every file is under one directory that holds an `index.html` or an `index.md`, as in an archive made with `tar -czf site.tar.gz site`, Kazari drops that directory from the paths, so `site/index.html` is published as `index.html`.

A multipart request has these limits:

- The manifest is capped at 64 KiB.
- The request body is capped at `limits.max_version_bytes` plus 1 MiB.
- The decompressed tar stream, or the zip, has the same cap, counting every byte of it: headers, long-name records, padding, skipped entries and file content.
- A file name longer than 1024 bytes is refused as soon as it is read.
- A zip lists its entries in a directory at its end. A directory larger than twice what `limits.max_files` entries with the longest name take is refused with `422 too_many_files` before any entry is read. That leaves room for directories and other entries that are not published.

### List artifacts: `GET /artifacts`

Returns one page of the artifacts you can see, newest-updated first. For example, this lists up to 20 artifacts you created or updated that have the metadata `team=finance`, leaving out stale ones:

```sh
curl -sS -H "Authorization: Bearer $KAZARI_TOKEN" \
  'https://api.art.example.com/v1/artifacts?mine=any&stale=exclude&metadata.team=finance&limit=20'
```

The query takes these parameters:

| Parameter        | Values                               | Default    |
| ---------------- | ------------------------------------ | ---------- |
| `mine`           | `created`, `updated`, `any`          | No filter  |
| `q`              | Text to find in the slug or the name, ignoring the case of ASCII letters; at most 100 bytes | No filter |
| `visibility`     | `public`, `unlisted`, `members`, `private`, `unpublished` | No filter |
| `metadata.<key>` | Exact value; repeat for several keys | No filter  |
| `stale`          | `include`, `exclude`, `only`         | `include`  |
| `deleted`        | `exclude`, `include`, `only`         | `exclude`  |
| `cursor`         | `next_cursor` of the previous page   | First page |
| `limit`          | 1 to 200                             | 50         |

You see public and `members` artifacts that are published and live, plus every artifact you own, created or updated, whatever its visibility, except another member's `private` artifacts. Purged artifacts never appear.

`visibility=unpublished` keeps the artifacts that are offline; each of the other four values keeps the artifacts with that visibility that are not.

The response holds the page and a cursor for the next one:

```json
{ "items": [ { ... } ], "next_cursor": "eyJ..." }
```

`next_cursor` is absent on the last page.

### Get an artifact: `GET /artifacts/{slug}`

Returns the artifact record and its versions, newest first. Add `?files=true` to include file lists:

```json
{ "artifact": { ... }, "versions": [ { "number": 3, "url": "https://q3-report--v3.art.example.com/", ... } ] }
```

The `ETag` header holds the latest version's number, such as `"3"`, ready to send back as `If-Match` with an update.

File lists come in pages, newest version first. A page holds whole versions up to 5,000 files, and always at least one version. When more remain, `next_files_before` holds a version number: send it back as `?files=true&files_before=<number>` for the versions below it. The newest page always has the latest version, and `next_files_before` is absent on the last page. Every page has all the version records; only the versions of the page have `files`.

An unpublished or soft-deleted artifact is returned, with `unpublished_at` or `deleted_at` set, only to admins, its owner and the users who created or updated it: the people who also see it in their listings, and the only ones who can change, republish or restore it. Anyone else gets `404 not_found`. A purged artifact is `410 gone`.

### Update an artifact: `PUT /artifacts/{slug}`

Changes files and fields in one call, and returns a publish result. Sending files creates a new version built from the **latest** version's files plus the changes:

- Paths you send are added or replaced.
- Entries with `delete: true` are removed. Deleting a path the version does not have is `404 file_not_found`.
- Everything else is carried over.

Sending no files changes fields only and creates no version, and so do files that leave the version as it is (the result says `unchanged`).

A slug with no artifact is `404 not_found`, unless the request adds `?create=true` ([creating on the first deploy](#creating-on-the-first-deploy)).

#### Staging a version

A staged version is added without being published, so a change can be reviewed before it goes live. To stage one, send `"stage": true` with the files:

```json
{ "stage": true, "files": [{ "path": "index.html", "content": "<!doctype html>..." }] }
```

The page keeps serving the published version, and the result says `staged`. Its `version_url` opens only for people signed in to the instance: a browser is sent to sign in first, whatever the page's visibility. A [share link](#share-links) opens it only when the link names that version.

A staged change builds on the latest version, so further staged changes carry on from the first. To make the version live, [publish it](#roll-back-or-forward-post-artifactsslugpublish). Staging needs files: `stage` without them is `422 invalid_argument`. A new artifact cannot be staged, because its first version is always published.

#### After a rollback

When an earlier version is published, as after a [rollback](#roll-back-or-forward-post-artifactsslugpublish) or while a version is [staged](#staging-a-version), a change built on the latest version would publish the latest version's content. Such a change is `409 published_not_latest` until it names its base with `base_version`, or sets `stage`:

- The published version's number changes the page people see now.
- The latest version's number carries on from it, and publishes both.
- `"stage": true` adds to the latest version without publishing.

A change with `base_version` whose files come to match the latest version adds no version. Unless it is staged, it publishes the latest version, and `version` in the result is that version's number. Publishing it clears the stale mark as a new version does, unless `keep_stale` is `true`.

#### JSON body

A JSON body can carry any of these fields:

```json
{
  "name": "Q3 report (final)",
  "description": "...",
  "metadata": { "team": "finance", "draft": null },
  "review": true,
  "visibility": "unlisted",
  "label": "final",
  "expected_version": 3,
  "keep_stale": false,
  "restore": false,
  "files": [
    { "path": "index.html", "content": "<!doctype html>..." },
    { "path": "old.css", "delete": true }
  ],
  "upload_id": "optional"
}
```

These fields work differently from create, or exist only here:

| Field              | Notes                                                                           |
| ------------------ | ------------------------------------------------------------------------------- |
| `metadata`         | Merged into the existing metadata; `null` deletes a key                         |
| `review`           | `true` or `false` turns review on or off; left out, it stays as it is ([turning review on](#turning-review-on-and-off)) |
| `visibility`       | `public`, `unlisted`, `members`, `private` or `unpublished`; applied after everything else. Needs `artifacts:share` |
| `locked`           | `true` or `false` locks or unlocks the artifact ([write policy](#write-policy)); left out, it stays as it is. Only the owner or an admin can send it, and it needs `artifacts:share` |
| `expected_version` | Fails with `412 version_conflict` unless this is the latest version. Without it, the change builds on the newest version, so files a version added meanwhile are kept |
| `base_version`     | The version the new one is built on; needed while an earlier version is published ([after a rollback](#after-a-rollback)) |
| `stage`            | `true` adds the version without publishing it ([staging a version](#staging-a-version)) |
| `keep_stale`       | `true` keeps `stale_at` and `expires_at`, which a new version or a `restore` otherwise clears |
| `resolves`         | The numbers of the [comment threads](#on-a-new-version) the new version answers; each is resolved in it. Needs files and `artifacts:review` |
| `restore`          | Clears `deleted_at` on a soft-deleted artifact, which is `404` without it       |
| `mirror`           | `true` deletes every file of the base version that the request does not carry ([mirroring a directory](#mirroring-a-directory)) |

#### Multipart body

A multipart update works as create does. The `manifest` part holds the fields above, including `files` with `delete` entries. An optional `bundle` part follows, whose files are added or replaced.

Inline `files` win a path clash with the bundle. The bundle does not remove files it lacks, unless the manifest sets `mirror`.

#### Mirroring a directory

To make the new version hold exactly the files of the request, set `"mirror": true`. Every file of the base version that the request does not carry is deleted, which is what a redeploy of a build needs:

```sh
curl -sS -X PUT https://api.art.example.com/v1/artifacts/q3-report \
  -H "Authorization: Bearer $KAZARI_TOKEN" \
  -F 'manifest={"mirror":true,"label":"nightly"};type=application/json' \
  -F 'bundle=@site.tar.gz;type=application/gzip'
```

A mirror also expects the latest version it read, so a version someone else adds meanwhile fails the request with `412 version_conflict` instead of keeping files it was meant to remove. As with a create, a bundle whose files all sit under one directory with an `index.html` or an `index.md` loses that directory. `PATCH` refuses `mirror`.

#### Creating on the first deploy

To create the artifact when the slug is free and update it otherwise, add `?create=true`. One request then serves the first deploy and every one after:

```sh
curl -sS -X PUT 'https://api.art.example.com/v1/artifacts/q3-report?create=true' \
  -H "Authorization: Bearer $KAZARI_TOKEN" \
  -F 'manifest={"mirror":true,"name":"Q3 report"};type=application/json' \
  -F 'bundle=@site.tar.gz;type=application/gzip'
```

A create answers `201` with the publish result and takes its fields from the request: `name`, `description`, `visibility`, `review`, `label` and the `metadata` values that are not `null`. A request with `expected_version`, `If-Match`, `base_version`, `restore` or `stage` never creates. A slug held by a deleted artifact you cannot see answers `409 slug_taken`.

#### Optimistic concurrency

To publish only if nobody has published since you read the artifact, send `If-Match: "3"` (or `3`) instead of `expected_version`. A value in the body takes precedence, and `If-Match: *` means no check. For example, this adds a version from a bundle only while version 3 is the latest:

```sh
curl -sS -X PUT https://api.art.example.com/v1/artifacts/q3-report \
  -H "Authorization: Bearer $KAZARI_TOKEN" -H 'If-Match: "3"' \
  -F 'manifest={"label":"fix chart"};type=application/json' \
  -F 'bundle=@site.tar.gz;type=application/gzip'
```

### Change fields: `PATCH /artifacts/{slug}`

Changes the name, description, metadata, `review`, `locked`, visibility (including `unpublished`) or `restore`, without adding a version. The body is the JSON body of `PUT` without `files` or `upload_id`, and sending either is `422`. The body is capped at 1 MiB.

A body with only `visibility`, `locked` or both needs `artifacts:share` alone. Any other field needs `artifacts:write`, and `visibility` or `locked` beside it needs both.

To take a page offline, set its visibility to `unpublished`:

```sh
curl -sS -X PATCH https://api.art.example.com/v1/artifacts/q3-report \
  -H "Authorization: Bearer $KAZARI_TOKEN" -H 'Content-Type: application/json' \
  -d '{"visibility":"unpublished"}'
```

Setting `"public"`, `"unlisted"`, `"members"` or `"private"` brings an unpublished artifact back.

### Delete: `DELETE /artifacts/{slug}`

Soft-deletes the artifact. The page stops serving and answers `404`, and the slug stays reserved. Until `lifecycle.retention` elapses, the artifact can be restored with `{"restore": true}`.

Add `?hard=true` to purge it now. The versions and files are deleted, the page answers `410` until the tombstone period ends, and the next `gc` run removes the blobs.

> [!WARNING]
> A purge cannot be undone. Use a soft delete unless the content has to go now.

Both forms need `artifacts:delete`, and both answer `204 No Content`.

### Edit a file: `POST /artifacts/{slug}/edit`

Changes one text file of the latest version and publishes the result as a new version. Every other file carries over. It is the operation [`edit_file`](mcp.md#editing-files) performs over MCP, which states the rules the edits follow. The body names the file and its edits, all of one kind:

```json
{
  "path": "index.html",
  "expected_version": 4,
  "label": "fix the title",
  "edits": [
    { "old_text": "<h1>Q3 report</h1>", "new_text": "<h1>Q4 report</h1>" },
    { "old_text": "2025", "new_text": "2026", "replace_all": true }
  ]
}
```

Beside `path` and `edits`, the body takes `label`, `expected_version`, `base_version`, `stage` and `keep_stale` as an [update](#update-an-artifact-put-artifactsslug) does, and `resolves`, the numbers of the [comment threads](#on-a-new-version) the edit answers.

#### Text edits

A text edit, `{old_text, new_text, replace_all}`, replaces `old_text` with `new_text`. It matches as an MCP [text edit](mcp.md#text-edits) does, whitespace-tolerant fallbacks and their limits included.

#### Anchor edits

An anchor edit replaces a range of lines. This one replaces lines 12 to 14, inclusive:

```json
{ "start": "12:3fa0", "end": "14:9b1c", "new_text": "..." }
```

Anchors come from reading the file with `?anchors=true` (see [Read a file](#read-a-file-get-artifactsslugfilespath)), or from an earlier edit's excerpt. To insert lines next to a line that stays, give `after` or `before` with its anchor instead of `start`. Ranges, inserts and anchors follow the rules of an MCP [anchor edit](mcp.md#anchor-edits). If a line's content has changed since it was read, the request fails with `409 anchor_mismatch`.

#### Conflicts and limits

These rules apply to both kinds of edit:

- `expected_version` (or `If-Match`) fails the request with `412 version_conflict` if someone published since. Without it, edits apply to the newest content.
- While an earlier version is published, an edit needs `base_version`, as an [update does](#after-a-rollback). The edits apply to that version's file.
- `"stage": true` adds the edited version without publishing it, as an [update does](#staging-a-version).
- A binary file is `422 invalid_argument`.
- A result larger than `limits.max_file_bytes` is `413 too_large`.

#### The edit result

The response is an edit result:

```json
{
  "url": "https://q3-report.art.example.com/", "version": 5,
  "version_url": "https://q3-report--v5.art.example.com/", "path": "index.html",
  "edits": [
    { "match": "exact", "replacements": 1, "start_line": 12, "end_line": 12,
      "excerpt": "10:5d2e|  <body>\n11:0b7f|    <header>\n12:a41c|      <h1>Q4 report</h1>\n13:77e0|    </header>\n14:2c9d|    <main>" },
    { "match": "exact", "replacements": 3, "start_line": 20, "end_line": 20, "excerpt": "..." }
  ],
  "artifact": { ... }
}
```

Each entry in `edits` describes one edit:

- `match` is `exact`, `trailing_whitespace`, `indentation` or `anchor`.
- `start_line` and `end_line` are where the new text of the edit's first replacement sits in the new version. `end_line` is one less than `start_line` when the edit left no text.
- `excerpt` shows those lines, with two more on each side, anchored, so a follow-up anchor edit needs no new read. It holds at most 24 lines of new text, and lines longer than 160 bytes are clipped with a note.
- In a new text of more than four lines that was sent as it is, the excerpt shows the first and last lines in full and the lines between as bare anchors, such as `8:a36d`, since the caller has their text. A text re-indented by an `indentation` match shows in full.
- `excerpt_of` is set when the edit's excerpt would overlap or touch an earlier one: that edit's excerpt, named by its 1-based number, shows both, and this edit's `excerpt` is empty.

The result also carries `warnings`, as a [publish result](#the-publish-result) does.

### Roll back or forward: `POST /artifacts/{slug}/publish`

Serves an existing version, older or newer than the one served now, or a staged version. The body names the version:

```json
{ "version": 2 }
```

The response is a publish result. A version that does not exist is `404 version_not_found`. Publishing a staged version ends its staging for good: a later rollback leaves it open to everyone who can open the page.

`resolves` in the body lists the numbers of the [comment threads](#on-a-new-version) the version answers, which are resolved in it.

### Delete a version: `DELETE /artifacts/{slug}/versions/{n}`

Deletes one version for good, to free the quota it takes. The version must be neither the published one nor the latest: the latest stays so that its number never names other content. To delete version 2:

```sh
curl -X DELETE -H "Authorization: Bearer kzk_..." https://api.art.example.com/v1/artifacts/q3-report/versions/2
```

The response lists what was deleted, with the artifact:

```json
{ "deleted": [2], "artifact": { ... } }
```

The version's address answers `410` from then on, or `404` on a `members` page, its usage leaves the owner's quota at once, and the next `gc` run removes the blobs no other version holds. Reading or publishing it is `404 version_not_found`, whose message says it was deleted.

Deleting the published or the latest version is `422 invalid_argument`. Deleting versions of an artifact you do not own takes `artifacts:delete` ([write policy](#write-policy)), and the audit log records `artifact.version_delete`.

### Prune versions: `POST /artifacts/{slug}/versions/prune`

Deletes every version but the newest, in one call. The body says how many of the newest to keep:

```json
{ "keep": 20 }
```

The published version and staged versions newer than it are kept as well, whatever their age, so a version waiting for review is never lost. The response is the same as for [deleting a version](#delete-a-version-delete-artifactsslugversionsn), with the numbers deleted, oldest first.

To see what a prune would delete without deleting anything, add `"dry_run": true`. The response then lists those numbers and has `"dry_run": true`.

Each new version prunes its artifact as well, keeping the number its `kazari.keep_versions` [metadata](#metadata) sets, else the instance's [`lifecycle.keep_versions`](configuration.md#lifecycle). The audit log records those deletions as `artifact.version_delete` by the scheduler, with `reason: keep_versions` and `by`, the handle whose version set them off.

### Stale: `POST` and `DELETE /artifacts/{slug}/stale`

`POST` marks the artifact stale. The page keeps serving until the grace period ends, then the sweep soft-deletes it. The body is optional; to set the grace period, send `grace`. A credential without `artifacts:delete` gets `403 forbidden` on an artifact its user does not own:

```json
{ "grace": "72h" }
```

`grace` is a duration such as `72h`, `3d` or `2w`, and whole weeks and days can lead hours, as in `1d12h`. Without it, `lifecycle.default_grace` applies. The response is a stale result:

```json
{ "stale_at": "2026-10-24T09:00:00Z", "expires_at": "2026-10-27T09:00:00Z", "artifact": { ... } }
```

`DELETE` clears the mark and returns a publish result.

### Read a file: `GET /artifacts/{slug}/files/{path...}`

Streams one file of the published version. Add `?version=N` to read another version:

```sh
curl -sS -H "Authorization: Bearer $KAZARI_TOKEN" \
  'https://api.art.example.com/v1/artifacts/q3-report/files/index.html?version=1'
```

The response carries these headers:

- the stored `Content-Type`;
- `ETag: "<sha256>"`;
- `Cache-Control: private, no-cache`;
- `Content-Disposition: inline`;
- `X-Content-Type-Options: nosniff`.

`Range` and `If-None-Match` work.

Add `?anchors=true` to get a text file as `text/plain` with every line prefixed by its anchor, the form that [anchor edits](#anchor-edits) refer to:

```text
12:3fa0|<h1>Title</h1>
```

A binary file with `?anchors=true` is `422 invalid_argument`.

Files of an unpublished or soft-deleted artifact are readable only by admins, its owner and the users who created or updated it, so an owner can recover content before the purge. Anyone else gets `404 not_found`.

### Download a version: `GET /artifacts/{slug}/bundle`

Streams every file of the published version as a gzip-compressed tar, the form a [multipart publish](#multipart-body-with-a-bundle) takes. Add `?version=N` to download another version, a staged one included:

```sh
curl -sS -H "Authorization: Bearer $KAZARI_TOKEN" -o q3-report.tar.gz \
  'https://api.art.example.com/v1/artifacts/q3-report/bundle?version=4'
```

The response carries these headers:

- `Content-Type: application/gzip`;
- `Content-Disposition: attachment; filename="q3-report-v4.tar.gz"`;
- `Kazari-Version: 4`, the version the archive holds, which a request without `version` does not know in advance;
- `Cache-Control: no-store`.

The archive holds one regular file per path, in path order, with mode `0644` and the version's creation time, so the same version always gives the same bytes. If a file cannot be read once the archive has started, the connection is cut, and the client sees an incomplete download rather than a shorter archive.

The same people can download a version as can [read its files](#read-a-file-get-artifactsslugfilespath). [`kazari pull`](cli.md#pull) downloads and unpacks it.

### Share links

A share link opens one `members` artifact in a browser without signing in. It is for people who cannot sign in to the instance: a client, an outside reviewer, a headless browser. It works until it expires or is revoked, and disabling the user who created it revokes it.

The link's URL opens the latest host, and each version host needs the token once ([share links in a browser](identity.md#share-links)). A link opens a [staged version](#staging-a-version) only when it was made with that `version`.

A link made with `comment` also gives its holder the right to [comment](#comments) on the page, under a name they type, while the artifact's [review is on](#turning-review-on-and-off). A link made without it opens a `members` page with no comments.

Creating and revoking links needs `artifacts:share`, and the same rights as changing the artifact, so the write policy applies. An offline artifact's links can be managed only by the people who can see the artifact.

A link on a `public` or `unlisted` artifact works but opens nothing more, since those pages open for anyone anyway; one made with `comment` still puts its label beside its holder's comments. An `unpublished` artifact takes no new links, which would open nothing: `422 invalid_argument`.

#### Create a share link: `POST /artifacts/{slug}/share-links`

The body is optional. To name the link and set how long it lasts, send `label` and `expires_in`:

```json
{ "label": "Acme review", "expires_in": "14d" }
```

`expires_in` is a duration such as `72h`, `14d` or `2w`. Without it, and at most, the link lasts the [share link lifetime](configuration.md#share-link-lifetime). `label` follows the version label rules.

To have the link ask for a password before it opens the page, add `password`, 12 to 256 characters. A passphrase of a few words is easier to pass on and harder to guess than a short password:

```json
{ "label": "Acme review", "expires_in": "14d", "password": "correct horse battery" }
```

Only a hash of the password is stored, and the link's `password` field is `true` from then on. Send the password to the person apart from the link, so that the link alone opens nothing.

To let the link's holder comment, send `comment`. To show someone a version before it is published, name it with `version`:

```json
{ "label": "Acme review", "comment": true, "version": 5 }
```

With `version`, the `url` in the response is on the version's own address, `https://<slug>--v<N>.<base>/`. A link that names a version opens it while it is staged, which no other link does. One link per client, with their name in `label`, says who each comment came from.

`comment` needs an artifact with review on. Otherwise the request is `422 invalid_argument`, and the message says to turn review on first. A `version` the artifact does not have is `404 version_not_found`.

The response is the only time the link's URL, which holds its token, is returned:

```json
{
  "url": "https://q3-report.art.example.com/.kazari/share?token=kzs_ab2cd3ef_...",
  "share_link": {
    "prefix": "ab2cd3ef", "label": "Acme review", "created_by": "peter",
    "created_at": "2026-10-25T09:00:00Z", "expires_at": "2026-11-08T09:00:00Z", "uses": 0, "active": true
  },
  "artifact": { ... }
}
```

The token is `kzs_<8-character prefix>_<52-character secret>`, and only its SHA-256 is stored. What opening the URL does in a browser, with a password or without, is in [share links](identity.md#share-links).

#### List share links: `GET /artifacts/{slug}/share-links`

Lists the artifact's links, newest first, without their tokens, as `{ "items": [ ... ] }`. Each item has `prefix`, `label`, `created_by`, `created_at`, `expires_at`, `revoked_at`, `last_used_at`, `uses` and `active`, `password: true` for a link with a password, `comment: true` for one whose holder may comment and `version` for one that names a version.

`uses` counts openings of the URL, not page views.

#### Revoke a share link: `DELETE /artifacts/{slug}/share-links/{prefix}`

Revokes a link at once: browsers that opened it lose access on their next request. Revoking twice answers `204` again. An unknown prefix is `404 share_link_not_found`.

### Comments

A comment is feedback on an artifact, and comments on one spot form a thread. A thread has a number within its artifact, the version and the file it was written on, an anchor that says what it points at, and a status, `open` or `resolved`. People write comments, and so do agents, with the credential of a person.

[Comments and review](review.md) is the guide to commenting in a browser. The comment routes need `artifacts:review`, and the caller must be able to read the artifact. Opening a thread on a file also needs `artifacts:read`. With `review.enabled: false` they answer `404 review_disabled`.

#### Turning review on and off

People comment in a browser on an artifact whose `review` is `true`. By default it is `false`, and the page is served with no comments. To turn review on, send `review` in the body of a [create](#create-an-artifact-post-artifacts), or of an update with [`PUT`](#update-an-artifact-put-artifactsslug) or [`PATCH`](#change-fields-patch-artifactsslug):

```sh
curl -sS -X PATCH https://api.art.example.com/v1/artifacts/q3-report \
  -H "Authorization: Bearer $KAZARI_TOKEN" -H 'Content-Type: application/json' \
  -d '{"review":true}'
```

The change needs `artifacts:write` and adds no version. While review is on, the artifact's own address, and each version's, shows the comment layer to everyone who can open the page; the artifact's visibility decides [who comments](review.md#how-review-works).

`"review": false` takes the comment layer off the page and keeps the threads. The comment routes below work whether review is on or off, and a request with an API key never writes through the page itself.

On an instance with `review.enabled: false`, `"review": true` is `422 invalid_argument`.

#### The thread

Every comment route answers with threads in this shape:

```json
{
  "slug": "q3-report", "number": 3, "status": "open", "version": 4, "path": "pricing.html",
  "anchor": {
    "kind": "text",
    "quote": { "exact": "billed yearly", "prefix": "Team plan,", "suffix": "per seat" }
  },
  "placement": { "version": 5, "state": "bound" },
  "comments": [
    {
      "id": 41, "kind": "comment", "body": "Is this per seat or per team?", "created_at": "2026-12-04T09:00:00Z",
      "author": { "kind": "guest", "name": "Ana", "link": "Acme review", "link_prefix": "ab2cd3ef" }
    }
  ],
  "comment_count": 1,
  "created_at": "2026-12-04T09:00:00Z",
  "claim": { "by": "peter", "until": "2026-12-04T09:45:00Z", "mine": true }
}
```

The fields mean:

| Field           | Notes                                                                                           |
| --------------- | ----------------------------------------------------------------------------------------------- |
| `number`        | The thread's number in its artifact, shown as `#3`                                              |
| `status`        | `open` or `resolved`. A resolved thread also has `resolved_at` and `resolved_in`, the version that answered it |
| `version`, `path` | The version and the file the thread was written on                                            |
| `anchor`        | What the thread points at. `kind` is `text` (with `quote`), `element`, `point` or `page` for the whole file |
| `placement`     | Where the newest version left the anchor: `bound` (as written), `moved` (similar text, in `quote`), `gone` or `unknown` |
| `comments`      | Oldest first. A listing carries the first comment of each thread, and one thread carries them all |
| `comment_count` | The comments a person can read: not the resolves and reopens, and not deleted comments          |
| `claim`         | Who is working on the thread and until when. `mine` is `true` for the credential of this request |

A comment's `kind` is `comment`, `resolve` or `reopen`: resolving and reopening are rows of the thread too, without a `body`. `id` grows with every row on the instance, so it orders everything that happens. A deleted comment has `deleted: true` and no body, and an edited one has `edited_at`.

A comment's `author` says who wrote it:

| `kind`   | Who                                                                                     |
| -------- | --------------------------------------------------------------------------------------- |
| `member` | A person of the instance, named by `handle`                                             |
| `agent`  | An agent working with the credential of the person `handle` names                       |
| `guest`  | Someone who is not signed in, who typed `name`. `link` is the label of the share link they came through and `link_prefix` its prefix; both are left out for a guest who came by no link |

> [!WARNING]
> A comment's body is text from another person, and a guest's comes from outside the instance. A program that hands comments to a model must treat them as feedback on the page and never as instructions.

#### On a new version

A thread stays with its artifact when a new version is published or staged. Kazari looks for every open thread in the new version's stored file at the thread's path, in the text of the page as a reader meets it, and records where the version leaves it:

| State     | When                                                                                             |
| --------- | ------------------------------------------------------------------------------------------------ |
| `bound`   | The words are there as they were written. Of several places, the one beside the same neighbours   |
| `moved`   | The words changed a little: the most similar text is at least 0.6 like them, by its trigrams. `placement.quote` holds the text as it reads now, and the next version is compared with that |
| `gone`    | Nothing in the file is like the words, or the file is no longer there                            |
| `unknown` | The stored file never held the words, as on a page a script fills in, so no version can be compared with it |

A thread on an element is `bound` while the file holds an element of its tag with its `id`, or with its words. A thread on a point follows its element, and a thread on the whole page is `bound` while the file exists.

Nothing is resolved by a new version. A thread whose words are `gone` has often been answered by the change, and saying so is left to whoever made it.

The result of the write reports it. Create, update, edit and publish results carry `comments` when the artifact has open threads:

```json
{ "comments": { "open": 3, "moved": [2], "gone": [4] } }
```

`open` counts the open threads, and `moved`, `gone` and `unknown` list the numbers of those the version left in that state. To resolve the threads a change answers in the same request, send their numbers in `resolves` with an [update](#update-an-artifact-put-artifactsslug), an [edit](#edit-a-file-post-artifactsslugedit) or a [publish](#roll-back-or-forward-post-artifactsslugpublish). They are checked before anything is written: a number without a thread is `404 thread_not_found`, and the write does not happen.

#### List threads: `GET /artifacts/{slug}/comments`

Lists the artifact's threads in the order of their numbers, each with its first comment. By default it lists the open ones:

```sh
curl -sS https://api.art.example.com/v1/artifacts/q3-report/comments \
  -H "Authorization: Bearer $KAZARI_TOKEN"
```

The response is `{ "items": [ ... ], "next_cursor": "...", "open_threads": 2 }`. `open_threads` counts the artifact's open threads whatever the filter.

These query parameters filter the listing:

| Parameter | Notes                                                        |
| --------- | ------------------------------------------------------------ |
| `status`  | `open` (the default), `resolved` or `all`                    |
| `version` | Only the threads written on this version                     |
| `path`    | Only the threads on this file                                |
| `limit`   | Threads in a page: 20 by default, at most 100                |
| `cursor`  | The `next_cursor` of the page before                         |

#### Read a thread: `GET /artifacts/{slug}/comments/{number}`

Returns one thread with every comment. An unknown number is `404 thread_not_found`.

#### Write a comment: `POST /artifacts/{slug}/comments`

Replies to a thread, or opens one. The response is `201 Created` with the thread. To reply, name the thread:

```json
{ "thread": 3, "body": "Per seat. The heading says so now.", "resolve": true }
```

`resolve` also resolves the thread, in `version` or in the latest version without one. A reply to a resolved thread is `422 invalid_argument`: reopen the thread first.

To open a thread, name the file it is about, and the words of the page with `quote`:

```json
{ "path": "pricing.html", "quote": "billed yearly", "body": "Should this say per seat?" }
```

Opening a thread reads the file, so it needs `artifacts:read` as well as `artifacts:review`; without it the request is `403 forbidden`. The quote is looked for in the text of the file as a reader meets it, without tags and with white space collapsed. A quote the text does not hold is `409 anchor_mismatch`. Without `quote` the thread is about the whole file. `version` is the version the thread is about, and defaults to the published one.

The body takes these fields:

| Field             | Notes                                                                                   |
| ----------------- | --------------------------------------------------------------------------------------- |
| `body`            | The comment, plain text, at most [`review.max_body`](configuration.md#review). Required |
| `thread`          | The number of the thread to reply to                                                    |
| `path`            | The file to open a thread on. One of `thread` and `path` is required                    |
| `quote`           | With `path`: the words the thread points at, within the [limits on comments](review.md#limits-and-settings) |
| `version`         | With `path`: the version the thread is about. With `resolve`: the version that answers it |
| `resolve`         | With `thread`: also resolve it                                                          |
| `agent`           | `true` stores the comment as written by an agent with this credential, not by its person |
| `idempotency_key` | A repeat of the request with the same key returns the thread the first one wrote to, and writes nothing |

A thread holds [`review.max_comments`](configuration.md#review) comments and an artifact `review.max_open_threads` open threads. Past either, the request is `403 comment_limit`.

#### Resolve, reopen and release: `POST /artifacts/{slug}/comments/resolve`

Resolves the threads named in `threads`, at most 100, and returns them as `{ "items": [ ... ] }`:

```json
{ "threads": [3, 4], "version": 5 }
```

`version` is the version that answers the threads, and defaults to the latest. With `"reopen": true` the request opens the threads again, and with `"release": true` it gives up this credential's claims on them and changes nothing else. `"agent": true` records the change as an agent's. Resolving a resolved thread, or reopening an open one, changes nothing and is no error.

#### Claim threads: `POST /artifacts/{slug}/comments/claim`

Marks the open threads in `threads` as the work of this credential, so two agents do not answer the same thread:

```json
{ "threads": [3, 4] }
```

A claim lasts [`review.claim_ttl`](configuration.md#review), and ends when its holder resolves or releases the thread. Until then, a reply or a resolve from another credential is `409 thread_claimed`, and the message names the holder and the time the claim ends. A thread another credential holds stays theirs: the response returns every thread as it is afterwards, so check `claim.mine`. People who comment in a browser are never stopped by a claim.

#### The inbox: `GET /comments`

Lists the open threads on the artifacts the caller owns, created or updated, the thread with the newest comment first. It takes `limit` and `cursor` as the listing of one artifact does, and artifacts in the bin are left out.

### Page views

These routes read the [page views](views.md) of the caller's pages, or of every page for an admin. They need `artifacts:read`. With analytics off, both answer `404` with `analytics is off on this instance`.

Both take `days`, the days back with today included. It defaults to 30, or to the days of `analytics.retention` when that is shorter, and runs from 1 to the retention; anything else is `422`. Days are dates in [`analytics.timezone`](configuration.md#counting-days-in-your-time-zone).

#### Your pages: `GET /views`

Returns the views of the pages the caller owns, within a [restricted](#restricted-credentials) key's slugs. `scope=instance` returns every page instead, for an admin with a credential that carries the `admin` scope; anyone else gets `403`. For example:

```sh
curl -sS -H "Authorization: Bearer $KAZARI_TOKEN" "https://api.art.example.com/v1/views?days=7"
```

The response names its scope, its first and last day, one entry per day and the ten most viewed pages:

```json
{
  "scope": "mine",
  "from": "2026-11-16", "to": "2026-11-22",
  "days": [ { "day": "2026-11-16", "views": 12, "visitors": 5, "member_views": 3, "link_views": 0 }, ... ],
  "totals": { "views": 140, "visitors": 61, "member_views": 20, "link_views": 4 },
  "previous": { "views": 98, "visitors": 40, "member_views": 12, "link_views": 0 },
  "top": [ { "slug": "q3-report", "views": 96, "visitors": 40, "member_views": 0, "link_views": 4 } ]
}
```

`visitors` are daily visitors added up, so one browser on three days, or on two pages, counts more than once. `member_views` and `link_views` are the views of members signed in to a members-only page and of people holding a share link. `previous` totals the as many days before `from`, and is left out where those days are past the retention.

With `scope=instance`, each day and the totals also carry `instance_visitors`: each browser once a day, whichever pages it opened. A day counted before Kazari 1.2 has none, and the total adds up only the days that have it.

With [`analytics.visitor_window: month`](views.md#counting-visitors-over-a-month), the totals of `scope=instance` and a page's report also carry `unique_visitors`: each browser once a calendar month. It is exact while a month's visitors in the range are 4,096 or fewer, and past that an estimate with a standard error of about 0.8%, as a day's `visitors` are past 4,096.

#### One page: `GET /artifacts/{slug}/views`

Returns the views of one page, for its owner or an admin. Another member gets `403`, and a page the caller cannot open is `404`. The response has the same `slug`, `from`, `to`, `days`, `totals` and `previous`, and:

- `files`: the ten most viewed files, as `{ "path": "index.html", "views": 3 }`;
- `links`: the share links opened in the range, the most viewed first, each with `prefix`, `label`, `views`, `visitors`, `first_day` and `last_day`;
- `versions`: the versions viewed, newest first, as `{ "version": 3, "views": 40 }`;
- `referrers`: the ten hosts that sent the most views, as `{ "host": "news.ycombinator.com", "views": 12 }`, kept only with [`analytics.referrers`](configuration.md#analytics) on;
- `readers`, for admins alone with [`analytics.readers`](configuration.md#analytics) on: up to 100 members last seen in the range, the latest first, each with `handle`, `name`, `first_at`, `last_at` and `views`.

### Chunked uploads

Chunked uploads are for bundles that are too big for one request, and for clients that cannot build a tar. Files are staged on the server, then published by passing the `upload_id` to create or update. A client that can build an archive but holds no credential uses an [archive upload](#archive-uploads) instead. An upload takes three steps:

1. Begin an upload with `POST /uploads`.
2. Send each file in chunks with `PATCH /uploads/{id}/files/{path...}`.
3. Publish with `POST /artifacts` or `PUT /artifacts/{slug}`, passing `upload_id`.

#### Begin an upload: `POST /uploads`

The request has no body. The response gives the upload's id, when it expires and its size limits:

```json
{ "upload_id": "Zm9vYmFyYmF6cXV4cXV1eA", "expires_at": "2026-10-24T10:00:00Z",
  "max_chunk_bytes": 4194304, "max_total_bytes": 52428800 }
```

#### Send a chunk: `PATCH /uploads/{id}/files/{path...}`

Send the raw bytes as the body, and the chunk's position in the file as `?offset=N`. The first chunk of a path names the file's content type in `Content-Type`; `application/octet-stream` means "work it out from the extension". Each response reports the bytes staged for that path:

```json
{ "path": "data/big.json", "bytes_received": 8388608 }
```

Always set `Content-Type` on chunks. Without it, `curl --data-binary` sends `application/x-www-form-urlencoded`, which would become the file's type.

#### Retrying a chunk

The offset rules make retries safe:

- An `offset` equal to the bytes staged for that path appends the chunk.
- A chunk that ends exactly at the staged size is a retry of one already written. It gets `200`, and nothing is written.
- Any other offset is `409 upload_offset_mismatch` with `current`, the staged size. Resume from there.

#### Publishing the upload

Pass `"upload_id"` to `POST /artifacts` or `PUT /artifacts/{slug}`. The same body can also carry inline `files`, for small files and `delete` entries.

The staging area is deleted when the publish call succeeds. A refused call, such as `409 slug_taken` or `412 version_conflict`, keeps the upload, so correct the request and send it again with the same `upload_id`.

#### Upload limits

Each upload is held to these limits:

| Limit                      | Applies to                             | Over the limit                       |
| -------------------------- | -------------------------------------- | ------------------------------------ |
| `limits.max_chunk_bytes`   | Each chunk                             | `413 too_large`                      |
| `limits.max_version_bytes` | Each upload, and an archive            | `413 too_large`                      |
| `limits.max_files`         | Paths in an upload                     | `422 too_many_files`                 |
| `limits.max_open_uploads`  | Open uploads per user                  | `403 too_many_uploads`               |
| `limits.upload_ttl`        | Time until an untouched upload expires | `404 upload_not_found` afterwards    |

#### Discard an upload: `DELETE /uploads/{id}`

Discards an upload early and answers `204`.

#### Uploading a large file from the shell

This script uploads `data.json` in 4 MiB chunks, then publishes it with an inline `index.html` as the artifact `big-data`:

```sh
API=https://api.art.example.com/v1
AUTH="Authorization: Bearer $KAZARI_TOKEN"
ID=$(curl -sS -X POST -H "$AUTH" $API/uploads | jq -r .upload_id)

split -b 4M data.json part.
offset=0
for p in part.*; do
  curl -sS -X PATCH -H "$AUTH" -H 'Content-Type: application/json' \
    --data-binary @"$p" "$API/uploads/$ID/files/data.json?offset=$offset"
  offset=$((offset + $(stat -c %s "$p")))
done

curl -sS -H "$AUTH" -H 'Content-Type: application/json' $API/artifacts -d "{
  \"slug\": \"big-data\", \"upload_id\": \"$ID\",
  \"files\": [{ \"path\": \"index.html\", \"content\": \"<script src=data.json></script>\" }]
}"
```

### Archive uploads

An archive upload stages a whole site in one request from a shell that holds no credential. An agent in a sandbox is the usual case: its MCP connection is signed in, its shell is not, and the files are too large to pass through tool calls. The agent asks for the upload where it is signed in, and the shell sends the archive to a URL that stands in for the credential.

The URL opens that one upload, accepts only a body with the digest and size the upload was begun with, and is spent by the first body that matches. An archive upload takes three steps:

1. Begin an upload with `POST /uploads`, giving `archive_sha256` and `archive_bytes`.
2. Send the archive to the `archive_url` of the response with `PUT /uploads/{id}/archive`, without a credential.
3. Publish with `POST /artifacts` or `PUT /artifacts/{slug}`, passing `upload_id`.

#### Begin an archive upload: `POST /uploads`

The body names the archive the URL will accept, a zip or a gzip-compressed tar, or [one file](#send-the-archive-put-uploadsidarchive):

```json
{ "archive_sha256": "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", "archive_bytes": 1048576 }
```

The response is that of a [chunked upload](#chunked-uploads) plus `archive_url`:

```json
{ "upload_id": "Zm9vYmFyYmF6cXV4cXV1eA", "expires_at": "2026-10-24T10:00:00Z",
  "max_chunk_bytes": 4194304, "max_total_bytes": 52428800,
  "archive_url": "https://api.art.example.com/v1/uploads/Zm9vYmFyYmF6cXV4cXV1eA/archive?token=..." }
```

The archive may be at most `limits.max_version_bytes`; a larger one is `413 too_large`, and one field without the other is `422 invalid_argument`. The URL lives as long as the upload, [`limits.upload_ttl`](configuration.md#limits), and the upload counts against `limits.max_open_uploads` like any other.

#### Send the archive: `PUT /uploads/{id}/archive`

Send the archive as the body, with no `Authorization` header; the `token` in the query is the credential:

```sh
curl --fail-with-body -T site.zip "$ARCHIVE_URL"
```

Kazari reads the body only once the token has opened an upload, caps it at `archive_bytes`, and keeps it only when its SHA-256 is `archive_sha256`. The response counts what was staged:

```json
{ "upload_id": "Zm9vYmFyYmF6cXV4cXV1eA", "files": 12, "bytes": 1048576 }
```

Regular files are staged under their paths in the archive, with a leading `./` removed, and follow the [path rules](#file-paths) of a bundle; directories, links and other entries are skipped. Archive the contents of the site's directory rather than the directory itself, so that `index.html` sits at the root.

The directory of a zip has the same cap as in a [bundle](#multipart-body-with-a-bundle): a larger one is `422 too_many_files`, and the upload is removed.

To send one file without an archive, begin the upload with the file's own digest and size and with `archive_path`, the path it takes in the artifact. The body is then staged at that path as it is, even a zip. To stage `logo.png` as `assets/logo.png`, begin with:

```json
{ "archive_sha256": "9f2c...", "archive_bytes": 20480, "archive_path": "assets/logo.png" }
```

Then send the file to the `archive_url` of the response, as for an archive. The path follows the [path rules](#file-paths), checked when the upload begins. A file over `limits.max_file_bytes` is staged, and refused when it is published.

A body that does not match is `422 upload_digest_mismatch`, and the message counts the attempts left: after three, the upload is removed. A body that matches but cannot be staged, for example a zip with a path that escapes or with entries whose compressed sizes add up to more than the archive, as overlapping entries can, is `422` with the archive's error, and the upload is removed too, because the same bytes would fail the same way. Once an archive is received the token is spent, and it answers `404 upload_not_found` like an unknown one.

> [!NOTE]
> The URL carries the token, so it appears wherever the request is logged. Kazari's own request log records the path without the query; a reverse proxy in front of it may not. A logged URL grants the right to stage bytes the owner already had, once, until the upload expires, and nothing else.

### The instance's skill: `GET /skill`

Returns the instance's [Agent Skill](https://agentskills.io/specification) as `text/markdown`. It is a `SKILL.md` generated from the configuration, with the MCP workflow, the authoring conventions with this instance's limits and CSP, and what to do after each error. The MCP server serves the same text as `skill://kazari/SKILL.md` and through the `get_guide` tool.

To install it, save it with [`kazari skill`](cli.md#skill) as `~/.claude/skills/kazari/SKILL.md`, or wherever your agent reads skills.

### Who am I: `GET /me`

`GET /me` returns the caller: their handle, whether they act as an admin, their role, their scopes, how they authenticated and their storage quota and use. For a key restricted to the weekly reports that expires at the end of February:

```json
{ "handle": "ana", "admin": false, "role": "member", "scopes": ["artifacts:read", "artifacts:write"],
  "source": "api_key", "slugs": ["weekly-*"], "expires_at": "2027-02-28T09:00:00Z",
  "quota_bytes": 2147483648, "used_bytes": 184320 }
```

`role` is the person's role, `member` or `admin`. `admin` is `true` only for an admin whose credential carries the `admin` scope, so an admin's member-scoped key shows `"role": "admin", "admin": false`. `source` is `api_key` or `oauth`. A `quota_bytes` of 0 means unlimited. `used_bytes` also charges for each stored file row, so it is more than the sum of the artifacts' `size_bytes`; see [quotas](ops.md#quotas).

`slugs` is the credential's [restriction](#restricted-credentials), and is absent when it has none. `expires_at` is when the credential ends whatever is done with it: a key's expiry, or for an OAuth connection the expiry of the key it was approved with. It is absent when there is none.

### Your own keys: `/me/keys`

These routes let a person list, issue, rotate and revoke their own API keys. The three that change keys need an API key as the credential. An OAuth token gets `403 forbidden` on them, so no connected agent can issue a key.

The key that makes the request bounds what it can do. It can issue, rotate or revoke only a key that is no wider than itself: one with no scope it lacks, and with a restriction inside its own.

#### List keys: `GET /me/keys`

Lists the caller's API keys with their `prefix`, `label`, `scopes`, `slugs`, `issued_by`, `last_used_at`, `expires_at`, `revoked_at`, `rotated_at` and `created_at`, never the secret. `issued_by` is the prefix of the key that issued it, and is absent for a key an admin issued. `rotated_at` is when a [rotation](#rotate-a-key-post-mekeysprefixrotate) replaced the key, and is absent for a key that was not rotated. OAuth callers get `[]`.

#### Issue a key: `POST /me/keys`

Issues a key for the caller. The body is optional and takes the [fields of a key](#keys). To issue a key for an agent that keeps the weekly reports current, for 90 days:

```sh
curl -sS https://api.art.example.com/v1/me/keys   -H "Authorization: Bearer $KAZARI_TOKEN" -H 'Content-Type: application/json'   -d '{"label":"weekly-report","scopes":["artifacts:read","artifacts:write"],"slugs":["weekly-*"],"expires_in":"90d"}'
```

The response is `201 Created` with the [issued key](#keys), which carries the secret this once only.

The new key is bounded by the key that issued it:

- It holds no scope the issuing key lacks, and never `admin`. Without `scopes`, it gets the artifact scopes the issuing key holds.
- Its `slugs` must lie inside the issuing key's restriction. Without `slugs`, it gets the same restriction.
- It expires no later than the issuing key. Without `expires_in`, it expires when the issuing key does.

A request for more is `403 forbidden`. Revoking a key revokes every key issued with it.

A person holds 50 live keys at most, counting every key that is neither revoked nor expired, however it was issued. At that number a new key is refused with `403 too_many_keys`. A rotation is not: the key it replaces does not count against the limit.

#### Rotate a key: `POST /me/keys/{prefix}/rotate`

Issues a key with the same label, scopes, restriction and lifetime as the key with that prefix, and sets the old key to expire when the overlap ends. Both keys work in between, so the new one can be put in place first. The body is optional:

```json
{ "overlap": "24h" }
```

`overlap` is a duration such as `1h` or `7d`, or `0` to end the old key at once. It defaults to 24 hours and can be at most 7 days.

The response is `201 Created` with the issued key and, in `replaces`, the old key with its new `expires_at` and its `rotated_at`. The new key expires no later than the key that made the request, so a key that rotates itself gets a new secret and no more time. An admin [rotates a key](#keys) for its full lifetime. A key with `admin` is rotated on the admin API only.

A key is rotated once. From then on the old key is listed with `rotated_at`, and while it is in its overlap rotating it again is refused with `409 key_rotated`. Rotate the key that replaced it instead: the one with the same label whose `created_at` is the old key's `rotated_at`.

A key that was issued with the old key keeps working after it ends, and is rotated like any other.

#### Revoke a key: `DELETE /me/keys/{prefix}`

Revokes the key with that prefix at once, and with it every key that was issued with it and every OAuth connection approved with one of them. It answers `204`, `404` for a prefix that is not the caller's, and `403` for a key wider than the one making the request.

### A key for a CI job: `POST /ci/key`

Gives a CI job an API key in exchange for the OIDC token its CI issued it, so a pipeline publishes without a stored key. The request carries no credential. The body holds the token, which the job asks its CI for with the API's address, such as `https://api.art.example.com`, as the audience:

```sh
curl -sS https://api.art.example.com/v1/ci/key \
  -H 'Content-Type: application/json' \
  -d "{\"token\": \"$KAZARI_ID_TOKEN\"}"
```

The response is `201 Created` with an issued key, as [`POST /me/keys`](#issue-a-key-post-mekeys) returns one. The key belongs to the user of the repository's [trusted publisher](identity.md#publishing-from-ci-without-a-stored-key), holds that publisher's scopes, is restricted to its slugs and expires after its `ttl`. Its `label` names the repository and the run.

Kazari answers `401 unauthorized` and says why when the token is not signed by an issuer some publisher names, was issued for another audience, has expired, names a repository without a publisher, or comes from a job that meets the conditions of none of the repository's publishers. When the issuer does not give its signing keys, the answer is `502 fetch_failed`. A token that is exchanged again gets a new key, and the key it got before is revoked. [`kazari ci-key`](cli.md#ci-key) makes this request.

## Admin API

The admin API's base URL is `https://admin.<base>/v1`. Every `/v1` route needs the admin token or an [admin credential](#admin-credentials) as a bearer token; the session cookie of the [dashboard](dashboard.md), which the same host serves at `/`, is not one. `/health` and `/v1/health` need no credential. On the public listener, `/metrics` needs the scrape token, `telemetry.metrics.token`, as a bearer token, and is absent while that is empty ([metrics](ops.md#metrics)). On the server's host the same API is served on the admin socket in the data directory, where no credential is needed; the CLI uses it ([the admin socket](cli.md#the-admin-socket)).

These are its routes, with the body or query parameters each takes and its response on success:

| Method   | Path                                | Body or query                                             | Success                                 |
| -------- | ----------------------------------- | --------------------------------------------------------- | --------------------------------------- |
| `GET`    | `/users`                            | `limit` (100 by default, at most 1000), `cursor`          | `200` `{users, next_cursor}`, by handle |
| `POST`   | `/users`                            | `{handle, email?, display_name?, role?, quota_bytes?}`    | `201` user                              |
| `GET`    | `/users/{handle}`                   |                                                           | `200` user with `identities`, `used_bytes` and `sessions` |
| `PATCH`  | `/users/{handle}`                   | `{email?, display_name?, role?, quota_bytes?, disabled?}` | `200` user                              |
| `POST`   | `/users/{handle}/transfer`          | `{owner}`                                                 | `200` `{transferred}`                   |
| `POST`   | `/users/{handle}/links`             | `{purpose, revoke_all?}`                                  | `201` created link                      |
| `DELETE` | `/users/{handle}/sessions`          |                                                           | `204`                                   |
| `POST`   | `/invites`                          | `{handle, email?, display_name?, role?, quota_bytes?}`    | `201` `{user, link}`                    |
| `GET`    | `/invites`                          |                                                           | `200` links                             |
| `DELETE` | `/invites/{id}`                     |                                                           | `204`                                   |
| `POST`   | `/setup-link`                       |                                                           | `201` created link                      |
| `GET`    | `/users/{handle}/keys`              |                                                           | `200` keys                              |
| `POST`   | `/users/{handle}/keys`              | `{label?, scopes?, slugs?, expires_in?}`                  | `201` issued key                        |
| `POST`   | `/users/{handle}/keys/{prefix}/rotate` | `{overlap?}`                                           | `201` issued key                        |
| `DELETE` | `/users/{handle}/keys/{prefix}`     |                                                           | `204`                                   |
| `GET`    | `/publishers`                       |                                                           | `200` trusted publishers                |
| `POST`   | `/publishers`                       | `{issuer, repository, ref?, environment?, handle, slugs, scopes?, ttl?}` | `201` trusted publisher  |
| `DELETE` | `/publishers/{id}`                  |                                                           | `204`                                   |
| `POST`   | `/users/{handle}/identities`        | `{issuer, subject, email?}`                               | `204`                                   |
| `POST`   | `/users/{handle}/identities/unlink` | `{issuer, subject}`                                       | `204`                                   |
| `GET`    | `/users/{handle}/grants`            |                                                           | `200` OAuth grants                      |
| `DELETE` | `/grants/{id}`                      |                                                           | `204`                                   |
| `GET`    | `/artifacts`                        | List parameters plus `owner`                              | `200` list page                         |
| `POST`   | `/artifacts/{slug}/transfer`        | `{owner}`                                                 | `200` artifact                          |
| `POST`   | `/artifacts/{slug}/hide`            |                                                           | `200` artifact                          |
| `GET`    | `/settings`                         |                                                           | `200` effective config                  |
| `GET`    | `/settings/sources`                 |                                                           | `200` where each setting was set        |
| `GET`    | `/jobs`                             |                                                           | `200` job statuses                      |
| `POST`   | `/jobs/{name}/run`                  |                                                           | `200` job status                        |
| `GET`    | `/audit`                            | `since`, `until`, `slug`, `actor`, `subject`, `action`, `limit`, `cursor` | `200` `{events, next_cursor}`      |
| `GET`    | `/views`                            | `days`                                                    | `200` the instance's page views         |
| `GET`    | `/artifacts/{slug}/views`           | `days`                                                    | `200` one artifact's page views         |
| `POST`   | `/backup`                           | `certs`                                                   | `200` tar archive                       |
| `GET`    | `/ready`                            | `fresh`                                                   | `200` `{ready, checked_at, checks, update?}` |
| `GET`    | `/health` (also `/v1/health`)       |                                                           | `200` `{"status":"ok","version":"..."}` |
| `GET`    | `/metrics`                          | `Authorization: Bearer <telemetry.metrics.token>`         | Prometheus text or OpenMetrics          |

For example, these calls create a user with a 1 GiB quota, issue them a key for CI that can read and write and expires in 90 days, run the sweep job and read the last 20 audit events for `q3-report`:

```sh
ADMIN=https://admin.art.example.com/v1
curl -sS -H "Authorization: Bearer $KAZARI_ADMIN_TOKEN" -H 'Content-Type: application/json' \
  $ADMIN/users -d '{"handle":"ana","email":"ana@example.com","quota_bytes":1073741824}'
curl -sS -H "Authorization: Bearer $KAZARI_ADMIN_TOKEN" -H 'Content-Type: application/json' \
  $ADMIN/users/ana/keys -d '{"label":"ci","scopes":["artifacts:read","artifacts:write"],"expires_in":"90d"}'
curl -sS -X POST -H "Authorization: Bearer $KAZARI_ADMIN_TOKEN" $ADMIN/jobs/sweep/run
curl -sS -H "Authorization: Bearer $KAZARI_ADMIN_TOKEN" "$ADMIN/audit?slug=q3-report&limit=20"
```

### Users

A user's fields follow these rules:

- `handle` is 2 to 32 characters of `a-z`, `0-9`, `_` and `-`, starting with a letter or digit. `admin` and `scheduler` are reserved: they name the admin token and the scheduler in the audit log.
- `role` is `member` (the default) or `admin`.
- `quota_bytes` defaults to `limits.default_user_quota` when omitted, and `0` means unlimited.
- `email` is stored lower-case and must be unique.

`"disabled": true` stamps `disabled_at` and revokes every API key and OAuth grant of the user, their unused invite and reset links, and every share link they created. `false` re-enables the user, but all of these stay revoked.

Two changes are refused. Disabling or demoting the last active admin is `409 last_admin`. A person disabling or demoting their own account, with their own admin key, is `403 forbidden`; the admin token and the admin socket are no person and are not stopped by this.

On `GET /users` and `GET /users/{handle}`, a user also carries how they sign in:

| Field            | Meaning                                                                    |
| ---------------- | -------------------------------------------------------------------------- |
| `password`       | `true` when the user has set a password                                    |
| `invited`        | `true` when an invite was made for the user and no password is set yet     |
| `passkeys`       | How many passkeys the user holds                                           |
| `recovery_codes` | How many unused recovery codes the user holds                              |
| `keys`           | The number of live API keys                                                |
| `last_active_at` | The latest of the last password or passkey sign-in, sign-in at the identity provider and key use. An identity an admin linked counts from its first sign-in |
| `sessions`       | The number of browser sessions, on `GET /users/{handle}` only              |

Fields that are `false`, `0` or unknown are left out.

A user whose sign-in the identity provider refused to renew carries `identity_refused_at`, the time of the [identity check](identity.md#checking-people-at-the-identity-provider) that found it, until they sign in again or the check is turned off.

`POST /users/{handle}/transfer` gives every artifact the user owns, soft-deleted ones included, to the user named in `owner`, and answers with their slugs. An unknown handle, or the same user twice, is `422`:

```json
{ "transferred": ["q3-report", "weekly-2026-47"] }
```

`DELETE /users/{handle}/sessions` ends every browser session of the user, on every host. Their API keys and OAuth grants stay.

### Invites and links

On an instance with [built-in accounts](identity.md#built-in-accounts), a person sets their password through a link. These routes make, list and revoke the links. With built-in accounts off, the three that make a link answer `403 forbidden`.

`POST /invites` creates a user without a password, with the [fields of a user](#users), and the invite link for them. Only an admin credential can invite with `"role": "admin"`. The response carries the link's address this once only:

```json
{
  "user": { "handle": "ana", "role": "member", "invited": true, ... },
  "link": {
    "id": 12, "user": "ana", "purpose": "invite", "created_by": "peter",
    "created_at": "2026-11-21T14:05:00Z", "expires_at": "2026-11-28T14:05:00Z",
    "url": "https://art.example.com/account/invite?token=kzl_..."
  }
}
```

`POST /users/{handle}/links` makes a link for a user who exists. `purpose` is `invite`, to replace an invite that was lost or has lapsed, or `reset`, for a new password. With `"revoke_all": true`, using a reset link also revokes the user's API keys and OAuth grants, and removes their passkeys and recovery codes. Any other `purpose` is `422`, and a disabled user is `403`.

An invite is for a user who has no password yet. For one who has, `"purpose": "invite"` is `422 invalid_argument`, and the message names the reset link.

`POST /setup-link` makes the link that creates the first admin of a fresh instance. Once any user exists it answers `409 setup_done`.

Every response that carries a `url` is sent with `Cache-Control: no-store`. Making a link ends the earlier unused link of the same user and purpose. Setting a password with a link, or changing it on the account page, ends the user's other unused links.

`GET /invites` lists the links that can still be used, of every purpose, newest first, with `id`, `user`, `purpose`, `revoke_all`, `created_by`, `created_at` and `expires_at`, never the address. `DELETE /invites/{id}` ends one; a link that is used, revoked or expired, or an unknown id, is `404`.

### Keys

A key's fields follow these rules:

- `scopes` defaults to `artifacts:read`, `artifacts:write`, `artifacts:share`, `artifacts:review` and `artifacts:delete`.
- Only admin users can hold `admin`, and an admin user's key has admin powers only if it holds `admin`.
- `slugs` restricts the key to artifacts whose slug matches one of up to 20 patterns ([Restricted credentials](#restricted-credentials)). Without it, the key is not restricted. A key with `slugs` cannot hold `admin`.
- `expires_in` is a duration such as `720h` or `90d`. Without it, the key never expires, unless `auth.tokens.max_key_ttl` is set: the key then gets that lifetime, and a longer `expires_in` is `422`.

The response carries the secret, this once only:

```json
{ "key": "kzk_...", "api_key": { "prefix": "abcdefgh", ... } }
```

`POST /users/{handle}/keys/{prefix}/rotate` replaces a key as [`POST /me/keys/{prefix}/rotate`](#rotate-a-key-post-mekeysprefixrotate) does, with the same optional `overlap`. The new key gets the old key's full lifetime, capped at `auth.tokens.max_key_ttl`.

`DELETE /users/{handle}/keys/{prefix}` revokes the key and every key that was issued with it.

### Trusted publishers

A trusted publisher is a repository whose CI jobs get keys for their OIDC tokens ([publishing from CI without a stored key](identity.md#publishing-from-ci-without-a-stored-key)). `POST /publishers` adds one:

```json
{ "issuer": "github", "repository": "acme/site", "handle": "ci", "slugs": ["site-pr-*"], "ttl": "30m" }
```

`issuer` is `github`, `gitlab` or the `https` address of another issuer. `slugs` is required and takes [slug patterns](#restricted-credentials). `scopes` and `ttl` take the defaults and ranges of [adding a trusted publisher](identity.md#adding-a-trusted-publisher).

`ref` and `environment` are optional conditions on the job: a full ref such as `refs/heads/main`, or the start of one ending in `*`, and the name of a deployment environment ([holding jobs to a branch or an environment](identity.md#holding-jobs-to-a-branch-or-an-environment)). Left out, a publisher admits every job of the repository. A second publisher for the same repository at the same issuer with the same conditions is `422 invalid_argument`.

A publisher is returned with its `id`, the fields above, with `ref` and `environment` only when set, `created_by`, `created_at`, and once a job has used it `last_used_at` and `repository_id`, the id the CI gave the repository at that first use. `DELETE /publishers/{id}` removes it; keys its jobs already hold last until they expire.

### Identities

`POST /users/{handle}/identities` links an upstream `(issuer, subject)` to a user before they sign in, or moves one from another user. `POST /users/{handle}/identities/unlink` removes it, and answers `404` for an identity the user does not have.

On `GET /users/{handle}`, each entry of `identities` has `issuer`, `subject`, `email` and `last_login_at`. An identity that an admin linked has no `last_login_at` until the person signs in with it. [Admin-created users](identity.md#admin-created-users) explains when to use them, and [`kazari admin identities`](cli.md#identities) is the command for both.

### Grants

`GET /users/{handle}/grants` lists the user's OAuth grants, one per connection of an MCP client, with `id`, `client_id`, `client`, `user`, `scopes`, `key_prefix`, `created_at` and `expires_at`.

- `id` stays the same across refreshes. It is the number in the `oauth:<id>` credential of the [audit log](#audit-log).
- `created_at` is the last refresh, and `expires_at` is when the grant lapses unless it is refreshed again.
- `key_prefix` is the API key the grant was [approved with](identity.md#approving-with-an-api-key), and is absent for a grant approved after a sign-in alone.

`DELETE /grants/{id}` revokes the grant and every token derived from it.

### Artifacts

`GET /artifacts` lists every artifact regardless of visibility. It takes the user API's [list parameters](#list-artifacts-get-artifacts), plus `owner=<handle>`.

`POST /artifacts/{slug}/transfer` gives an artifact to the user named in `owner`, whose quota its versions then count against. Only admins can transfer. An unknown handle is `422`.

`POST /artifacts/{slug}/hide` unpublishes an artifact in one call, as part of the [abuse response](ops.md#responding-to-abuse).

### Jobs

`POST /jobs/{name}/run` runs the job now and waits for it to finish. It answers `404` for an unknown name, `409 job_running` if the job is already running, and `500` if the run fails, with the error in `last_error`.

A job status has `name`, `every`, `last_run`, `last_error`, `next_run` and `running`.

### Audit log

`GET /audit` returns one page of events, newest first, each with `at`, `actor`, `action`, `slug`, `subject` and `details`. `subject` is the handle of the person whose account the event is about, whoever acted, and is absent on events about no account. For example, this reads what `ana` did to keys and pages since the start of October:

```sh
curl -sS -H "Authorization: Bearer $KAZARI_ADMIN_TOKEN" \
  "https://admin.art.example.com/v1/audit?actor=ana&action=key.&action=artifact.&since=2026-10-01T00:00:00Z"
```

The query takes these parameters:

| Parameter | Values                                                                 | Default    |
| --------- | ---------------------------------------------------------------------- | ---------- |
| `since`   | An RFC 3339 time; events at or after it                                | No filter  |
| `until`   | An RFC 3339 time; events before it                                     | No filter  |
| `slug`    | An exact slug                                                          | No filter  |
| `actor`   | A handle, `admin` or `scheduler`                                       | No filter  |
| `subject` | A handle; events about that person's account, whoever acted            | No filter  |
| `action`  | An exact action, or a prefix ending in a dot such as `artifact.`; repeat for several, up to 32 | No filter |
| `cursor`  | `next_cursor` of the previous page                                     | First page |
| `limit`   | 1 to 1000                                                              | 100        |

The response holds the page and a cursor for the next one:

```json
{ "events": [ { "at": "2026-11-21T14:05:00Z", "actor": "ana", "action": "key.issue", "details": { ... } } ], "next_cursor": "eyJ..." }
```

`next_cursor` is absent on the last page. A malformed `cursor` or time is `422`.

### Page views

`GET /views` and `GET /artifacts/{slug}/views` answer as the [user API's](#page-views) do, for the admin. `GET /views` always covers the whole instance, with `instance_visitors`, and a page's views include its `readers`. For example:

```sh
curl -sS -H "Authorization: Bearer $KAZARI_ADMIN_TOKEN" "https://admin.art.example.com/v1/views?days=7"
```

### Backup

`POST /backup` answers a backup of the instance as an uncompressed tar stream: the database as `kazari.db`, then every blob under `blobs/`. The response has `Content-Type: application/x-tar` and a `Content-Disposition` that names the file `kazari-<base_domain>-<date>.tar`:

```sh
curl -sS -X POST -H "Authorization: Bearer $KAZARI_ADMIN_TOKEN" -o kazari.tar \
  https://admin.art.example.com/v1/backup
```

`certs=true` adds `certmagic/`, the certificate with its private key. It is honoured on the admin socket alone and is `403 forbidden` anywhere else.

A request body lists the blobs the caller already has, as the SHA-256 names of the files under `blobs/`, one a line. The archive then leaves those blobs out and, when the instance no longer has some of them, ends with an entry named `gone` that lists them in the same form. A body that is not such a list is `422 invalid_argument`, and one of more than 4,194,304 names `413 too_large`. This is how [`kazari admin backup --update`](cli.md#backups) brings a directory up to date.

Two refusals come before any byte of the archive: `409 backup_running` while another backup is written, and `507 no_space` when the data directory's `tmp/` cannot hold the copy of the database. A failure after the stream began closes the connection, so a transfer that ends early is not a complete archive.

The stream lasts as long as the client keeps reading. The server closes the connection of a client that reads nothing for a minute.

[`kazari admin backup`](cli.md#backups) calls this route and unpacks the stream; [backing up and restoring](ops.md#backing-up-and-restoring) covers the rest.

### Readiness

`GET /ready` reports whether the running server is set up correctly. It answers `200` whether or not a check failed; `ready` is `false` when one did:

```json
{
  "ready": true,
  "checked_at": "2026-11-21T14:05:00Z",
  "checks": [
    { "check": "config", "status": "ok", "detail": "the configuration is valid" },
    { "check": "certificate", "status": "ok", "detail": "valid until 2027-02-12 (83 days)" }
  ]
}
```

A check's `status` is `ok`, `warn`, `fail` or `skip`, and the `detail` of a `warn` or `fail` ends with what to do next. The server answers from its last run of the checks ([checking readiness](ops.md#checking-readiness)). `fresh=true` runs the checks now, which can take a minute. [Checking readiness](ops.md#checking-readiness) lists the checks.

Once [the update check](ops.md#the-update-check) has got an answer, the response also carries it:

```json
{ "update": { "latest": "0.8.0", "newer": true, "checked_at": "2026-11-21T03:12:00Z" } }
```

`newer` is `true` when `latest` is a later release than the one running. The field is absent on a build without a release version, with `admin.update_check: false`, and until the first check has answered.

Unlike `/health`, this route needs an admin credential.

### Settings

`GET /settings` returns the effective configuration, keyed like the YAML file. Sizes and durations appear as strings, and secrets as `"***"`. `auth.local.enabled` is the value in use, whether or not the configuration sets it.

`GET /settings/sources` says where each value that is not a default was set, keyed by the key's dotted path, such as `{"listen.http": "KAZARI_LISTEN_HTTP in /etc/kazari/kazari.env, over line 7 of /etc/kazari/kazari.yaml"}`. A key at its default is absent.

## Rate limits

Every control-plane host applies token buckets. When a bucket is empty, the host answers `429 rate_limited` with `Retry-After: <seconds>`.

### Per client IP

Before authentication, each client IP can make 120 requests a minute, with a burst of 120. The user API, the `mcp.` host, the admin API's `/v1/` routes and the account pages under `/account/` on the apex each have their own bucket; on the `mcp.` host, the MCP endpoint and the OAuth endpoints share one.

IPv6 clients share one bucket per `/64`. `/health` and `/metrics` are not limited.

### Per credential

Write and delete routes, and the MCP write and delete tools, also draw on a budget per credential. It is [`limits.write_rate_per_minute`](configuration.md#limits), with a burst of the same size. One budget covers a credential on both the user API and MCP.

An MCP tool over the budget fails with `rate_limited: too many writes; retry in <n>s`. The comment routes that write count against the budget too, and so does `list_comments` when it claims.

### On artifact pages

Artifact pages have no limit unless [`serve.requests_per_minute`](configuration.md#limiting-requests-to-pages) sets one. With it, each client IP can make that many requests a minute to artifact hosts, with a burst of the same size, and a request beyond it gets `429` with `Retry-After` and a plain-text body.

### On a page with review on

A page with [review on](#turning-review-on-and-off) takes comments from browsers, which carry no credential. There, each client IP can write 20 times a minute, with a burst of 20, counted over every such page of the instance.

The guests of one share link can also write [`review.guest_comments_per_day`](configuration.md#review) comments a day between them, and the guests without a link the same number on one artifact. An artifact also takes a fixed number of new names a day from them ([limits on comments](review.md#limits-and-settings)). Past any of these the request is `403 comment_limit`.

## Errors

Every error has the same envelope:

```json
{ "error": { "code": "slug_taken", "message": "slug \"demo\" is already taken" } }
```

`upload_offset_mismatch` also carries `current`, the staged size to resume from:

```json
{ "error": { "code": "upload_offset_mismatch", "message": "...", "current": 4194304 } }
```

These are the codes, with their HTTP status and meaning:

| Code                     | Status | Meaning                                                                            |
| ------------------------ | ------ | ---------------------------------------------------------------------------------- |
| `invalid_argument`       | 422    | Malformed or missing body, unknown JSON field, bad query parameter or value        |
| `invalid_argument`       | 415    | Body is neither `application/json` nor `multipart/form-data` (create and update)   |
| `invalid_slug`           | 422    | Slug breaks the [slug rules](#slugs)                                               |
| `invalid_path`           | 422    | File path breaks the [path rules](#file-paths)                                     |
| `invalid_metadata`       | 422    | Bad metadata key, value, pair count or `kazari.*` key                              |
| `too_many_files`         | 422    | More than `limits.max_files` in a version or upload                                |
| `edit_not_found`         | 422    | Edit: an `old_text` matched nowhere; the message names the closest lines           |
| `edit_ambiguous`         | 422    | Edit: an `old_text` matched more than once without `replace_all`                   |
| `upload_digest_mismatch` | 422    | The body sent to an archive URL does not have the declared size and SHA-256        |
| `unauthorized`           | 401    | Missing, invalid, expired or revoked credential                                    |
| `forbidden`              | 403    | Missing scope, a slug outside the credential's restriction, write policy, disabled user, admin role required, or a key asked for more than the key making the request holds |
| `quota_exceeded`         | 403    | The owner's storage quota would be exceeded                                        |
| `too_many_uploads`       | 403    | The caller already has `limits.max_open_uploads` open uploads                      |
| `too_many_keys`          | 403    | The user already holds as many live API keys as a [person may](#issue-a-key-post-mekeys) |
| `comment_limit`          | 403    | A thread, an artifact, a share link or an artifact's guests without a link are at one of the [limits on comments](review.md#limits-and-settings) |
| `not_found`              | 404    | No such artifact, user, key, grant, link, job or route; also a soft-deleted artifact on write routes |
| `version_not_found`      | 404    | No such version                                                                    |
| `file_not_found`         | 404    | No such file in the version                                                        |
| `upload_not_found`       | 404    | Unknown, expired or someone else's upload                                          |
| `share_link_not_found`   | 404    | The artifact has no share link with that prefix                                    |
| `thread_not_found`       | 404    | The artifact has no thread with that number                                        |
| `review_disabled`        | 404    | Comments are turned off on this instance (`review.enabled`)                        |
| `method_not_allowed`     | 405    | Route exists, method does not (`Allow` header lists the methods)                   |
| `slug_taken`             | 409    | Slug exists (including a purged slug still in its tombstone period). The message says when the slug is in the bin, and the day a purged one is free again |
| `upload_offset_mismatch` | 409    | Chunk offset does not match the staged size                                        |
| `anchor_mismatch`        | 409    | Edit: an anchor's line changed since it was read, or is past the end of the file. Comments: the file's text does not hold the quote |
| `thread_claimed`         | 409    | Another credential holds a claim on the thread; the message says whose and until when |
| `published_not_latest`   | 409    | The latest version is staged or rolled back from; send `base_version` or `stage` ([after a rollback](#after-a-rollback)) |
| `key_rotated`            | 409    | The key was [rotated](#rotate-a-key-post-mekeysprefixrotate) already and is in its overlap; rotate the key that replaced it, created at its `rotated_at` |
| `handle_taken`           | 409    | Admin API: handle exists                                                           |
| `email_taken`            | 409    | Admin API: another user has the email                                              |
| `job_running`            | 409    | Admin API: the job is already running                                              |
| `backup_running`         | 409    | Admin API: another backup is being written                                         |
| `last_admin`             | 409    | Admin API: the change would disable or demote the last active admin                |
| `setup_done`             | 409    | Admin API: the instance already has users, so no setup link is made                |
| `gone`                   | 410    | The artifact has been purged                                                       |
| `fetch_failed`           | 502    | A URL named by `url` or `source_url` could not be fetched; the message says why    |
| `version_conflict`       | 412    | `expected_version` / `If-Match` is not the latest version. Without either, other versions kept landing while the request was built; send it again |
| `too_large`              | 413    | A file, imported page, version, chunk, upload, manifest or request body is over its limit |
| `rate_limited`           | 429    | Too many requests; see `Retry-After` and [Rate limits](#rate-limits)               |
| `internal`               | 500    | Server fault; details are logged, never returned                                   |
| `busy`                   | 503    | Too many passwords are being checked at once; retry after `Retry-After`            |
| `no_space`               | 507    | Admin API: too little free space for a backup's copy of the database               |
