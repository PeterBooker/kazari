---
title: How Kazari compares
description: "Kazari next to Claude artifacts, Vercel preview comments, display.dev and the wiki: who can see a page, who can comment, and whether the agent answers."
---

# Where should your agents' pages live?

An AI agent that builds a page needs somewhere to put it where other people can open it, and the people who open it need a way to say what to change. This page compares the places teams use today, says where each is the better choice, and cites the page every claim came from.

Each vendor's claims come from its own pages, read on 13 December 2026, and are checked again before each Kazari release. If something here is out of date, [open an issue](https://github.com/PeterBooker/kazari/issues).

## Side by side

|  | Kazari | Claude artifacts | Vercel previews with comments | display.dev |
| --- | --- | --- | --- | --- |
| Who can see a page | Anyone with the link, members signed in to your instance, or a person outside with a share link, which can expire and carry a password[^k-vis] | You, your organisation, a shared folder or named people. A public link on Team and Enterprise only once an Owner turns on external sharing[^c-docs] | Members of your Vercel team, or anyone with a shareable link. A password costs $20 a month per project on Pro[^v-access] | Anyone, your organisation after Google or Microsoft sign-in, or invited people. Outside invitees sign in with an emailed code and need no account[^d-vis] |
| Who can comment, and with an account? | Members, and guests on a public page or a share link made to comment. A guest types a name and needs no account[^k-review] | People with the Commenter role. People who open a public link cannot see or add comments[^c-docs] | Your team, and external users you invite on Pro and Enterprise. Every commenter needs a Vercel account[^v-comments] | People with Commenter access, who sign in or create a Display account first[^d-comments] |
| Does the agent read and answer comments? | Yes: it lists open threads, replies and resolves them, and resolves them with the version that answered them[^k-review] | Yes, on threads someone with edit rights sent to Claude or mentioned it in[^c-docs] | Yes, through Vercel's MCP server: list, reply, resolve[^v-mcp] | Yes, through its MCP server: list, reply, resolve[^d-mcp] |
| Which agents can publish | Any agent that uses a remote MCP server, and scripts through the CLI, the REST API and a GitHub Action[^k-agents] | Claude, signed in to a Claude plan. Not with an API key, a gateway or a cloud provider's credentials, nor on Amazon Bedrock, Google's Agent Platform or Microsoft Foundry[^c-docs] | Whatever deploys to Vercel; the comment tools work from any MCP client[^v-mcp] | Any MCP client, its CLI or its API[^d-home] |
| Where the content lives | Your server, on your domain | Anthropic's infrastructure. Not available with zero data retention[^c-docs] | Vercel's infrastructure | Display's hosting, at an address under `dsp.so`[^d-pricing] |
| Cost | Free and open source (MIT). You run the server | Included in Pro, Max, Ultra, Team and Enterprise[^c-docs] | Comments are included on every plan. Pro is $20 a month per developer seat[^v-pricing] | Free for one editor and three gated pages; paid plans from $9 a month. Viewers and commenters are free[^d-pricing] |

## When another choice is better

**Claude artifacts**, when everyone who reads the page has a seat in your Claude organisation, everyone who writes uses Claude on a Claude plan, and you would rather not run a server.

**Vercel previews**, when the page is an app with a backend, built from a repository that already deploys to Vercel, and everyone who comments has a Vercel account.

**display.dev**, when you want the same kind of service hosted for you, with a polished interface and no server to run, and the pages may live on someone else's infrastructure.

**Confluence, Notion, Google Drive or an email**, when the content is a document rather than a page: text and tables that people edit together. They are already where people look. A page an agent built for the browser, with its own layout and scripts, is better served as a page.

**Kazari**, when pages must stay on your own servers or domain, when people outside your organisation comment without an account, or when more than one agent publishes to the same place. It is a static host: it does not run a page's backend, fetch live data, or offer live co-editing.

## Other self-hosted hosts

Several open-source projects also host agent-made pages behind your own sign-in, with versions and an MCP server. When you compare one with Kazari, ask:

- Can someone outside comment without an account, and can the agent read and resolve those comments?
- Do open threads carry over to a new version, and does the agent learn which moved or disappeared?
- Can two agents work on one page without overwriting each other?
- Is there documentation for backups, upgrades, metrics and the certificate?

## Sources

Kazari's own claims link to its documentation. Every vendor page below was read on 13 December 2026.

[^k-vis]: Kazari, [viewing members pages](docs/identity.md#viewing-members-pages) and [share links](docs/api.md#share-links).
[^k-review]: Kazari, [Comments and review](docs/review.md).
[^k-agents]: Kazari, [Publish with an agent](docs/publish-with-an-agent.md) and [Publish from code](docs/publish-from-code.md).
[^c-docs]: Anthropic, [Artifacts in Claude Code](https://code.claude.com/docs/en/artifacts). Sharing outside the organisation for chat artifacts: Anthropic, [Share artifacts](https://support.claude.com/en/articles/9547008-share-artifacts).
[^v-comments]: Vercel, [Comments](https://vercel.com/docs/comments).
[^v-access]: Vercel, [Deployment protection](https://vercel.com/docs/deployment-protection) and [Shareable links](https://vercel.com/docs/deployment-protection/methods-to-bypass-deployment-protection/sharable-links).
[^v-mcp]: Vercel, [Vercel MCP: Toolbar tools](https://vercel.com/docs/agent-resources/vercel-mcp/tools/toolbar).
[^v-pricing]: Vercel, [Pricing](https://vercel.com/pricing).
[^d-vis]: display.dev, [Visibility](https://display.dev/docs/visibility).
[^d-comments]: display.dev, [Comments](https://display.dev/docs/comments).
[^d-mcp]: display.dev, [MCP server](https://display.dev/docs/mcp-server).
[^d-home]: display.dev, [home page](https://display.dev/) and [for agents](https://display.dev/agents).
[^d-pricing]: display.dev, [Pricing](https://display.dev/pricing).
