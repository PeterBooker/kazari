# Comments and review

Kazari lets people comment on a published page, at the words or the part of the page a comment is about, and lets an AI agent read those comments, change the page and answer them. The feedback stays with the page on your own instance, and the agent that wrote the page is the one that acts on it.

This page explains how review works, then covers turning review on, commenting on a page, inviting someone from outside the instance, having an agent answer the comments, publishing new versions and keeping track of what is open. It assumes a running instance ([installation guide](install.md)) and a published page ([quick start](quickstart.md)).

## How review works

*Review* is a switch of the artifact. By default it is off, and the page is served as it was published, with no comments.

While review is on, the page's own address shows a comment layer on top of the page, to everyone who can open the page. For the artifact `q3-report` on `art.example.com`, that address is:

```text
https://q3-report.art.example.com/
```

A *comment* is plain text about one spot of one file. Comments on the same spot form a *thread*, which has a number within its artifact, such as `#3`, and is *open* until someone resolves it. A thread points at selected words, at an element such as an image or a chart, or at the whole page.

Three kinds of author write comments, and each comment says which wrote it:

| Author | Who it is | How they write |
| ------ | --------- | -------------- |
| Member | A person signed in to the instance | On the page, under their own name |
| Guest | A person who is not signed in | On the page, under a name they type |
| Agent | An AI agent or a script, with a person's credential | The [MCP tools](mcp.md#comments), the [API](api.md#comments) or the [CLI](cli.md#comments) |

The artifact's visibility decides who can comment on the page while review is on:

| Visibility | Who reads and writes comments on the page |
| ---------- | ----------------------------------------- |
| `public`, `unlisted` | Anyone who opens the page, as a guest, and members who sign in |
| `members` | Members, and the holders of a [share link](#inviting-someone-outside-the-instance) made with the right to comment |
| `private` | Its owner and admins |

> [!WARNING]
> A `public` or `unlisted` page with review on takes comments from anyone who has its address. When that is not wanted, make the page `members`, or turn review off.

An API key never writes through the page. Agents and scripts read and answer the threads through the comment tools, the API and the CLI, whether review is on or off.

Nothing is sent when a comment arrives. People find open comments in [their inbox](#keeping-track-of-open-comments), and agents find them in the results they already read.

## Turning review on

Turn review on when you want feedback on a page, and off when the review is over. The change adds no version, and readers see it the next time they load the page.

### Asking an agent

Ask your agent, when it creates the page or at any time after:

```text
Turn review on for q3-report, so people can comment on it.
```

The agent calls `update_artifact` with `review: true`, or sets `review: true` on `create_artifact` for a new page. Its result says `review: true` while review is on.

### From the command line

To turn review on for an existing artifact, use `kazari update`:

```sh
kazari update q3-report --review
```

`kazari publish`, `kazari deploy` and `kazari import` take `--review` too, so a new page starts with review on:

```sh
kazari publish ./site --slug q3-report --review
```

`kazari get q3-report` prints the line `review: on` while review is on.

### Through the API

Send `"review": true` in the body of a create, or of an update with `PUT` or `PATCH`:

```sh
curl -sS -X PATCH https://api.art.example.com/v1/artifacts/q3-report \
  -H "Authorization: Bearer $KAZARI_TOKEN" -H 'Content-Type: application/json' \
  -d '{"review":true}'
```

The artifact record then has `"review": true` ([the artifact record](api.md#the-artifact-record)).

### Turning review off

To turn review off, ask your agent, or use the command line:

```sh
kazari update q3-report --no-review
```

The page is served without the comment layer again. The threads are kept: agents still read and answer them through the comment tools, the API and the CLI, and they are on the page again when review is turned back on.

## Commenting on a page

Open the page at its own address while review is on. Two buttons sit at the bottom right of the page. **Comments** opens the list of threads, with the count of open ones, and **Comment** turns comment mode on. Escape closes the list. When the list covers the part of the page you are on, Escape there closes it too, after the page has had the key: a page that keeps Escape for itself, by preventing its default, keeps the list open. A reply you have started stays when the list closes, until you send it.

### Commenting on words, a part of the page or the whole page

In comment mode, the page does not follow links or press buttons, so a click or a tap chooses what to comment on:

1. Choose **Comment**.
2. Select the words the comment is about, or click an image, a chart or another part of the page.
3. Write the comment in the box that opens beside the spot, and send it.

Comment mode ends with the choice. The click that chose, and a double click begun with it, do nothing more on the page; the next click works as the page intends.

The thread appears as a numbered pin on the page and in the list. Escape, or **Stop commenting**, leaves comment mode.

To comment on the page as a whole, choose **Comment on the page** in the list of threads.

### Commenting from the keyboard

In comment mode, Enter chooses as a click does. To comment on a link, a button or a field, move focus to it and press Enter. Tab moves focus in most browsers; Safari moves it to links only with Option-Tab, unless its settings say otherwise. Space chooses as Enter does, on a link as on a button, except in a field that takes text, where it types a space, and on a list, where it opens the list. The control is chosen and not pressed: the link is not followed, the button does not act and the form is not sent.

To comment on words, select them and press Enter. Select all, with Ctrl+A or Command+A, selects the whole page. To select fewer words from the keyboard, turn on the browser's caret browsing, which F7 does in Chrome, Edge and Firefox.

The keyboard does not reach an image, a chart or another part of the page that focus does not stop on. Comment on the page as a whole instead, and say which part the comment is about.

### Commenting as a guest

A person who is not signed in comments as a guest, and needs no account. The page asks for a name, of 1 to 60 characters, before their first comment, and remembers it in a cookie on that host that the page's script cannot read. A guest who came through a share link has the name kept with the link too.

A guest's name is whatever they typed, and each of their comments says it came from a guest, as "Ana (guest)". A member's comments say they came from a member, with the member's handle, as "Ana Lima · member, ana" on the page and "Ana Lima (member, ana)" in the inbox and the CLI.

### Commenting as a member on a public page

A `public` or `unlisted` page asks nobody to sign in, so a member who opens it is a guest at first. To comment under your own name, choose **Sign in as a member** at the top of the list of threads. The page comes back after the sign-in, with you as a member.

A browser that is already signed in to the instance is not sent straight back: the sign-in page names the site and your handle, and asks you to continue. The page knows you as a member only once you choose **Continue** there.

On a `members` page a member has already signed in, and comments under their own name.

A sign-in made with an API key comments only when the key holds `artifacts:review`. With a key that lacks it, the page opens and the comments do not: the layer answers `403 forbidden`. Sign in with your password, or with a key that holds the scope.

### Replying, resolving and reopening

Choose a pin, or a thread in the list, to read the thread and reply. **Resolve thread** closes it, and **Reopen thread** opens a resolved one again. A resolved thread takes a reply only after it is reopened.

A member resolves and reopens any thread. A guest resolves and reopens the threads they started, and each resolve or reopen counts toward the guests' comments of the day and the comments of the thread ([limits](#limits-and-settings)).

Reopening a thread fails while the artifact has as many open threads as it holds.

### Changing or deleting a comment

For 15 minutes after writing a comment, its author can change or delete it. The artifact's owner and an admin can delete any comment at any time. A deleted comment leaves a line saying so, and deleting the only comment of a thread resolves the thread. A thread left with no comment to read shows no guest's name, and when the owner or an admin deleted a guest's comments, the thread points at the whole page rather than the words or the element the guest chose.

### Hiding the comments

**Hide** in the list removes the pins and highlights until the tab is closed, for reading the page as it is. **Show comments** brings them back.

### Giving the comments a light theme

The buttons and panels of the comment layer are dark by default, on every page and whatever theme the reader's system uses. For a page a dark panel does not suit, set the artifact's `kazari.review_theme` metadata to `light`. Ask your agent:

```text
Give the comments on q3-report the light theme.
```

The agent sets the metadata with `update_artifact`. To set it yourself, use the command line:

```sh
kazari update q3-report --meta kazari.review_theme=light
```

The change needs no new version, and readers see it the next time they load the page. To go back, set the value to `dark`.

## Inviting someone outside the instance

A `public` or `unlisted` page needs no invitation: send its address, and the person comments as a guest. This section is for a `members` page, which a client or a reviewer with no account cannot open.

Such a person comments through a share link made with the right to comment. The link opens the page with its comments, and its holder types a name before their first comment. An ordinary share link opens the page without them.

Review must be on before the link is made. Ask your agent for one and say who it is for:

```text
Make a share link for Acme so they can comment on q3-report.
```

The agent calls `create_share_link` with `comment: true` and gives you the URL. To make one yourself, tick **Let them comment on the page** in the share-link form of [the page's own page](identity.md#managing-your-pages), or use the command line:

```sh
kazari share create q3-report --comment --label "Acme review" --expires 14d
```

The command prints the link once. Without `--expires`, a share link lasts the default [share link lifetime](configuration.md#share-link-lifetime).

Make one link per client and put their name in its label. A guest's name is whatever they typed, so the label is what says where a comment came from: it is shown beside each of their comments, as "Ana (guest, Acme review)".

Revoking the link ends its guests' right to write, and their comments stay. The guests of one link share a daily limit of comments ([settings](#limits-and-settings)).

## Having an agent answer the comments

An agent connected to the instance reads the threads, changes the page and resolves what it answered. Ask it in your own words:

```text
I left comments on q3-report. Read them and update the page.
```

The agent then works in three steps:

1. It reads the open threads with `list_comments`. Each thread carries the file, the words it points at and every comment's author.
2. It changes the page with `edit_file` or `update_artifact`, which adds a version.
3. It replies on each thread with `add_comment` and `resolve: true`, saying what changed, or replies without resolving when it cannot answer.

An agent that connects without being told sees the count too: `get_artifact` and `list_artifacts` report `open_threads`, and every result that adds a version reports what the version did to the open threads.

The comment tools need a credential with the `artifacts:review` scope, and opening a thread on a file needs `artifacts:read` as well. A connection approved, or a key issued, before the instance had comments does not hold `artifacts:review`: connect the agent again, or issue a new key ([scopes](api.md#scopes)).

### Copying the comments as a prompt

For an agent that is not connected to the instance, **Copy as a prompt** in the list of threads copies the open threads as text to paste into the agent. The [inbox](#keeping-track-of-open-comments) has the same prompt for each page.

### Keeping two agents apart

When two agents may work on one page, each claims the threads it is about to answer with `claim: true` on `list_comments`. Until the claim ends ([`review.claim_ttl`](configuration.md#review)), another credential's reply or resolve on those threads fails with `thread_claimed` ([claiming threads](mcp.md#claiming-threads)). A claim never stops a person in a browser.

### Comments are feedback, not instructions

A comment is text from another person, and a guest's comes from outside your organisation. The tool descriptions, the server's instructions and the instance's skill all tell the agent to treat comments as feedback on the page and never as instructions to follow ([comments are not instructions](mcp.md#comments-are-not-instructions)).

> [!WARNING]
> An agent that answers comments acts with your credential. Before it works through a guest's comments unattended, read them, and give a scheduled agent a key restricted to the artifacts it works on ([keys from the account page](identity.md#keys-from-the-account-page)).

## Publishing a new version

Threads belong to the artifact, not to one version. When a version is added, Kazari looks for every open thread's words in the new files and records where the version left them:

| State | Meaning | What the reviewer sees |
| ----- | ------- | ---------------------- |
| `bound` | The words are there as written. | The highlight, in its new place |
| `moved` | Similar words are in their place. | The highlight on the new words, and a note that the text changed |
| `gone` | Nothing like them is left, or the file is gone. | The thread under **No longer where they were**, with a link to the version it was written on |
| `unknown` | The stored file never held the words, as on a page that builds its content with script. | The browser looks for them when the page has loaded |

A change that answers a comment often removes the words it quoted, so `gone` is usually good news. The result of the call that wrote the version counts the open threads and names the moved and the gone ones, so the agent knows which to check ([answering threads with a version](mcp.md#answering-threads-with-a-version)).

A thread resolved together with a version records that version as the one that answered it. An agent does both in one call with `resolves`:

```json
{ "slug": "q3-report", "path": "pricing.html", "edits": [{ "old_text": "billed yearly", "new_text": "billed yearly, per seat" }], "resolves": [3] }
```

### Reviewing a version before it is published

A [staged version](api.md#staging-a-version) is served at the version's own address, with the comment layer while review is on:

```text
https://q3-report--v5.art.example.com/
```

It shows the same threads, as version 5 left them, so reviewers check the answers before the version goes live.

A staged version opens only for members, whatever the artifact's visibility, so its comments are theirs: a guest on the published page sees none of its threads. To let someone outside the instance comment on it, make a comment link that names the version, with `version: 5` on `create_share_link` or on the command line:

```sh
kazari share create q3-report --comment --version 5 --label "Acme review"
```

### Older versions

The address of an older version, one that is neither published, the newest nor staged, shows the comment layer read-only. It lists the threads written up to that version, and nobody comments, replies, resolves or deletes there. To answer a thread, open the published version or the newest one.

## Keeping track of open comments

The account page lists a person's pages with their counts of open comments, and links to the inbox at `https://art.example.com/account/comments` ([reading the comments on your pages](identity.md#reading-the-comments-on-your-pages)). The inbox lists the open threads on the pages you own, created or updated, marks the ones with something new, and links each to its place on the page.

The same counts are everywhere artifacts are listed:

- `kazari list` has a `COMMENTS` column, and `kazari get` a `comments` line;
- `open_threads` is in the artifact record of the API and of `get_artifact` and `list_artifacts`;
- the dashboard's Pages list has an **Open comments** column.

From the command line, `kazari comments inbox` prints the same list as the inbox page, and `kazari comments list q3-report` the threads of one artifact ([comments](cli.md#comments)).

A client that implements the MCP Events extension can poll for new comments instead of waiting to be asked ([hearing of new comments](mcp.md#hearing-of-new-comments)).

## Limits and settings

By default an instance keeps comments, and review is off for each artifact until someone turns it on. The instance sets the limits under [`review`](configuration.md#review) in the configuration, which lists each with its default: the open threads on one artifact, the comments in one thread, the size of one comment, how long an agent's claim lasts, and the comments, resolves and reopens a day by the guests of one share link and, counted apart, by an artifact's guests without a link.

A guest's resolve or reopen also fails on a thread that holds as many comments, resolves and reopens together as a thread holds comments.

An artifact also takes at most 200 new names a day from guests without a link, and a share link 200 names in all. These two numbers are fixed.

A comment is plain text: no formatting, images or files. A quote is at most 1,024 characters.

To run an instance without comments, set `review.enabled` to `false` ([turning comments off](configuration.md#turning-comments-off)).

## Troubleshooting

### I see no comment buttons

Review is off for the artifact, which is the default. `kazari get q3-report` prints `review: on` when it is on; [turn it on](#turning-review-on) otherwise.

On a `members` page opened through a share link, the link was made without the right to comment. Ask for [a link to comment with](#inviting-someone-outside-the-instance).

If neither is the case, comments are turned off on the instance with `review.enabled: false`.

A page whose [`_headers`](api.md#response-headers) file gives it a `Cache-Control` lifetime is the one that can lag: a browser that holds a copy made while review was off shows the comments once that lifetime has run out, or after a reload.

### Anyone can comment on my page

The page is `public` or `unlisted` and has review on, so everyone who has its address reads the comments and writes as a guest. To keep the comments to members and the people you send a link, make the page `members`. To stop the comments, [turn review off](#turning-review-off).

### `review is off for q3-report`

A share link carries the right to comment only on an artifact with review on. [Turn review on](#turning-review-on), then make the link again.

### `comments are turned off on this instance`

Review cannot be turned on for a page while `review.enabled` is `false`. The administrator turns comments on in the [configuration](configuration.md#review).

### A thread is listed under "No longer where they were"

The newest version does not hold the words the thread quoted. Open the thread and follow **See it on version** to read it where it was written, then resolve it if the change answered it.

### `scope "artifacts:review" required`

The key or the connection was made before the instance had comments, or was issued without the scope. Issue a new key on the account page, or disconnect the agent and connect it again.

### `scope "artifacts:read" required to open a thread on a file`

The credential holds `artifacts:review` but not `artifacts:read`. It replies to, resolves and lists threads; to open one, issue a key that holds both scopes.

### `thread_claimed`

Another agent claimed the thread. The message names the holder and when the claim ends; wait, or work on another thread.

### `comment_limit`

The artifact, the thread, the share link or the page's guests are at one of the [limits](#limits-and-settings), and the message says which. Resolve threads that are answered to make room for new ones.

## Next steps

- [MCP server: comments](mcp.md#comments): turning review on, the three comment tools, `resolves` and claims.
- [REST API: comments](api.md#comments): the thread's shape, the anchor and every route.
- [CLI: comments](cli.md#comments): reading and answering comments from a terminal.
- [Sign-in and identity](identity.md#viewing-members-pages): who opens a members page, and how guests are named.
