# Identity and sign-in

People sign in to Kazari in one of two ways, chosen for the whole instance: with a built-in account, a password or a passkey that Kazari keeps, or at your organisation's identity provider. Agents and scripts use API keys, or OAuth access tokens that an MCP client obtains by sending a person through that sign-in.

This page explains how sign-in works, covers built-in accounts and the account page, connects an identity provider, sets who is let in, and covers token lifetimes, checking people at the provider, revoking access and troubleshooting. It assumes a running instance ([installation guide](install.md)).

## How sign-in works

Kazari is an OAuth 2.1 authorization server towards MCP clients. Towards people it is either the keeper of their password or an OpenID Connect relying party of one identity provider (IdP) per instance.

### How people sign in

An instance signs people in one way, never both:

- **Built-in accounts** are the default. A person signs in with their handle or email and a password, which they set through a link an admin sends them, or with a [passkey](#passkeys) they add later ([Built-in accounts](#built-in-accounts)).
- **An identity provider** takes over once the configuration has an `auth.oidc` section. People then sign in with their organisation account, and Kazari keeps no password ([Connecting an identity provider](#connecting-an-identity-provider)).

One sign-in page, on `mcp.<base>`, serves every place a person signs in: connecting an MCP client, opening a `members` page, the [account page](#the-account-page) and the [dashboard](dashboard.md).

### Credentials

Software acts for a person with one of two credentials:

- **API keys** (`kzk_...`) are issued by an admin or by the person themselves, and sent as `Authorization: Bearer`. They work on the REST API, the MCP server and the sign-in form, and suit the CLI, scripts and agents that take a key in their configuration. A read-only key also [opens members pages](#opening-a-page-with-an-api-key) for a test or a screenshot.
- **OAuth access tokens** are what MCP clients obtain by sending the person through a sign-in flow. This covers cloud agents' connectors, and agents on your machine configured without a key.

### The OAuth flow

An MCP client without a token goes through these steps. The diagram shows an instance with an identity provider; with built-in accounts, step 4 is Kazari's own sign-in page ([signing in with a password](#signing-in-with-a-password)):

```text
MCP client ──1──▶ mcp.<base>/            401 + resource_metadata
           ──2──▶ /.well-known/...        discovers the authorization server
           ──3──▶ /oauth/authorize        (browser) validated, stored for 10 minutes
                       │
                       └──4──▶ your IdP   person signs in (often silently, via the IdP's SSO session)
                                 │
           ◀──────────5──────────┘ /oauth/callback  ID token verified, person mapped to a user
           consent page "Approve" ──6──▶ code ──7──▶ /oauth/token ──▶ access + refresh token
```

1. An MCP request without a token gets `401` with `WWW-Authenticate: Bearer error="invalid_token", resource_metadata="https://mcp.<base>/.well-known/oauth-protected-resource"`.
2. The client reads the protected-resource metadata, then `https://mcp.<base>/.well-known/oauth-authorization-server`. The issuer is `https://mcp.<base>`. Every response to the client's redirect URI, a code or an error, carries it as `iss`, so a client that talks to several servers can tell which one answered (RFC 9207).
3. The browser goes to `/oauth/authorize` with PKCE (S256 only). Kazari checks the client, the redirect URI, the scopes and the `resource`, refuses a `state` over 1 KiB, and stores the request. It sets a short-lived cookie and redirects to the IdP with its own `state`, `nonce` and PKCE pair.
4. The person signs in at the IdP, which returns to **`https://mcp.<base>/oauth/callback`**. This is the redirect URI to register at the IdP.
5. Kazari redeems the code and verifies the ID token: signature against the IdP's keys, issuer, audience, expiry and nonce. It then maps the person to a Kazari user by the [provisioning policy](#provisioning-policy).
6. A consent page names the client, the account and the scopes. **Approve** issues a single-use code that lasts five minutes; **Deny** returns `access_denied` to the client. A [page that leaves by itself](#the-consent-form) takes either answer to the client's redirect URI.
7. The client exchanges the code at `/oauth/token` and receives an access token and a refresh token.

#### The sign-in cookie

The cookie set at step 3 is `__Host-kazari_oauth`: `HttpOnly`, `Secure`, `SameSite=Lax`, path `/`, for ten minutes. On a plain-HTTP development instance it is plain `kazari_oauth`. The `__Host-` prefix means no other host, such as an artifact page on `<slug>.<base>`, can set that cookie.

#### The consent form

Kazari accepts the consent form only from the consent page itself. A post whose `Origin` is another origin, or whose `Sec-Fetch-Site` is not `same-origin`, gets "Request rejected".

Kazari answers the form with a short page, not with a redirect. The page sends the browser to the client's redirect URI at once with a `Refresh` header, and shows a **Continue** link for a browser that does not follow one. Browsers hold every redirect that follows a form to the `form-action` of the form's page, which allows the `mcp.` host alone. A redirect URI that redirects on to another host, as a client with regional hosts does, would stop there.

### Scopes

The scopes granted are those the client asked for, capped at what the user's role allows: `artifacts:read`, `artifacts:write`, `artifacts:share`, `artifacts:review` and `artifacts:delete`. A client that asks for none gets all of them. [Scopes](api.md#scopes) says what each one allows.

A person who wants a connection to do less than they can [approves it with an API key](#approving-with-an-api-key), which caps the grant at that key's scopes.

An OAuth token always acts as a member, so it never opens the admin host. Kazari never offers the `admin` scope (`scopes_supported` does not list it) and never grants it, even to admins; asking for it gets `invalid_scope`. Administer the instance in the [dashboard](dashboard.md), over the admin socket on the server, with an admin-scoped API key, or with the admin token.

## Built-in accounts

A built-in account is a user with a password, and optionally passkeys. Built-in accounts are on by default when the configuration has no `auth.oidc` section, and off when it has one ([`auth.local`](configuration.md#authlocal)).

Kazari sends no email. Every step that another product would do by email is a link that an admin copies and sends: an invite for a new person, a reset for a lost password, and the setup link that creates the first admin of a fresh instance ([creating the first admin](install.md#creating-the-first-admin)).

A person who keeps [recovery codes](#recovery-codes) sets a new password themselves, with no admin and no link.

### Inviting a person

An invite creates the user and a link that lets them choose a password. Invite a person from the dashboard's People page, or with the CLI:

```sh
kazari admin users invite ana --email ana@example.com --name "Ana Lima"
```

The command prints the link, `https://art.example.com/account/invite?token=kzl_...`, on stdout. Send it to the person over a channel you trust, with the connector address, `https://mcp.art.example.com/`, for their agent. The dashboard writes this message for you beside the link.

A link behaves the same whatever it is for:

- It is shown once, when it is made. Kazari keeps only a hash of it, so a lost link is replaced, not shown again.
- It works once. Opening it changes nothing; setting the password uses it up.
- An invite works for [`auth.local.invite_ttl`](configuration.md#authlocal).
- One link per person and purpose works at a time. Making a new one ends the one before it.
- Setting a password ends the person's other links, whether the password is set with a link or changed on the account page. Disabling the person ends them too.

Until the person sets a password, they show as `invited` in `kazari admin users list` and on the People page. To replace an invite that was lost or has lapsed, add `--replace`:

```sh
kazari admin users invite ana --replace
```

An invite link is for a person who has no password yet. For a person who has one, the command fails and names the [reset link](#resetting-a-password), which is what they need.

To see the links that still work, or end one before it is used, list them and revoke one by its id:

```sh
kazari admin invites list
kazari admin invites revoke 12
```

Only an admin can invite an admin: add `--role admin`. The person's email, when given, is a second name to sign in with. Only an admin changes it.

### Passwords

A password has at least [`auth.local.min_password_length`](configuration.md#authlocal) characters and at most 256. Length is the only rule: no character classes are required, and a password manager's output or a few unrelated words both work.

Setting a password with an invite, a reset or the setup link signs the person in, in that browser, as signing in with the password would: the sign-in page asks them to continue as their handle, and **Continue** takes the browser to the account page, which welcomes them with connecting an agent as the first step. The browser is signed in only once they press it. The dashboard, members pages and an agent's sign-in then open with that sign-in, and signing out anywhere ends it everywhere.

### Signing in with a password

The sign-in page asks for a handle or an email, and the password. A browser stays signed in for 12 hours.

When an MCP client connects, `/oauth/authorize` shows this sign-in page first, unless the browser is already signed in. The consent page follows, naming the client, the account and the scopes, with **Approve** and **Deny**. A grant approved this way lasts as one approved after a provider sign-in does: no key bounds it.

**Use an API key instead**, under **More ways to sign in** below the form, opens the form that takes a key in place of the password ([Signing in with an API key](#signing-in-with-an-api-key)).

After several wrong passwords for an account from one address, the page asks that address to wait before the next attempt, a second at first and never more than a minute. Sign-ins to the account from other addresses carry on.

A wait ends by itself, and no account is ever locked. ["Too many attempts"](#too-many-attempts-try-again-in--seconds) lists what is counted.

### Passkeys

A passkey signs a person in with their fingerprint, their face or their device's PIN, in place of the password. Their device or password manager keeps it, and a passkey works only on the instance it was made for, so it cannot be phished.

To add one, a person opens the [account page](#the-account-page), [confirms it is them](#confirming-it-is-you) under **Passkeys**, gives the passkey a name such as Work laptop, and chooses **Add a passkey**. The browser then asks them to confirm with a fingerprint, face or PIN. A person can hold 20 passkeys.

To sign in with a passkey, choose **Sign in with a passkey** under the password form, or pick the passkey where the browser offers it in the **Handle or email** field. No name or password is typed. A passkey sign-in opens the same 12-hour session as a password, and leads to the consent page of an MCP client the same way.

The account page lists each passkey with when it was added and last used. **Remove** stops a passkey signing in at once. A reset link made with `--revoke-all` removes every passkey of the person.

#### Requirements

Passkeys need a browser with JavaScript, and a base domain that is a registrable name such as `art.example.com`. The apex and the sign-in host both end in it, so a passkey added on the account page signs in on the sign-in page.

On a bare `localhost` base domain, browsers refuse to make a passkey that both hosts share, so the passkey form is left out and people sign in with their password. The same holds for a base domain that is itself a public suffix, such as `github.io`. A name under `localhost` works: `kazari serve --local` runs on `kazari.localhost`, where passkeys work over plain `http`, because browsers treat `*.localhost` as a secure origin.

### Resetting a password

A person who has lost their password asks an admin for a reset link, which works for [`auth.local.reset_ttl`](configuration.md#authlocal). Make one on the person's page in the dashboard, or with the CLI:

```sh
kazari admin users reset-password ana
```

Using a reset link sets the new password and signs the person out of every browser. Their API keys and connected apps keep working.

To end those as well, for example when someone else may have used the account, add `--revoke-all`. Using the link then also revokes every API key of the person, removes their passkeys and recovery codes, and disconnects every app:

```sh
kazari admin users reset-password ana --revoke-all
```

An instance that used API keys before built-in accounts existed keeps working after an upgrade. The People page and `kazari admin users list` show who has no password yet, and a reset link gives each of them one.

### Recovery codes

Recovery codes let a person set a new password without asking an admin. Each is a single-use code such as `abcd-efgh-ijkl-mnop`, and a set holds 10.

To make a set, open the [account page](#the-account-page), [confirm it is you](#confirming-it-is-you) under **Recovery codes** and choose **Make recovery codes**. The next page shows the codes once: keep them in a password manager or on paper, apart from the password. Kazari keeps only a hash of each.

Making a new set ends the codes held before. The account page says how many unused codes are left, and so do the person's page in the dashboard and `kazari admin users show`.

#### Using a recovery code

A person who has lost their password opens **Lost your password? Use a recovery code** under the sign-in form, or `https://<base>/account/recover`. The page asks for the handle or email, one code and the new password twice.

Using a code sets the new password and signs the person out of every browser, as a reset link does. The code is used up, and their API keys and connected apps keep working.

When the person came from a sign-in, such as connecting an agent or opening a members page, the recovery form returns them to it with their name filled in, and they sign in with the new password and carry on.

Wrong codes slow the next attempt from the same address as wrong passwords do, a second at first and never more than a minute. A person with no codes left asks an admin for a [reset link](#resetting-a-password).

### The account page

Every person has an account page at `https://<base>/account/`, where they sign in as anywhere else. It shows, in this order:

- **Connect your AI agent**: the connector address with a copy button, the steps for claude.ai and the Claude desktop app, and the Claude Code command;
- the pages they own, each with its [views](views.md) over the last 30 days, its count of open comments and **Manage**, which opens [the page's own page](#managing-your-pages), under a line that totals the views of all their pages;
- **Comments on your pages**, a link to [the inbox](#reading-the-comments-on-your-pages);
- their connected apps, each of which they can disconnect;
- their profile: handle, name, email and role, which only an admin changes;
- their recent sign-ins and the recent security events of the account, such as a changed password, a new key or a reset link an admin made for them, each with who acted, since nobody is told of these by email;
- the password form, passkeys and recovery codes, on an instance with built-in accounts;
- their API keys, with issue, rotate and revoke.

On an instance with an identity provider the page has no password form, passkeys or recovery codes, and everything else is the same.

After signing in with an API key, the page removes no passkey, and it disconnects only an app that was [approved with that key](#approving-with-an-api-key). To remove a passkey or to disconnect another app, sign in with a password or a passkey.

An app approved with another key is also disconnected by signing in with that key, or by revoking it. With `auth.local.enabled: false` these are the only ways a person has, and an app that no key approved is disconnected [in the dashboard](dashboard.md#disconnecting-an-app).

#### Reading the comments on your pages

The inbox at `https://<base>/account/comments` lists the open threads of comments on the pages a person owns, created or updated, grouped by page, the page with the newest comment first. Each row shows what the thread is about, the first words of its first comment, who wrote it and how many comments it holds.

A thread's number links to the thread on the page, where the person replies and resolves while the page's [review](review.md#how-review-works) is on. A thread is marked **New** when it holds a comment that someone else wrote since the person last read the comments on that page.

Under each page, **For your agent** holds a prompt to paste into an AI agent: it names the page and its threads, and asks the agent to read the comments, change the page and resolve what it answered.

On an instance with `review.enabled: false` the account page has no inbox and no counts. A person who signed in with an API key that lacks `artifacts:review` sees neither, and cannot read or write the comments on a page either.

#### Confirming it is you

Three forms change how a person signs in, so they ask the person to confirm it is them first: changing the password, adding a passkey and making recovery codes. A browser left signed in cannot use them alone.

To confirm, enter the current password. A person who holds a passkey can leave that field empty instead: sending the form then asks the browser for one of their own passkeys, with a fingerprint, face or PIN.

Wrong passwords and refused passkeys slow the next attempt from the same address alike, a second at first and never more than a minute.

#### Changing a password

The password form [confirms it is you](#confirming-it-is-you) and asks for the new password twice. Changing it signs the person out of every other browser and keeps the session it was changed in. API keys and connected apps keep working.

**Sign out of my other sessions** does the same without a new password.

#### Keys from the account page

A person issues, rotates and revokes their own API keys on the account page, without a key in hand. **What the key may do** has a box for each scope, all ticked at first, and **Page addresses** limits the key to pages whose address matches, such as `weekly-*`. What a new key can hold depends on how they signed in:

- After signing in with a password or at the identity provider, a new key holds the member scopes at most (`artifacts:read`, `artifacts:write`, `artifacts:share`, `artifacts:review`, `artifacts:delete`), for an admin too. A key with the `admin` scope comes from the dashboard or from `kazari admin keys issue`.
- After signing in with an API key, a new key is bounded by that key, as on [`/me/keys`](api.md#your-own-keys-mekeys): no scope it lacks, a restriction inside its own, and an expiry no later.

The page revokes any of the person's keys. It rotates any but one that holds `admin`, which is rotated in the dashboard or on the admin API. After signing in with an API key, it revokes and rotates only a key no wider than that key, as `/me/keys` does.

A rotated key stays in the list, marked **Rotated**, until the time it was given runs out. It has no **Rotate** link: the key to rotate next is the one that replaced it, the newer key with the same label.

A new or rotated key is shown once, on the page that answers the form. Reloading that page offers to send the form again, and doing so makes no second key: the page says **Form already sent**.

A person can hold 50 live keys at most, however they are issued. Revoked and expired keys do not count. A key can still be rotated at the limit, because the key it replaces does not count against it.

#### Managing your pages

**Manage** beside a page opens `https://<base>/account/pages/<slug>`, where a person changes their own page without an agent or the command line:

- **Who can open it**: public, unlisted, members only or only me, or publish a hidden page again;
- **Who can change it**: **Lock the page** lets only you and admins change it, also when the instance lets members change each other's pages, and **Unlock the page** undoes it. The buttons are offered to the owner and admins alone;
- **Share links**: make one for someone who cannot sign in, such as a client, and revoke one. The link is shown once. With **Let them comment on the page** ticked, the link opens the page with its comments and its holder [comments](#reading-the-comments-on-your-pages) under a name they type; the box is offered while the page's [review](review.md#turning-review-on) is on. The form is offered on a published members-only page alone; elsewhere the section says why, with a button that makes the page members-only;
- **Versions**: **Publish this version** puts an earlier version back at the page's address;
- **Lifecycle**: **Mark stale** with a grace period in days, **Keep the page**, **Move to the bin** and **Restore the page**;
- **Views**, on their own page alone: a chart of views and daily visitors for each day, the totals against the days before, the most viewed files, the share links opened with the first and last day, the versions viewed and the sites that sent readers. It never names who opened the page ([page views](views.md)).

Each change is made as the person, with the rules of the [API](api.md): the write policy decides whose pages they may change, and after a sign-in with an API key the page offers only what that key's scopes allow. Under the default `shared` policy a member can change another member's unlocked page as they would their own; under `owner`, and on a locked page, it opens for looking, with nothing to change.

### Moving to an identity provider, or back

To move an instance from built-in accounts to an identity provider, add the `auth.oidc` section and restart ([Adding the provider to Kazari](#adding-the-provider-to-kazari)). Built-in accounts then turn off: passwords and passkeys stop signing anyone in, and the invite, reset, setup and recovery pages answer `404`.

Users, their pages, keys and connected apps stay. A person whose email at the provider is the one on their Kazari user links to it at their first sign-in ([Provisioning policy](#provisioning-policy)).

To move back, remove `auth.oidc` and restart. The stored passwords work again, and a person who never had one needs a reset link.

## Connecting an identity provider

Kazari works with one OpenID Connect provider per instance. Connecting it takes two steps: register Kazari as a web application at the provider, then add the provider to Kazari's configuration. Every provider gets the same redirect URI, `https://mcp.<base>/oauth/callback`, and gives you three values for the second step: the issuer, a client ID and a client secret.

### Microsoft Entra ID

To register Kazari in Entra:

1. In the Entra admin centre, go to **Applications → App registrations → New registration** and fill in:
   - Name: `Kazari`.
   - Supported account types: **Accounts in this organizational directory only** (single tenant).
   - Redirect URI: platform **Web**, `https://mcp.art.example.com/oauth/callback`.
2. From **Overview**, note the **Application (client) ID**, which is the `client_id`, and the **Directory (tenant) ID**. The issuer is `https://login.microsoftonline.com/<tenant-id>/v2.0`.
3. Under **Certificates & secrets → New client secret**, create a secret. Copy the value, not the ID, into `KAZARI_AUTH_OIDC_CLIENT_SECRET`, and note its expiry: Kazari's sign-in stops working when the secret expires.
4. Under **Token configuration → Add optional claim → ID → `email`**, add the claim and accept the prompt to add the Microsoft Graph `email` permission. Without it, Entra leaves `email` out of the ID token.
5. Check that **API permissions** lists Microsoft Graph `openid`, `email` and `profile` (delegated). Grant admin consent if your tenant requires it.

Kazari does not support the multi-tenant endpoints (`common`, `organizations`). Their discovery document names a per-tenant issuer template, so discovery fails the issuer check.

#### How Kazari reads Entra's ID token

Entra's ID token differs from other providers' in two ways, and Kazari handles both for Entra issuers only:

- If `email` is missing, Kazari uses `preferred_username` when it looks like an address. It is usually the user principal name, which can differ from the mail address. For every other provider, `preferred_username` is ignored.
- Entra does not send `email_verified`. For issuers on `login.microsoftonline.com`, the address counts as verified, since the tenant manages it.

### Google Workspace

To register Kazari in Google Cloud:

1. In the Google Cloud console, go to **APIs & Services → OAuth consent screen** and choose the user type **Internal**, which limits sign-in to accounts of your Workspace organisation.
2. Under **Credentials → Create credentials → OAuth client ID**, create a client of type **Web application** with the authorised redirect URI `https://mcp.art.example.com/oauth/callback`.
3. Use the issuer `https://accounts.google.com`, with the client ID and the client secret.

#### How Kazari reads Google's ID token

Google sends `email_verified` and, for Workspace accounts, `hd`, the hosted domain. For Google issuers, Kazari treats an address as verified only when `hd` equals the address's domain, or the address is `@gmail.com` or `@googlemail.com`.

A consumer Google account created on a work address therefore cannot pose as a Workspace user. Combine this with `allowed_domains` to admit only your domain.

### Other providers

Any OpenID Connect provider with discovery works. Register a confidential web client with the redirect URI above and the `openid email profile` scopes. Typical issuers:

| Provider  | Issuer                                                     |
| --------- | ---------------------------------------------------------- |
| Okta      | `https://<org>.okta.com/oauth2/default` (custom authorization server) or `https://<org>.okta.com` |
| Keycloak  | `https://<host>/realms/<realm>`                            |
| Authentik | `https://<host>/application/o/<application-slug>/`, with the trailing slash |
| Zitadel   | `https://<instance>.zitadel.cloud` or your own domain      |
| Auth0     | `https://<tenant>.<region>.auth0.com/`, with the trailing slash |

Make sure the provider sends `email` and `email_verified` in the ID token. Some send them only from the userinfo endpoint, which Kazari does not call. `email_verified` can be a boolean or the string `"true"`.

### Adding the provider to Kazari

Add an `auth.oidc` section to the configuration with the three values, then restart. The settings that matter are:

```yaml
auth:
  oidc:
    issuer: https://login.microsoftonline.com/<tenant-id>/v2.0
    client_id: 00000000-0000-0000-0000-000000000000
    client_secret: ${KAZARI_AUTH_OIDC_CLIENT_SECRET}
    allowed_domains: [example.com]
    auto_provision: true
    admin_emails: [peter@example.com]
```

`allowed_domains`, `auto_provision` and `admin_emails` decide who gets in ([Provisioning policy](#provisioning-policy)). Every key is described in the [configuration reference](configuration.md#authoidc).

Put the client secret in the environment file, not the YAML:

```sh
# /etc/kazari/kazari.env
KAZARI_AUTH_OIDC_CLIENT_SECRET=the-client-secret
```

At startup, Kazari discovers the provider from `<issuer>/.well-known/openid-configuration`. If discovery fails, the server starts anyway and serves its pages, logs `identity provider unreachable` with the error, and tries again through the `oidc-discovery` job ([scheduled jobs](ops.md#scheduled-jobs)). Until it succeeds, sign-in answers `503` with "Sign-in is temporarily unavailable". Each request to the provider, for discovery, the token exchange or its signing keys, gives up after 10 seconds without an answer. Kazari requests the scopes `openid email profile`. With the [identity check](#checking-people-at-the-identity-provider) on, it also requests `offline_access`, or Google's equivalent.

`kazari check` and `kazari admin ready` fetch the discovery document too, and fail with what to fix when the issuer cannot be reached or names itself differently.

The `issuer` must be exactly the `issuer` value that the provider's discovery document states, including any trailing slash.

## Provisioning policy

After the ID token is verified, Kazari resolves the person to a user in this order:

1. **Known identity.** An identity already linked by `(issuer, subject)` signs in as its user.
2. **Link by verified email.** Otherwise, if the email is verified and its domain is in `allowed_domains` (or `allowed_domains` is empty, or `admin_emails` lists the address), an existing user with that email gets this identity linked and signs in. An existing **admin** links this way only when `admin_emails` names the address; any other admin needs an identity linked by hand ([Admin-created users](#admin-created-users)), so a verified address alone never takes over an admin account. A user who already holds an identity of this provider under another subject does not link this way, and the person is refused.
3. **Provision.** Otherwise, if the verified email is in `admin_emails`, Kazari creates a new admin, whatever `allowed_domains` and `auto_provision` say. If `auto_provision` is on and the verified email's domain is in `allowed_domains`, it creates a new member. The new user's quota is `limits.default_user_quota`, and its display name is the IdP's `name`, kept on one line as [`--name`](cli.md#flag-values) keeps it.
4. **Refused.** Otherwise the person sees "No access ... Ask your administrator for access." and nothing is issued.

A disabled user is always refused at step 1 or 2. Every successful sign-in updates the identity's `last_login_at` and the email it last signed in with.

What this means in practice:

- With `allowed_domains` empty, nobody outside `admin_emails` is auto-provisioned. Only the addresses in `admin_emails`, admin-created users with a matching email, or a linked identity, can sign in. At start, an instance with no users whose `auth.oidc` would let nobody in logs a warning.
- With `auto_provision: false`, `allowed_domains` limits which admin-created users can link by email.
- `admin_emails` does two things: a listed email is provisioned as an admin on its first sign-in, and an existing admin with a listed email may link by email. It never changes the role of an existing user; to promote one, use `kazari admin users update <handle> --role admin`.
- After the first sign-in the match is on `(issuer, subject)`, so a later change of email address at the IdP does not create a second user.
- A user who holds an identity of the provider signs in with that account alone, whatever their role. Another account of the provider with the user's email is refused until an admin unlinks the old identity ([Changing the account a user signs in with](#changing-the-account-a-user-signs-in-with)).

### Handles

Kazari makes a provisioned user's handle from the local part of their email:

1. Lower-case it.
2. Replace every character other than `a-z`, `0-9`, `_` and `-` with `-`.
3. Trim leading `-` and `_`, and trailing `-`.
4. Cut it to 32 characters.

A result shorter than 2 characters becomes `user`. If the handle is taken, or is one of the reserved `admin` and `scheduler`, Kazari adds a suffix: `jane.doe@example.com` becomes `jane-doe`, then `jane-doe-2`, `jane-doe-3`.

### Admin-created users

To let someone in ahead of their first sign-in, create their user with their email. They link at step 2 when they first sign in:

```sh
kazari admin users create jdoe --email jane.doe@example.com
```

An admin created this way signs in by email only if `admin_emails` lists the address. Otherwise, and to pin any user to a specific IdP account whatever its email, link the identity by its issuer and subject, the `sub` claim:

```sh
kazari admin identities link jdoe \
  --issuer https://login.microsoftonline.com/<tenant-id>/v2.0 --subject <sub claim>
```

An identity linked to another user moves to this one. To see a user's identities with their last sign-in, or to remove one:

```sh
kazari admin identities list jdoe
kazari admin identities unlink jdoe \
  --issuer https://login.microsoftonline.com/<tenant-id>/v2.0 --subject <sub claim>
```

The dashboard has the same on a person's page, and the [admin API](api.md#identities) has the routes.

### Changing the account a user signs in with

A user who holds an identity of the provider signs in with that account alone. Another account of the same provider with the user's email is refused, whether the address passed to someone else or the provider gave the person a new subject. This holds for every role, the admins that `admin_emails` names included.

To let the new account in, unlink the user's old identity. `kazari admin identities list jdoe` shows its subject:

```sh
kazari admin identities unlink jdoe \
  --issuer https://login.microsoftonline.com/<tenant-id>/v2.0 --subject <old sub claim>
```

The person then links by email at their next sign-in. A user who does not link by email, such as an admin that `admin_emails` does not name, needs the new identity linked by hand as well.

Unlink the old identity even when you link the new one by hand. With the [identity check](#checking-people-at-the-identity-provider) on, an identity left in place keeps its refresh token. A token that the provider refuses cuts the person off until they sign in again, and one that Kazari can no longer read fails the job at every run.

Some providers give each client its own subjects, as Entra does for each app registration. After a change of `client_id` at such a provider, everyone who signed in before arrives under a new subject and is refused, the admins too. Unlink each person's old identity before they sign in again.

If no admin can sign in, run the command on the server's host, where it needs no sign-in ([the admin socket](cli.md#the-admin-socket)). From another machine, it works with the admin token or an admin's API key that carries the `admin` scope ([configuring the client](cli.md#configuring-the-client)).

## Signing in with an API key

On an instance without an identity provider, an API key signs a person in wherever a password does. With built-in accounts on, the sign-in page offers it as **Use an API key instead**, under **More ways to sign in**. With `auth.local.enabled: false`, the key form is the only one.

The form takes any of the person's keys that holds `artifacts:read`. The browser session lasts 12 hours or until the key is revoked or expires, whichever comes first. A key [restricted to some artifacts](api.md#restricted-credentials) is refused there, because a session opens every members page.

What the session can do follows the key. It opens the dashboard only when the key holds the `admin` scope, and a key issued from it on the account page is [bounded by it](#keys-from-the-account-page).

When an MCP client connects, the same link leads to a consent page with an API key field in place of a sign-in. Approving with a valid key binds the grant to that key's user and to the key ([Approving with an API key](#approving-with-an-api-key)).

Browser sign-ins are recorded as `oauth.signin`, with `via: oidc`, `via: password`, `via: passkey`, `via: api_key`, or `via: link` for the sign-in that follows choosing a password with a link.

### Approving with an API key

A grant approved with an API key is that key over OAuth. It is for a connection that should do less than the person can, such as a [scheduled agent](mcp.md#scheduled-and-unattended-agents) whose host speaks only OAuth.

After a sign-in, at the identity provider or with a password, the consent page offers it: follow **Approve with an API key instead** under the buttons, paste one of your own keys on the page it opens and approve. A key of another user is refused. Left empty, the form approves as yourself.

The field is on a page of its own so that a password manager has nothing to fill on the consent page. One that holds your password for the instance would fill it in there, and a password is refused as a key: the page says so, and clearing the field approves as yourself.

The grant takes everything from the key:

- Its scopes are the key's, where the client asked for them.
- It is [restricted](api.md#restricted-credentials) to the key's slug patterns.
- It lives only as long as the key. Once the key expires or is revoked, or its user is disabled, the grant's access and refresh tokens stop working, and no token outlives the key's expiry.

Rotating the key ends the grant when the old key does, so connect again with the new key inside the overlap. The audit log records the consent as `oauth.grant` with `via: api_key` and the key's `key_prefix`, and [`kazari admin grants list`](cli.md#oauth-grants) shows the key beside the grant.

## Publishing from CI without a stored key

A pipeline that publishes with an API key keeps that key as a secret, where it lives until someone rotates it. A trusted publisher removes the secret: an admin names a repository, and each job of that repository gets a key of its own that expires an hour later. This section sets one up for GitHub Actions and for GitLab CI.

### How a job gets its key

GitHub Actions and GitLab CI can issue each job a signed OIDC token that says which repository the job belongs to, and the ref and the environment it runs in. The job sends that token to Kazari, and Kazari answers with an API key when five things hold:

- The token is signed by an issuer that a trusted publisher names. Kazari fetches signing keys from those issuers only.
- The token was issued for this instance: its audience is the API's address, such as `https://api.art.example.com`.
- The token is in date.
- The repository in the token has a trusted publisher at that issuer.
- The job meets that publisher's conditions, if it has any ([holding jobs to a branch or an environment](#holding-jobs-to-a-branch-or-an-environment)).

The key is an ordinary key of the user the publisher names. It holds the publisher's scopes, is restricted to the publisher's slugs and expires after the publisher's lifetime ([adding a trusted publisher](#adding-a-trusted-publisher)), counted from the exchange: a job that runs longer needs a longer `--ttl`. The audit log records it as `key.issue`, labelled with the repository and the run, and as `publisher.key`, with the publisher, the run, the ref and the commit. [`kazari admin keys list`](cli.md#admin-commands) shows it like any other.

A token gets one key. A job that exchanges its token again gets a new key, and the one before stops working.

The first time a job uses a publisher, Kazari keeps the id the CI gives the repository. A repository that is deleted and created again under the same name has another id, and its jobs are refused until an admin removes the publisher and adds it again.

### Adding a trusted publisher

Create a user for the pipeline, so its pages have an owner and its keys do not count against a person's 50:

```sh
kazari admin users create ci
```

Then name the repository, the user and the slugs its jobs may publish:

```sh
kazari admin publishers add acme/site --user ci --slugs 'site-pr-*'
```

It prints the publisher's id. By default, the issuer is `github`, the keys hold `artifacts:read` and `artifacts:write`, and they last one hour, or `auth.tokens.max_key_ttl` where that is shorter. For a project on gitlab.com, add `--issuer gitlab` and give the project's path, such as `acme/web/site`; for a self-hosted GitLab or GitHub Enterprise Server, give the issuer's `https` address. `--ttl` takes from `5m` to `24h`, and `--scopes` any scope but `admin`.

> [!WARNING]
> A publisher without conditions gives a key to every job of the repository: on any branch, in any workflow, with or without an environment or a protected branch. That includes a `pull_request_target` or `workflow_run` workflow that runs the code of a fork. Name only slugs that anyone who can run a job there may publish, or hold the jobs to a branch or an environment, as the next section shows.

`kazari admin publishers list` shows each publisher with its conditions and when a job last used it, and `kazari admin publishers remove <id>` removes one. Keys that jobs already hold last until they expire, at the end of the publisher's lifetime; revoke them with [`kazari admin keys revoke`](cli.md#admin-commands) to end them sooner.

### Holding jobs to a branch or an environment

A publisher can give keys only to the jobs that run on one ref, in one environment, or both. To let only the jobs on `main` publish the production page:

```sh
kazari admin publishers add acme/site --user ci --slugs site --ref refs/heads/main
```

`--ref` takes a full ref, as Git writes it, such as `refs/heads/main` or `refs/tags/v1.0.0`. To admit every ref that starts the same way, end it in `*`, such as `refs/tags/v*` or `refs/heads/release/*`. A `*` anywhere else is refused. Kazari reads the token's `ref` claim from GitHub Actions and its `ref_path` claim from GitLab CI, which both hold the full ref. A pull request's job runs on a ref such as `refs/pull/7/merge` on GitHub, and on its source branch on GitLab.

To require a deployment environment, give its name:

```sh
kazari admin publishers add acme/site --user ci --slugs site --environment production
```

Kazari compares it with the token's `environment` claim, letter for letter, case included. A job that names no environment carries no such claim, so it gets no key from this publisher. Give both flags to require both.

By default, a publisher has no conditions. One repository can have several publishers, one for each set of conditions, each with its own slugs, scopes and lifetime. A job gets its key from the publisher that matches it most closely:

1. A publisher with an environment, before one without.
2. Then one with an exact ref, before one with a pattern or no ref.
3. Then the one with the longer pattern.

For example, a publisher without conditions for `site-pr-*` and one with `--ref refs/heads/main` for `site` give the jobs on `main` keys for `site`, and every other job keys for `site-pr-*`. A second publisher with the same repository and the same conditions is refused; remove the first to replace it.

The dashboard's [Publishers page](dashboard.md#publishers) lists, adds and removes publishers as well.

### Using it in GitHub Actions

Give the job the permission `id-token: write`, then exchange the token for a key with [`kazari ci-key`](cli.md#ci-key):

```yaml
jobs:
  preview:
    runs-on: ubuntu-latest
    permissions:
      contents: read
      id-token: write
    env:
      KAZARI_URL: https://api.art.example.com
    steps:
      - uses: actions/checkout@v7
      - run: curl -fsSL https://kazari.io/install.sh | sh
      - run: |
          export KAZARI_TOKEN=$(kazari ci-key)
          kazari deploy ./dist --slug "site-pr-${{ github.event.number }}"
```

The job holds no secret. The key it gets works for `site-pr-*` alone, and stops working an hour later.

The repository's GitHub Action does the same when it has no `token` input ([deploying without a stored key](cli.md#deploying-without-a-stored-key)).

### Using it in GitLab CI

Ask GitLab for a token with the API's address as its audience, in the variable `kazari ci-key` reads:

```yaml
preview:
  id_tokens:
    KAZARI_ID_TOKEN:
      aud: https://api.art.example.com
  variables:
    KAZARI_URL: https://api.art.example.com
  script:
    - curl -fsSL https://kazari.io/install.sh | sh
    - export KAZARI_TOKEN=$(kazari ci-key)
    - kazari deploy ./public --slug "site-mr-$CI_MERGE_REQUEST_IID"
```

### When a job is refused

`kazari ci-key` exits with code `6` and prints the reason. These are the common ones:

| Message | Cause |
| ------- | ----- |
| `no publisher names its issuer` | No trusted publisher uses the token's issuer: check `--issuer`, which for a self-hosted GitLab is its own address. |
| `no publisher names the repository ...` | The repository is not a trusted publisher at that issuer. The message spells it as the token does. |
| `no publisher of ... admits a job on ...` | The repository's publishers all have conditions, and the job meets none of them. The message names the job's ref and environment; compare them with `kazari admin publishers list`. |
| `it was issued for another audience ...` | The job asked its CI for a token without the API's address as the audience. The message names the audience to ask for. |
| `it has expired`, `its signature does not verify` | The token is out of date, or not one the issuer signed. |
| `the token's issuer did not answer` | Kazari could not fetch the issuer's signing keys. The server's log says what the issuer answered. |
| `... is not the repository this publisher first gave a key to` | The repository was created again under the same name. Remove the publisher and add it again to trust the new one. |
| `too many live keys` | The publisher's user holds 50 live keys: many jobs in one lifetime. Lower `--ttl`, or use a user per repository. |

## Viewing members pages

An artifact with visibility `members` opens only for people who can sign in to this instance, and for holders of a [share link](api.md#share-links). The rule is the same on the latest host and on every version host.

A `private` artifact goes through the same sign-in, then opens only for its owner and admins. Another member who signs in gets `403` with a short page saying the page is private, and no share link opens it.

A [staged version](api.md#staging-a-version) goes through the same sign-in on its version host, whatever the artifact's visibility. A share link opens it only when the link names that version. It opens for everyone who can open the page once it is published.

While a page's [review](review.md#how-review-works) is on, the people who open it comment on it. On a members page, a member comments under their handle, and the holder of a share link made with the right to comment as a [guest](review.md#commenting-as-a-guest); any other link opens the page with no comments. On a `public` or `unlisted` page everyone comments as a guest, and a member who wants their own handle chooses **Sign in as a member**, which goes through the same sign-in ([commenting as a member on a public page](review.md#commenting-as-a-member-on-a-public-page)).

"Members" means exactly the people the [provisioning policy](#provisioning-policy) admits, so there is no second list to keep. With `auto_provision` on, a first sign-in to view a page creates the account, as connecting an agent would.

A browser that opens a members page without a view session goes through these steps:

```text
browser ──1──▶ team.<base>/report       no view cookie: 302, sets a nonce cookie on team.
        ──2──▶ mcp.<base>/oauth/signin  ?host=team&path=/report&nonce=<S256 of the nonce>
                   │  signed in here already? skip to 4
                   └──3──▶ your IdP  (or, without one, Kazari's own sign-in page)
        ◀──4── 302 team.<base>/.kazari/callback?code=...   single use, 1 minute, for team. only
        ──5──▶ team. redeems the code with its nonce cookie, sets __Host-kazari_view, 302 /report
```

1. A page navigation to a `members` artifact without a valid view cookie is redirected to the MCP host. Anything else, such as a script, an image, a `fetch`, a frame or `curl`, gets `401` with a short explanation instead, since a sign-in page is no use to it. A tool opens the page with [an API key](#opening-a-page-with-an-api-key). A service worker's script request is the exception: it gets a script that removes the worker ([Service workers](ops.md#service-workers)).

   A page on another host, another site or another artifact, gets different answers. A navigation it starts without the person's click, such as a form its script submits, gets a page on the artifact host with a **Sign in** link instead of the redirect; a link the person clicks is redirected as above. A frame, an object, a script, an image or a `fetch` it asks for gets `403` for every visitor, with access or without, and the page does not open in it.
2. The MCP host keeps its own sign-in session, `__Host-kazari_session` (`HttpOnly`, `Secure`, `SameSite=Lax`, path `/`). If the browser has a live one, it is sent straight back with a code, and the person sees nothing. A `public` or `unlisted` page is the exception. If its [comment layer](review.md#commenting-as-a-member-on-a-public-page) is on, the sign-in page names the site and the account and asks the person to continue, and the code is issued only when they do. If the layer is off, no code is issued at all: the browser goes to the page it asked for. Both hold after the IdP too.
3. Otherwise the person signs in at the IdP, which returns to the same `https://mcp.<base>/oauth/callback` that MCP clients use, so nothing changes in the IdP's configuration. Without an IdP, the sign-in page asks for the password of their [built-in account](#signing-in-with-a-password), or for an [API key](#signing-in-with-an-api-key), and a session opened with a key ends with the key.
4. The code is single use and lives one minute. It works only on the host it was issued for, and only in the browser holding the matching nonce cookie, so a code started by someone else cannot sign a visitor in as them. The nonce cookie lasts ten minutes, so a sign-in must end within ten minutes of step 1, as Kazari's own sign-in page says.
5. The artifact host turns the code into a view session of its own: the cookie `__Host-kazari_view`, sent only to that host and never readable by the page's script. The next host, such as another artifact or `team--v2.<base>`, repeats steps 1, 2, 4 and 5 without the IdP.

> [!NOTE]
> On a plain-HTTP instance (`external_scheme: http`, development only), the cookies drop `Secure` and the `__Host-` prefix: `kazari_session`, `kazari_view` and `kazari_nonce`.

Every response to a `GET` on a members host, whether a page, an error, the redirect to sign in or a `/.kazari/` page, carries `Cross-Origin-Opener-Policy: same-origin`, as the sign-in page does. A window opened by another site therefore looks the same to its opener with access or without, so the opener cannot tell whether the visitor can see the page. It also means a members page has no `window.opener` from a page on another origin, and a popup it opens to another origin returns a handle that reads as closed. Public and unlisted artifacts do not send this header.

Every sign-in session lasts 12 hours, and every view session it opened ends with it. A disabled user, or a revoked API key, loses access on the next request.

The sign-in page of a members page starts with a note for a visitor who is no member: ask the person who sent the page for a share link. A share link to a page that is offline or gone opens a page that says the same.

The account page and the dashboard are opened the same way, each with a cookie of its own on its own host: `__Host-kazari_account` on the apex and `__Host-kazari_admin` on the admin host.

### Signing out

To sign out, open `https://mcp.<base>/oauth/signout` and press the button. That ends every sign-in of this browser, including one finished in a second tab, and every view session they opened, on every host. Other browsers stay signed in. **Sign out** on the account page and in the dashboard does the same. An artifact host cannot end a sign-in.

`/.kazari/signout` on an artifact host, for example `https://<slug>.<base>/.kazari/signout`, ends that host's access only: its view session and cookie, or a share link's cookie. The sign-in stays, so opening a members page there again needs no prompt. The page links to the sign-out page on the MCP host.

### Share links

Share links are for people who cannot sign in. Opening one stores its token as the view cookie on that host until the link expires, then redirects to `/`, so the token leaves the address bar. Disabling the user who created a link [revokes it](#revoking-everything-a-user-holds). A share link looks like this:

```text
https://<slug>.<base>/.kazari/share?token=kzs_...
```

The token works on every host of the artifact, but each host needs it once. For a pinned version, send `https://<slug>--v<N>.<base>/.kazari/share?token=kzs_...`. Revoking the link ends access on the next request.

A link made with a password shows a password form before the page. Opening it moves the token into a cookie that lasts ten minutes, or until the link expires if that comes first, and redirects (`303`) to `/.kazari/share` with no query, where the form asks for the password. The right password sets the view cookie and redirects to `/`, and a wrong one shows the form again. The form says how long it works, and a password sent after the cookie has expired is not checked: the page says it was [open too long](#this-page-was-open-too-long). The view cookie works only with that link, and ends when the link expires or is revoked ([creating a share link](api.md#create-a-share-link-post-artifactsslugshare-links)).

Wrong passwords make the next try from the same address wait, from a second up to a minute, and a try that comes too soon answers `429` with `Retry-After`; a busy server answers `503` with `Retry-After`. The first three from an address cost nothing, and the right password clears that address's count.

The link's other visitors wait too only after more than thirty wrong tries within 15 minutes of the first, from every address together. One address never reaches thirty in that time, so this takes wrong tries from several addresses at once. If visitors keep being asked to wait, revoke the link and make a new one.

### Opening a page with an API key

A test or a screenshot tool cannot sign in. It opens a members page, or a staged version, with an API key in the `Authorization` header instead, and needs no cookie:

```sh
curl -H "Authorization: Bearer kzk_..." https://q3-report.art.example.com/
```

The key must be read-only: it holds `artifacts:read` and no other scope. Issue one for the job, restricted to the pages it opens and with an expiry:

```sh
kazari keys issue --label screenshots --scopes artifacts:read --slugs 'q3-*' --expires 30d
```

A key that was issued with any other scope is refused with `403`, and so is a key [restricted](api.md#restricted-credentials) to other pages. A key that is unknown, expired or revoked gets `401`. A request that carries a key stands on the key alone: a sign-in cookie beside a refused key does not open the page, the request is never sent to the sign-in page, and what it opens is not counted as a [page view](views.md#what-counts-as-a-view).

Only a token in the form of a Kazari key, `kzk_...`, is read this way. Any other `Authorization` header, such as the one a proxy in front adds for its own sign-in, is ignored as before.

> [!WARNING]
> A browser that a tool drives sends a header set for the whole session to every address the page loads from, other sites included. That is why page hosts take only a key that can read and nothing else. Where the tool can, set the header for the page's own hosts alone.

## MCP clients

How an MCP client starts the OAuth flow depends on where it runs. The [MCP server reference](mcp.md) covers connecting with an API key instead.

### Cloud agents

Add a custom connector with the URL `https://mcp.<base>/`. The person signs in at your IdP and approves the consent page once per connection.

A client that supports Client ID Metadata Documents identifies itself with one when the server advertises support, as Kazari does; others fall back to registration. claude.ai, for example, uses a metadata document.

### Agents on your machine

An agent configured with the URL and no `Authorization` header runs the same flow itself when you first use the server, usually with a loopback redirect. Claude Code, for example, signs in this way after this command:

```sh
claude mcp add --transport http kazari https://mcp.art.example.com/
```

With an `Authorization: Bearer kzk_...` header instead, the agent uses the API key and skips OAuth.

### Client registration

Kazari accepts only public clients: no client secret, `token_endpoint_auth_method: none`. It accepts both ways an MCP client identifies itself:

- **Dynamic Client Registration** (RFC 7591): `POST https://mcp.<base>/oauth/register` with `redirect_uris`, and optionally `client_name`, returns a `client_id` starting `dcr_`.
- **Client ID Metadata Documents**: a `client_id` that is an `https` URL names a JSON document that Kazari fetches, as [below](#client-id-metadata-documents). The server metadata advertises `client_id_metadata_document_supported: true`, and `authorization_response_iss_parameter_supported: true` for the [`iss` on every response](#the-oauth-flow).

Registering needs no credential, so Kazari limits what it keeps. A client that completes no grant is deleted a day after it registers, and at most 10,000 such clients exist at a time. At that limit a new client is refused until the [hourly cleanup](ops.md#scheduled-jobs) frees room: registration answers `503` with `temporarily_unavailable`, the authorize page for a new metadata document answers `503`, and Kazari logs `oauth: client limit reached`. Clients with a grant are not counted and keep working.

#### Client ID Metadata Documents

Kazari reads an [OAuth Client ID Metadata Document](https://datatracker.ietf.org/doc/draft-ietf-oauth-client-id-metadata-document/) as the draft describes it.

The `client_id` must be an `https` URL without user info or a fragment, at most 2 KiB long. It must not be Kazari's own issuer or MCP URL.

Kazari fetches the document with `Accept: application/json`, a 10 s timeout and no redirects, from public addresses only. Only a `200` answer with a JSON content type (`application/json` or a `+json` type) of at most 5 KiB counts. The document must:

- contain the same `client_id`, character for character, and `redirect_uris`.
- leave out `client_secret` and `client_secret_expires_at`.
- leave out `token_endpoint_auth_method`, or set it to `none`.
- include `authorization_code` in `grant_types` and `code` in `response_types`, where it lists them.

Kazari keeps a document for the `max-age` of its `Cache-Control` header less its `Age`, at least 5 minutes and at most 24 hours. Without a `max-age` it keeps it for an hour, and with `no-store` or `no-cache` for 5 minutes; `Expires` is not read. After that, the next authorization or token request fetches the document again:

- When the host cannot be reached, the fetch times out, or the answer is a `5xx` or `429`, Kazari goes on with the document it has and tries again 5 minutes later. For a client it has never fetched, the authorize page answers `503`.
- Any other failure refuses the client until a fetch succeeds: the authorize page says "Unknown application" and the token endpoint answers `401` with `invalid_client`. The client's grants stay, unless the document names another `client_id`: then Kazari revokes them and records `oauth.revoke` with `reason: client_metadata` in the [audit log](ops.md#audit-log).

The consent page names the host of such a client's `client_id`, and says so when the client returns only to loopback addresses.

#### Redirect URIs

Redirect URIs must be `https`, or `http` on `localhost`, `127.0.0.1` or `::1`, and at most 2 KiB long, both when registered and when requested. They must match a registered URI exactly, except that for loopback URIs the port is ignored (RFC 8252), since native clients pick a free port each time.

## Tokens, lifetimes and rotation

Each credential and session in the sign-in flows has a fixed lifetime:

| Item                    | Lifetime                       | Notes                                                        |
| ----------------------- | ------------------------------ | ------------------------------------------------------------ |
| Authorization request   | 10 minutes                     | The time a person has to sign in and approve                 |
| Authorization code      | 5 minutes                      | Single use; a second use fails                               |
| Access token            | `auth.tokens.access_ttl`       | Opaque, stored as a SHA-256 hash                             |
| Refresh token           | `auth.tokens.refresh_ttl`      | Rotated on every use                                         |
| API key                 | Until revoked, unless issued with an expiry | Up to `auth.tokens.max_key_ttl`, when that is set |
| Browser sign-in session | 12 hours                       | On the MCP host; ends sooner with the API key that opened it |
| View session            | Until its sign-in session ends | One per artifact host, on that host only; the account page and the dashboard each hold one too |
| Invite link             | `auth.local.invite_ttl`        | Single use; replaced by a newer one                          |
| Reset link              | `auth.local.reset_ttl`         | Single use; replaced by a newer one                          |
| Setup link              | 1 hour                         | Single use; works only while the instance has no user        |
| Sign-in code            | 1 minute                       | Single use, one host, bound to the browser's nonce cookie    |
| Nonce cookie            | 10 minutes                     | The time from opening a host's sign-in page to its callback  |
| Share link              | [Share link lifetime](configuration.md#share-link-lifetime) | Revocable                       |

The lifetimes named by a key are set under [`auth.tokens`](configuration.md#authtokens) and [`auth.local`](configuration.md#authlocal), with their defaults; the others are fixed in this version.

A connection has no fixed end. Each refresh returns a new access token and a new refresh token with a full lifetime, so a client that refreshes at least once every `auth.tokens.refresh_ttl` stays connected. A client that pauses for longer must sign in again.

Each refresh retires the old refresh token. Presenting a retired refresh token again revokes the whole chain, and the client must sign in again; this is what limits the damage of a stolen token. A refresh can narrow the scopes but never widen them.

A client that never receives the answer to a refresh holds only the retired token. For that case, a refresh token is accepted once more for [`auth.tokens.refresh_reuse_window`](configuration.md#authtokens) after it was retired: Kazari answers with another new pair in the same grant, and the client carries on. A second repeat, a repeat after the window, or a repeat once the newer token has been used revokes the chain as above. Kazari records that as `oauth.revoke` with `reason: refresh_replay` in the [audit log](ops.md#audit-log).

Tokens are checked against the user on every request. A disabled user's tokens stop working, scopes beyond the user's current role are dropped, and a grant [approved with an API key](#approving-with-an-api-key) needs that key to be active and takes its restriction. Nothing a person holds works while the [identity check](#checking-people-at-the-identity-provider) has them refused.

The `oauth-cleanup` job deletes expired requests, codes, tokens, browser sign-ins and sessions every hour ([scheduled jobs](ops.md#scheduled-jobs)).

## Checking people at the identity provider

Kazari asks the identity provider about a person only when they sign in. An app they connected then renews its tokens with Kazari alone, and an API key asks nobody, so a person who is deleted or disabled at the provider keeps both. The identity check closes that gap: once every interval, Kazari asks the provider to renew each person's sign-in, and cuts off the people it refuses until they sign in again.

By default, the check is off.

### Turning the check on

The check needs a key of its own, which encrypts what it keeps in the database. Generate one of at least 32 characters and put it in the environment file, beside the client secret:

```sh
openssl rand -hex 32    # the value for KAZARI_AUTH_OIDC_TOKEN_KEY in /etc/kazari/kazari.env
```

To check everyone once a day, set `auth.oidc.check_interval` and the key, then restart:

```yaml
auth:
  oidc:
    check_interval: 24h
    token_key: ${KAZARI_AUTH_OIDC_TOKEN_KEY}
```

Sign-in then also asks the provider for a refresh token, with the `offline_access` scope, and Kazari keeps the one of each person's latest sign-in with their identity, encrypted.

The `oidc-check` job runs on the schedule [scheduled jobs](ops.md#scheduled-jobs) gives. It redeems each token that nobody has signed in with or renewed for the interval, which is at least `1h`, and keeps the new one when the provider replaces it. A person is therefore asked about once every interval, counted from their own last sign-in.

What the provider needs depends on which it is:

- **Entra ID**: add the Microsoft Graph `offline_access` permission (delegated) under **API permissions**, and grant admin consent if your tenant requires it. Conditional Access applies to the renewal too, which comes from Kazari's server and not from the person's device.
- **Google**: nothing. Google refuses the `offline_access` scope, so Kazari sends `access_type=offline` with `prompt=consent` instead, and Google shows its consent screen at every sign-in while the check is on. Without the prompt, Google sends a refresh token only the first time a person signs in.
- **Other providers**: allow the client the `offline_access` scope and the refresh token grant.

> [!WARNING]
> A Conditional Access policy that Kazari's server cannot meet, such as one on location or on the device, can refuse everyone it covers at every check. Exclude Kazari from such a policy before turning the check on, or try the check first on an instance with few people.

Kazari encrypts each refresh token with AES-256-GCM before storing it, under a key derived from `token_key`, the issuer and the client ID. The database and its [backups](ops.md#taking-a-backup) therefore hold nothing the provider would take, as long as the key is kept apart from them.

### What a refusal does

When the provider refuses to renew a person's sign-in, Kazari does three things:

- It revokes their OAuth grants and ends their browser sessions, so every app they connected must sign in again.
- It stops everything else they hold from working: their API keys, every session and grant [approved with a key](#approving-with-an-api-key), and an approval of a new app that was still open.
- It records `user.update` by `scheduler` with `identity: refused` and the provider's reason in the [audit log](ops.md#audit-log), and logs a warning.

The account, the keys and the share links stay as they are. When the person signs in at the provider again, their keys work as before, and they connect their apps again. A person the provider no longer knows cannot do that, and stays cut off.

A provider refuses for more reasons than a deleted or disabled account: an administrator revoked the person's sessions, a policy such as an Entra Conditional Access sign-in frequency wants them to sign in again, or the provider limits how long a refresh token lives. It answers all of these alike, which is why a refusal is undone by signing in, and why the check leaves the account alone. To remove a person for good, [disable them](#revoking-everything-a-user-holds).

To see who was refused and why, read the audit log:

```sh
kazari admin audit --action user.update --since 24h
```

Until the person signs in again, `kazari admin users list` and the dashboard's People page give their state as `refused`, and `kazari admin users show jdoe` and their page in the dashboard add the time of the refusal.

### Changing the token key, the client or the provider

Keep `token_key` for as long as the check is on, and restore it with a backup. Rotating the `client_secret` does not touch it.

A refresh token encrypted with another key, or for another `client_id`, cannot be read, so nobody is asked about its person. After such a change, the job fails at every run with the handles of those people, until each has signed in again and Kazari holds a token under the new key. Nobody is cut off for it, and putting the old value back makes the tokens readable again.

For a person who does not sign in on their own, [revoke their grants](#revoking-one-clients-access), which sends their apps through the provider again.

If the provider gives the new client other subjects, as Entra does for a new app registration, unlink each person's old identity before they sign in again, the admins' too ([Changing the account a user signs in with](#changing-the-account-a-user-signs-in-with)).

After a change of `issuer`, the check asks only about identities of the new provider. The tokens of the old one are never sent anywhere.

A database restored from a backup holds the tokens of that day. A provider that has replaced one since refuses the old one, and that person signs in again.

### People the check does not reach

The check asks only about people whose refresh token Kazari holds. It leaves out three groups:

- People whose latest sign-in brought no refresh token, because it was before the check was turned on or the provider sent none, until their next sign-in. The job's log line counts them as `unchecked`.
- Users who never sign in at the provider, such as one an admin created to hold the keys of a build server.
- Disabled users, who hold nothing to revoke.

If `unchecked` stays above zero after everyone has signed in again, the provider sends no refresh tokens: check what it needs above.

### When the provider does not answer

A provider that cannot be reached, or that refuses the client secret, says nothing about anyone, so nobody is cut off. The job stops after three identities in a row without an answer, fails with the error, and asks again at its next run. `kazari admin jobs list` shows the error ([scheduled jobs](ops.md#scheduled-jobs)).

An error the provider gives for one request alone, such as `invalid_request`, cuts nobody off either. The job reports it, carries on with the next person and asks again at its next run.

### Turning the check off

To turn the check off, remove `check_interval` or set it to `0`, and restart. The people it refused are no longer shown as refused, and what they hold works again at once, except the grants and sessions it revoked: those people sign in again as after any refusal.

While the check is off, a sign-in keeps no refresh token. After turning it on again, a person is checked from their next sign-in. A person who has not signed in since holds the token from before, and a provider that has let it lapse in the meantime refuses it.

## Revoking access

Each kind of access ends in its own way.

### Revoking one client's access

Each grant is a chain of refresh tokens, and revoking it also revokes the access tokens issued from it. List a user's grants, then revoke one by its id:

```sh
kazari admin grants list jdoe
kazari admin grants revoke 17
```

The list shows each connection's client, scopes, last refresh and expiry. The id is the number in the `oauth:<id>` credential that the [audit log](ops.md#audit-log) records for every change the connection made, so a line there leads to the grant to revoke. The [admin API](api.md#grants) has the same two calls.

A grant approved with an API key also ends when that key is revoked. A person disconnects their own apps on the [account page](#the-account-page).

### Signing a person out everywhere

To end every browser session of a person, on every host, and leave their keys and connected apps alone:

```sh
kazari admin users sign-out jdoe
```

The audit log records it as `session.revoke`. The dashboard has the same on a person's page.

### Revoking everything a user holds

To cut off a user completely, disable them:

```sh
kazari admin users update jdoe --disable
```

This revokes their API keys, OAuth grants and every share link they created, ends their browser sessions and refuses their sign-ins. Links they gave to outside reviewers end too; a reviewer who still needs the page needs a new link from someone else. Enabling the user again restores none of them. [Disabling users](ops.md#disabling-users-and-revoking-access) covers revoking single API keys and handing over the user's pages.

### Revoking a share link

To end a share link, revoke it by its prefix. `kazari share list` shows the prefixes:

```sh
kazari share list q3-report
kazari share revoke q3-report ab2cd3ef
```

Agents do the same with the `revoke_share_link` tool.

### Removing someone at the identity provider

Removing the person from the IdP stops new sign-ins, but the apps they connected and their API keys keep working in Kazari. Disable the user in Kazari too.

With the [identity check](#checking-people-at-the-identity-provider) on, Kazari notices within `auth.oidc.check_interval` of the person's last sign-in or renewal, and cuts them off itself. Their account, keys and share links stay until you disable them.

## Troubleshooting

Each entry is named for what the person or the server shows.

### "This link no longer works"

An invite, reset or setup link was already used, was replaced by a newer one, was revoked or has expired. A link also stops working when its person sets or changes their password another way, or is disabled. The page looks the same for each. Make a new link: `kazari admin users invite <handle> --replace` for a person who never set a password, `kazari admin users reset-password <handle>` for one who did, or `kazari admin setup-link` on a fresh instance.

A setup link also stops working, with `404`, as soon as the instance has any user.

### "This page was open too long"

The form of an invite, reset or setup link, or the password form of a share link, was sent after its cookie expired: 15 minutes after the link was opened for the first three, 10 minutes for a share link, or less when the share link expired sooner. Nothing was changed and the link was not used. It still works unless it was used, replaced or revoked since, has expired, or is a setup link and the instance now has a user. Open the link again and send the form within the time it states.

### "Form already sent"

The form that makes a key on the account page was sent a second time, usually by reloading the page that showed the key. Nothing new was made, and the key from the first time keeps working. To make another key, open the account page and use the form there.

**Form expired** means the page was opened more than 12 hours earlier or before the server restarted. Open the account page again and send the form from there.

### "That name or password was not accepted."

The handle or email is unknown, the password is wrong, the account has no password yet or the user is disabled. The page gives one answer for all four. `kazari admin users show <handle>` says whether the user has a password, has an invite waiting or is disabled.

### "Too many attempts. Try again in ... seconds."

Sign-ins with a wrong password came shortly before. Three counts can ask for the wait:

- More than three for this account from this address. Only this address waits, and the account's sign-ins from other addresses carry on.
- More than ten from this address, whatever the account.
- More than thirty for this account within 15 minutes of the first, from every address together. Then every address waits. One address never reaches thirty in that time, so this takes wrong passwords from several addresses at once.

The wait starts at a second, doubles with each further failure and is never more than a minute. It ends by itself. A sign-in with the right password clears the first count for the address it came from. The second count starts afresh after 15 minutes with no wrong password from the address, and the third 15 minutes after its first wrong password. IPv6 clients are counted by their `/64`.

The account page counts wrong current passwords and wrong recovery codes the same way, except that its first two counts ask for a wait after more than five.

### "Sign-in is temporarily unavailable"

Kazari has not reached the identity provider since it started, and the log has `identity provider unreachable` with the reason. The issuer is unreachable from the server, or its discovery document names a different issuer. Run `sudo kazari check`, whose `oidc` line says which; then fetch `<issuer>/.well-known/openid-configuration` from the server and copy its `issuer` value exactly, trailing slash included. For Entra, use the tenant ID, not `common`.

Kazari retries on the `oidc-discovery` job's schedule and logs `identity provider reached` once it succeeds; `kazari admin jobs run oidc-discovery` tries at once.

### "Sign-in failed: The identity provider's response could not be verified."

The code exchange or the ID token check failed, and the log line `oauth: identity provider exchange` says why. The usual causes:

- a wrong or expired client secret;
- a redirect URI at the IdP that is not exactly `https://mcp.<base>/oauth/callback`;
- a server clock out of sync (check NTP).

### "No access ... Ask your administrator for access."

The person signed in, but the [provisioning policy](#provisioning-policy) did not admit them. The log line `signin: identity not admitted` records the issuer, subject and email. Check, in order:

1. Is the email present at all? For Entra, add the `email` optional claim, or make `preferred_username` an address.
2. Is it verified? For Google, check that the account is a Workspace account of that domain.
3. Is its domain in `allowed_domains`, or the address in `admin_emails`?
4. Is `auto_provision` on, is the address in `admin_emails`, or does an admin-created user have that email?
5. Is the user disabled?
6. Does the user already hold an identity of this provider under another subject? `kazari admin identities list jdoe` shows it. Unlink it, on the server's host if no admin can sign in ([Changing the account a user signs in with](#changing-the-account-a-user-signs-in-with)).

### "Sign-in expired."

The ten-minute window passed, or the browser did not send the `__Host-kazari_oauth` cookie back. Cookies can be blocked, or a plain-HTTP instance can have `external_scheme` not set to `http`, so the cookie was marked `Secure`. Start again from the client.

### "Request rejected."

The consent form was posted from somewhere other than the consent page, or without the matching cookie. Somewhere else means a different origin, or `Sec-Fetch-Site` other than `same-origin`. Start again from the client.

### A members page keeps redirecting to sign-in

The browser does not keep the `__Host-kazari_view` cookie. Usually Kazari is served over plain HTTP while `external_scheme` is `https`, so the cookie is `Secure` and the browser drops it. Otherwise, cookies are blocked for the instance's domain. The browser stops after about twenty redirects.

### "Sign-in failed" on `/.kazari/callback`

The code expired (it lives a minute) or was already used (a reload of the callback URL). Open the page again.

### "Sign-in took too long"

The browser came back from the sign-in page without the nonce cookie: more than ten minutes passed after the page, the account page or the dashboard sent it there, or the sign-in began in another browser. If the person did sign in, that sign-in on the MCP host still holds, so opening the page again signs the browser in without asking for the password.

If every sign-in ends on this page, the browser never keeps the nonce cookie. Cookies can be blocked for the instance's domain, or Kazari can be served over plain HTTP while `external_scheme` is `https`, so the cookie is `Secure` and the browser drops it.

### "Unknown application."

The `client_id` is neither registered nor a fetchable metadata document that meets the [rules](#client-id-metadata-documents). The page and the log line `oauth: client metadata fetch failed` give the reason.

### "Try again later."

The client's metadata document could not be fetched for now: its host cannot be reached, the fetch timed out, or the host answered `5xx` or `429`. The log line `oauth: client metadata fetch failed` gives the reason. The same title appears while Kazari holds the most [clients without a grant](#client-registration).

### "Invalid redirect address."

The client asked to return to a URI it did not register.

### `401` from an API key that is neither revoked nor expired

With the [identity check](#checking-people-at-the-identity-provider) on, the identity provider refused to renew the sign-in of the key's owner. `kazari admin users list` then gives the owner's state as `refused`, and the audit log holds the provider's reason under `user.update`. The key works again once the person signs in at the provider.

If the key belongs to a build server, give it to a user who does not sign in at the provider ([people the check does not reach](#people-the-check-does-not-reach)).

### `invalid_grant` from the token endpoint

The code was already used or has expired, or the PKCE verifier does not match. For a refresh, the refresh token was rotated, revoked or expired, belongs to a disabled user or to one the [identity check](#checking-people-at-the-identity-provider) cut off, or belongs to a grant whose API key has expired or been revoked. The client must start the flow again.

If a client that runs unattended meets this after a pause, compare the pause with `auth.tokens.refresh_ttl`. If the audit log shows `oauth.revoke` with `reason: refresh_replay`, the client sent a retired refresh token outside the [reuse window](#tokens-lifetimes-and-rotation).
