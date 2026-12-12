---
title: Publish with an agent
description: Connect any AI agent, in the cloud or self-hosted, to Kazari; ask for pages, change and roll them back, share them safely and tidy them away.
aliases: [/docs/publish-with-claude/]
---

# Publish with an agent

Ask your AI agent for a prototype, a report, a dashboard or a small site, and Kazari gives it an address on your organisation's domain. You do not need a repository, a build step or a hosting account. This guide is for anyone who works with an agent, whether you write code or not.

It covers connecting your agent, asking for pages, sharing them and retiring them. You need a Kazari instance: your administrator will give you its address, which looks like `art.example.com` in the examples below. If you are the administrator, start with [the installation guide](install.md).

## Connecting your agent

Kazari is an MCP server at your instance's `mcp.` address, such as `https://mcp.art.example.com/`. Any agent that can use a remote MCP server over Streamable HTTP can connect, whether it runs in the cloud or on your own machine. It either signs you in through OAuth or sends an API key as an `Authorization: Bearer kzk_...` header.

### Cloud agents

Agents that run in a web or desktop app add Kazari as a custom connector, which some apps call a remote MCP server. A cloud agent reaches Kazari from the internet, so your instance needs a public `https` address.

To connect one:

1. In your agent's settings, add a custom connector with the address `https://mcp.art.example.com/` and connect. Your account page, `https://art.example.com/account/`, shows this address with a copy button and the steps for each Claude app.
2. The app sends you to sign in. If your organisation has set up single sign-on, use your work account. Otherwise sign in with your Kazari handle or email and your password, which you chose through the invite link your administrator sent you.
3. Kazari shows a consent page naming the app, your account and what it may do. Approve it once.

In claude.ai, for example, custom connectors are under **Settings → Connectors**. On Team and Enterprise plans, an owner may need to add the connector for the organisation before members can connect it.

### Self-hosted agents

Agents that run on your own machine or servers, such as command-line coding agents, take the server in their configuration. Many take a JSON entry like this one, and your agent's documentation says where it goes:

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

To sign in through OAuth instead of sending a key, leave out `headers`, if your agent supports it. Claude Code, for example, adds the server with one command; then type `/mcp` in Claude Code to sign in through your browser:

```sh
claude mcp add --transport http kazari https://mcp.art.example.com/
```

### Agents that run on a schedule

An agent that publishes on its own, such as a weekly report that nobody watches, should hold a credential that can do only that job. Make one under **Make a key** on your account page: tick only what the key may do, and give the page addresses it may touch, such as `weekly-*`. From the command line, if you already hold a key, the same is:

```sh
kazari keys issue --label weekly-report --scopes artifacts:read,artifacts:write --slugs 'weekly-*' --expires 90d
```

An agent with this key publishes and edits pages whose address starts with `weekly-`, and can touch nothing else. Give the key to a self-hosted agent as above. For a cloud agent, paste it on Kazari's consent page when you connect; after signing in with a work account, follow **Approve with an API key instead** there first.

[Scheduled and unattended agents](mcp.md#scheduled-and-unattended-agents) covers both ways, renewing the key and cutting an agent off.

### Installing the skill

Your instance also serves a skill: a guide for agents with its conventions, limits and recipes. Agents that load skills over MCP find it on their own, and others can call the `get_guide` tool.

To install it for all your projects in Claude Code, download it with your API key:

```sh
mkdir -p ~/.claude/skills/kazari
curl -fsSL -H "Authorization: Bearer kzk_..." https://api.art.example.com/v1/skill \
  -o ~/.claude/skills/kazari/SKILL.md
```

The [CLI's `kazari skill` command](cli.md#skill) prints the same file.

## Asking for a page

Say what you want and that it should go on Kazari. Naming a slug is optional, but the slug decides the address and cannot be changed later.

Some requests, and what the agent does with each:

| You say | What the agent does |
| ------- | ------------------- |
| "Build a clickable prototype of a three-step signup flow and publish it to Kazari as `signup-flow`." | Writes the page and calls `create_artifact`. |
| "Turn this CSV into a dashboard with a chart per region and publish it." | Builds the page with the data in it, picks a slug, publishes. |
| "Make the buttons larger on `signup-flow`. Keep everything else." | Reads the page and calls `edit_file` with only the changed lines: a new version. |
| "Add a pricing page to `signup-flow`." | Calls `update_artifact` with the new file; every other file carries over. |
| "Copy www.example.com, put a full-width photo and a donation form at the top, and publish it as `fundraiser`." | Calls `import_page`, which fetches the page with its styles, fonts and images, then `edit_file` to add the hero, and tells you what it could not copy. |
| "Put the photo at https://www.example.com/team.jpg on `fundraiser`." | Names the photo's address in `update_artifact`; the server downloads it. |
| "What versions of `signup-flow` are there?" | Calls `get_artifact` and lists them with their addresses. |
| "Make the headline bigger on `signup-flow`, but let me see it before anyone else does." | Calls `edit_file` with `stage: true` and gives you the staged version's address, which only signed-in members can open. |
| "Publish the staged version of `signup-flow`." | Calls `publish_version` with its number, and the change goes live. |
| "Roll `signup-flow` back to version 2." | Calls `publish_version`. Version 3 is kept. |
| "Keep only the last 20 versions of `signup-flow`." | Sets the metadata `kazari.keep_versions` to `20`, and the server deletes the older versions ([versions](#versions-and-addresses)). |
| "Make `signup-flow` unlisted." | Calls `set_visibility`. |
| "Make `signup-flow` members-only and give me a link for the client that lasts two weeks." | Calls `set_visibility` with `members`, then `create_share_link` with `expires_in: 14d`, and gives you the link. |
| "Stop the client's link to `signup-flow`." | Calls `list_share_links`, then `revoke_share_link`. |
| "We're done with `signup-flow`. Retire it in a week." | Calls `mark_stale` with a seven-day grace period. |

The agent replies with the address, for example `Published https://signup-flow.art.example.com/ (version 1)`. Apps that support MCP Apps also show a card with links to the page and the version.

When the page will not render as written, the result carries warnings, such as a missing `index.html`, an image the page links to that is not there, or a stylesheet from a blocked address. The agent fixes them in a new version.

## What works in a page

Kazari serves static files: HTML, CSS, JavaScript, images, fonts and data files. Your agent learns these rules from the tool descriptions, but they help when you ask for something ambitious:

- **One `index.html` is enough.** It is served at the root address. Extra files such as styles, scripts, images and JSON data are fine. Link between them with relative paths, `about.html` rather than `/about.html`, so the links also work on version addresses.
- **Libraries from the common CDNs work.** By default, scripts, styles and fonts can load from the common CDNs that the instance's [default policy](configuration.md#the-default-csp) lists, and images from other sites too. The browser blocks other sources, including embedded frames such as YouTube or maps, and the agent is told so in the result when a page uses one. To allow one, ask your agent to add it with the page's `kazari.csp` metadata, or to ship the file with the page.
- **Data travels with the page.** A page can `fetch` its own files, such as `data.json`, but not other websites or APIs. Put the data in the page or next to it.
- **No server-side code.** There is nowhere to run PHP, an API route or a database, and forms cannot save anything on the server. For a prototype, fake the behaviour in JavaScript.
- **Payments go through a provider.** A donation or payment form links or posts to a checkout the provider hosts, such as a Stripe Payment Link or a PayPal Donate button, which needs no script. A provider's own script or embedded checkout needs its addresses allowed in the page's policy; ask your agent, or your administrator if the instance keeps one policy for every page.
- **A page can start from an existing site.** Ask for a copy of a page and the agent imports it: the markup, styles, fonts and images come along, scripts and trackers do not, so the copy is a static page on your domain. Links in the copy still point at the original site. A site that draws its pages with JavaScript imports as an empty shell, and a page behind a login cannot be fetched; save such a page from your browser and ask the agent to publish the files. Copy only pages you have the right to reuse.
- **Each page is its own site.** `localStorage` and cookies are private to the page, so a prototype can remember state without seeing anyone else's.
- **Pages have clean addresses.** A page named `about.html` also answers at `/about`, and a `404.html` answers the paths that have no page ([addresses of files](api.md#addresses-of-files)).
- **Markdown files open as pages.** A file such as `notes.md` opens in a browser as a readable page in your instance's look, with its tables and task lists, while scripts still get the Markdown itself. An `index.md` answers the main address when there is no `index.html` ([Markdown files](api.md#markdown-files)).
- **Embedding in another site is off unless allowed.** A page does not open in a frame on another site. Where your administrator has turned embedding on, ask your agent to name the sites that may embed the page; it sets the metadata `kazari.frame_ancestors`. A `members` page cannot be embedded ([per-page embedding](configuration.md#per-artifact-embedding)).
- **Single-page apps need one setting.** An app that routes in the browser needs every path to serve `index.html`: ask your agent to set the metadata `kazari.spa` to `true`.
- **Old addresses can redirect.** When a page of a site moves, ask your agent to add a redirect from the old address: it writes the rule into a `_redirects` file ([redirect rules](api.md#redirect-rules)).
- **Large pages work.** A large file or site goes up in chunks, or as one archive when the agent has a shell. The instance's [limits](configuration.md#limits) say how large a version and a file can be.

The tool descriptions your agent sees state your instance's real limits and allowed sources.

## Versions and addresses

Every publish creates a new version, and old versions are never changed. Each new version deletes the oldest ones past the number the operator sets with [`lifecycle.keep_versions`](configuration.md#lifecycle), and a page's `kazari.keep_versions` metadata overrides it. Each page has two kinds of address:

- `https://signup-flow.art.example.com/` shows the **published** version, usually the newest.
- `https://signup-flow--v2.art.example.com/` shows **version 2**, until it is pruned.

Share the main address with people who should see the latest work. Put a version address in feedback, sign-off or a ticket when it matters exactly what someone looked at, and raise the page's `kazari.keep_versions` if that version must outlive many more publishes.

To review a change before it goes live, ask your agent to stage it. A staged version is added without being published: the main address keeps showing the published version, and the staged one opens at its version address only for people who sign in to the instance, and for a share link the agent makes for that version. Ask the agent to publish it when it is ready.

To roll back, ask your agent to publish an earlier version. While an earlier version is published, or a version is staged, a change has to say which version it builds on, so it does not quietly publish the newest version's content: the agent asks you whether to fix the published version or carry on from the newest.

## Sharing safely

A page's visibility decides who can find and open it, and your agent can change it. There are four settings:

- **Public** pages appear in the listings that other Kazari users see.
- **Unlisted** pages are left out of other people's listings, but are still open to anyone with the link.
- **Members** pages open only for people who sign in to your Kazari instance. The first visit goes through your organisation's sign-in, and after that other members pages open at once until the [sign-in session](identity.md#tokens-lifetimes-and-rotation) ends. Members pages still appear in other members' listings.
- **Unpublished** takes a page offline at once without deleting anything: visitors get "not found". Ask your agent to make it public, unlisted or members again to bring it back.

> [!WARNING]
> A public or unlisted page opens for anyone who has its address, and addresses are easy to guess. Make anything that is not for the open web `members`.

Search engines are told not to index pages, unless you ask for a page to be indexable.

### Sharing with someone outside

A share link opens a members page for someone who cannot sign in, such as a client or an outside reviewer. Each link expires at the end of its [lifetime](configuration.md#share-link-lifetime), which you can choose, and you can revoke each one on its own.

Ask your agent for one, or make it yourself: **Manage** beside the page on your account page opens its own page, where **Make a share link** shows the link once. Make the page members-only first; a public or unlisted page needs no link.

A link can also ask for a password before it opens the page, in case the message with the link is forwarded. Ask your agent for a link with a password, or fill in the password field on the page's own page, then send the password apart from the link, such as by phone or in another message. A few words make a good one; the [password rules](api.md#create-a-share-link-post-artifactsslugshare-links) give the length it needs.

Anyone who has the link (and the password, if it has one) can open the page until it expires or is revoked, so send it only to the people it is for.

## Getting feedback

People comment on a page while its review is on, which is off until you ask for it. To collect feedback, ask your agent to turn review on:

```text
Turn review on for the Q3 report, so people can comment on it.
```

The page then shows two buttons at its own address, **Comments** and **Comment**. People select the words a comment is about, or click a part of the page, and write.

> [!WARNING]
> A public or unlisted page with review on takes comments from anyone who has its address. When that is not wanted, make the page members-only, or ask the agent to turn review off.

On a members-only page, the people who sign in comment. To let someone outside the instance comment on it, ask for a link they can comment with:

```text
Make a link for Acme so they can comment on the Q3 report.
```

When the comments are in, ask your agent to act on them:

```text
Read the comments on the Q3 report and update the page.
```

The agent changes the page, replies on each thread and resolves the ones it answered. Your account page lists the open comments on your pages. [Comments and review](review.md) covers all of it.

## Tidying up

Pages you no longer need can retire themselves. Ask your agent to mark a page stale with a grace period, for example "retire it in two weeks". The page keeps working until the grace period ends, then:

1. It is **soft-deleted**: it goes offline, but it can still be restored until the retention period ends. Ask your agent to restore it if you need it back.
2. It is **purged**: the files are gone, and old links say "gone" until the tombstone period ends.
3. The **slug is freed** and can be used again.

Your instance's [lifecycle settings](configuration.md#lifecycle) say how long each step lasts.

To keep a page during its grace period, ask your agent to unmark it, or publish a new version, which clears the mark too.

Your account page does the same without an agent: **Manage** beside a page opens its own page, with **Mark stale**, **Keep the page**, **Move to the bin**, **Restore the page** and **Publish this version** for an earlier version.

You can also delete a page outright. The agent should check with you before a permanent delete, and apps that support it ask you to confirm.

## Troubleshooting

Your agent reports a problem as a short code or message. Find it here:

| Message | What it means |
| ------- | ------------- |
| `slug_taken` | Another page, or one deleted recently, has that name. Pick another. |
| `invalid_slug` | The name breaks the [slug rules](api.md#slugs), or is reserved. The message suggests a slug that would do. |
| `forbidden` | Your key or sign-in lacks the permission for that action, is limited to other pages, or the instance lets only owners change their pages. The message says which. Ask your administrator. |
| `quota_exceeded` | You have used your storage allowance. Retire old pages or ask for more. |
| `version_conflict` | Someone else published in between. When the agent's edits still apply, it sends them again; otherwise it reads the latest version and redoes them. |
| `published_not_latest` | An earlier version is published, after a rollback or while a version is staged. Tell the agent whether to change the published version or the newest, or to stage the change. |
| `anchor_mismatch`, `edit_not_found` | The page changed since the agent read it, or the text to change was not found. The agent reads the page again and redoes the edit. |
| `rate_limited` | Too many changes in a minute, counted across MCP and the API ([the write budget](configuration.md#limits)). Wait for the time the message names. |
| The page says "not found" | It is unpublished or deleted, or the address has a typo. |
| A library, font or embed does not load | Its source is not on the allowed list. Ask your agent to ship it with the page, use one of the CDNs above, or allow its address with `kazari.csp`. |
| `fetch_failed` | The page or file could not be fetched: it is behind a login or bot protection, too large, or not on a public address. Save it from your browser and ask the agent to publish the files. |
| "No access" when signing in | Your account is not allowed on this instance yet. Ask your administrator. |

## Next steps

- [Comments and review](review.md): turning review on, commenting on a page, inviting a client to comment, and having your agent answer.
- [Publish from code](publish-from-code.md): the CLI, preview deployments from CI, and the REST API.
- [MCP server](mcp.md): every tool your agent can call, and how it connects.
