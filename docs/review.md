# Comments and review

Kazari lets people comment on a published page, at the words or the part of the page a comment is about, and lets an AI agent read those comments, change the page and answer them. The feedback stays with the page on your own instance, and the agent that wrote the page is the one that acts on it.

This page explains how review works, then covers commenting on a page, inviting someone from outside the instance, having an agent answer the comments, publishing new versions and keeping track of what is open. It assumes a running instance ([installation guide](install.md)) and a published page ([quick start](quickstart.md)).

## How review works

Every artifact has a *review address* beside its ordinary one. For the artifact `q3-report` on `art.example.com`, the two are:

```text
https://q3-report.art.example.com/            the page
https://q3-report--review.art.example.com/    the page with comments
```

The review address serves the same files, with a comment layer on top. The ordinary address never shows comments, so a page open to the public stays as it was published.

A *comment* is plain text about one spot of one file. Comments on the same spot form a *thread*, which has a number within its artifact, such as `#3`, and is *open* until someone resolves it. A thread points at selected words, at an element such as an image or a chart, or at the whole page.

Three kinds of author write comments, and each comment says which wrote it:

| Author | Who it is | How they get in |
| ------ | --------- | --------------- |
| Member | A person signed in to the instance | The same [sign-in](identity.md) as a members-only page |
| Guest | A person outside the instance | A [share link](#inviting-someone-outside-the-instance) made with the right to comment, and a name they type |
| Agent | An AI agent or a script, with a person's credential | The [MCP tools](mcp.md#comments), the [API](api.md#comments) or the [CLI](cli.md#comments) |

The review address is never public, whatever the artifact's visibility: it opens for members and for the holders of a comment link, and never for an API key.

Nothing is sent when a comment arrives. People find open comments in [their inbox](#keeping-track-of-open-comments), and agents find them in the results they already read.

## Commenting on a page

Open the page's review address. An agent reports it as `review_url` when it publishes, and `kazari get q3-report` prints it on the `review` line.

Two buttons sit at the bottom right of the page. **Comments** opens the list of threads, with the count of open ones, and **Comment** turns comment mode on.

### Commenting on words, a part of the page or the whole page

In comment mode, the page does not follow links or press buttons, so a click chooses what to comment on:

1. Choose **Comment**.
2. Select the words the comment is about, or click an image, a chart or another part of the page.
3. Write the comment in the box that opens beside the spot, and send it.

The thread appears as a numbered pin on the page and in the list. Escape, or **Stop commenting**, leaves comment mode.

To comment on the page as a whole, choose **Comment on the page** in the list of threads.

### Replying, resolving and reopening

Choose a pin, or a thread in the list, to read the thread and reply. **Resolve thread** closes it, and **Reopen thread** opens a resolved one again. A resolved thread takes a reply only after it is reopened.

A member resolves and reopens any thread. A guest resolves and reopens the threads they started.

### Changing or deleting a comment

For 15 minutes after writing a comment, its author can change or delete it. The artifact's owner and an admin can delete any comment at any time. A deleted comment leaves a line saying so, and deleting the only comment of a thread resolves the thread.

### Hiding the comments

**Hide** in the list removes the pins and highlights until the tab is closed, for reading the page as it is. **Show comments** brings them back.

## Inviting someone outside the instance

A client or a reviewer with no account comments through a share link made with the right to comment. The link opens the review address, and its holder types a name before their first comment.

Ask your agent for one and say who it is for:

```text
Make a share link for Acme so they can comment on q3-report.
```

The agent calls `create_share_link` with `comment: true` and gives you the URL. To make one yourself, tick **Let them comment on the page** in the share-link form of [the page's own page](identity.md#managing-your-pages), which a members-only page has, or use the command line:

```sh
kazari share create q3-report --comment --label "Acme review" --expires 14d
```

The command prints the link once. By default a share link lasts 7 days.

Make one link per client and put their name in its label. A guest's name is whatever they typed, so the label is what says where a comment came from: it is shown beside each of their comments, as "Ana (guest, Acme review)".

Revoking the link ends its guests' right to write, and their comments stay. The guests of one link share a limit of 200 comments a day ([settings](#limits-and-settings)).

> [!NOTE]
> A comment link works on a page of any visibility, because the review address always needs one. An ordinary share link opens a `members` page for reading and gives no right to comment.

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

The comment tools need a credential with the `artifacts:review` scope. A connection approved, or a key issued, before the instance had comments does not hold it: connect the agent again, or issue a new key ([scopes](api.md#scopes)).

### Copying the comments as a prompt

For an agent that is not connected to the instance, **Copy as a prompt** in the list of threads copies the open threads as text to paste into the agent. The [inbox](#keeping-track-of-open-comments) has the same prompt for each page.

### Keeping two agents apart

When two agents may work on one page, each claims the threads it is about to answer with `claim: true` on `list_comments`. Until the claim ends, after 30 minutes by default, another credential's reply or resolve on those threads fails with `thread_claimed` ([claiming threads](mcp.md#claiming-threads)). A claim never stops a person in a browser.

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

A [staged version](api.md#staging-a-version) has a review address of its own, with the version in the name:

```text
https://q3-report--v5--review.art.example.com/
```

It shows the same threads, as version 5 left them, so reviewers check the answers before the version goes live. A comment link made with `version: 5`, or `kazari share create --comment --version 5`, opens that address.

## Keeping track of open comments

The account page lists a person's pages with their counts of open comments, and links to the inbox at `https://art.example.com/account/comments` ([reading the comments on your pages](identity.md#reading-the-comments-on-your-pages)). The inbox lists the open threads on the pages you own, created or updated, marks the ones with something new, and links each to its place on the review address.

The same counts are everywhere artifacts are listed:

- `kazari list` has a `COMMENTS` column, and `kazari get` a `comments` line;
- `open_threads` is in the artifact record of the API and of `get_artifact` and `list_artifacts`;
- the dashboard's Pages list has an **Open comments** column.

From the command line, `kazari comments inbox` prints the same list as the inbox page, and `kazari comments list q3-report` the threads of one artifact ([comments](cli.md#comments)).

A client that implements the MCP Events extension can poll for new comments instead of waiting to be asked ([hearing of new comments](mcp.md#hearing-of-new-comments)).

## Limits and settings

Comments are on by default. The limits are settings of the instance, under `review` in the configuration ([reference](configuration.md#review)):

| Limit | Default |
| ----- | ------- |
| Open threads on one artifact | 500 |
| Comments in one thread | 100 |
| Size of one comment | 4 KiB |
| Comments a day by the guests of one share link | 200 |
| How long an agent's claim lasts | 30 minutes |

A comment is plain text: no formatting, images or files. A quote is at most 1,024 characters.

To run an instance without comments, set `review.enabled` to `false`. The review addresses then answer `404`, the comment tools and routes are gone, and the threads already stored are kept for when review is turned back on ([turning comments off](configuration.md#turning-comments-off)).

## Troubleshooting

### The review address asks me to sign in

The review address is never public. Sign in as a member, or open it through a share link made with the right to comment. An ordinary share link opens the page's own address only.

### The review address answers `404`

Comments are turned off on the instance, or the slug is too long to have a review address: `<slug>--review` must fit in 63 characters. Such an artifact has no `review_url` in its record.

### A thread is listed under "No longer where they were"

The newest version does not hold the words the thread quoted. Open the thread and follow **See it on version** to read it where it was written, then resolve it if the change answered it.

### `scope "artifacts:review" required`

The key or the connection was made before the instance had comments, or was issued without the scope. Issue a new key on the account page, or disconnect the agent and connect it again.

### `thread_claimed`

Another agent claimed the thread. The message names the holder and when the claim ends; wait, or work on another thread.

### `comment_limit`

The artifact, the thread or the share link is at one of the [limits](#limits-and-settings), and the message says which. Resolve threads that are answered to make room for new ones.

## Next steps

- [MCP server: comments](mcp.md#comments): the three comment tools, `resolves` and claims.
- [REST API: comments](api.md#comments): the thread's shape, the anchor and every route.
- [CLI: comments](cli.md#comments): reading and answering comments from a terminal.
- [Sign-in and identity](identity.md#viewing-members-pages): who gets through the review address, and how guests are named.
