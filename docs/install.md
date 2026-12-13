# Installing Kazari

This guide takes a fresh server to a first published page. It covers the DNS records, setting up with `kazari init`, running Kazari with Docker Compose, from a package or from the binary, the preflight check, the first admin and a key, and a first publish. To try Kazari on your own machine first, the [quick start](quickstart.md) needs none of this.

The examples use `art.example.com` as the base domain. Replace it with yours: Kazari refuses to start while `base_domain` or `tls.email` is under `example.com`, `example.org` or `example.net`.

## Choosing how to run it

Every way of running Kazari uses the same two files: `kazari.yaml`, which names the domain and the DNS provider, and a dotenv file with the secrets. On a Linux host with systemd, `kazari init` writes both from a few answers and starts the service, so most hosts start there. Pick the path that fits the host:

| Path                                                  | Best for                                                     | Upgrade                                     |
| ----------------------------------------------------- | ------------------------------------------------------------ | ------------------------------------------- |
| [`kazari init`](#setting-up-with-kazari-init)         | A Linux host with systemd, after the package or the install script | As for the package or the binary      |
| [Docker Compose](#running-with-docker-compose)        | Any Linux host with Docker                                   | `docker compose pull && docker compose up -d` |
| [Package](#installing-the-package)                    | Debian, Ubuntu, Fedora, RHEL and their relatives             | Install the next `.deb` or `.rpm`           |
| [Binary](#installing-the-binary)                      | Other Linux distributions, macOS, or no package manager      | Run the install script again               |
| [Behind your own proxy](#running-behind-a-reverse-proxy) | A Caddy, nginx or Traefik that already holds the certificate | Any of the above, in proxy mode          |

Except behind a proxy, Kazari obtains the wildcard certificate itself through the DNS provider's API, or answers the challenge itself with `self`. Behind a proxy, the proxy holds the certificate and Kazari serves plain HTTP.

## Before you start

You need:

- **A domain used only for Kazari.** Every artifact becomes a subdomain of it, so nothing else should live under `art.example.com`.
- **Two DNS records** pointing at the host, and the matching `AAAA` records only if the host really has IPv6:

  ```text
  art.example.com.      A     203.0.113.10
  *.art.example.com.    A     203.0.113.10
  ```

  The wildcard covers `api.`, `mcp.`, `admin.`, every `<slug>.` and every `<slug>--v<N>.` host. [DNS records](certificates.md#dns-records) explains the records and their pitfalls.
- **An API token for the DNS provider, or one NS record**, which is how a wildcard certificate is obtained from Let's Encrypt. Kazari works with the APIs of the [providers](certificates.md#providers) it lists. With any DNS host, it can instead answer the challenge itself on port 53, behind one NS record and with no token ([answering the challenge without a token](certificates.md#answering-the-challenge-without-a-token)). Behind your own proxy you need neither.
- **Ports 80 and 443** reachable, or a reverse proxy in front. With `tls.dns_provider: self`, port 53 on UDP and TCP as well.
- **A supported platform**: Linux on amd64 or arm64, or macOS on arm64. Kazari needs no CGO and no external database. Windows has a build of the client only ([installing on Windows](cli.md#installing-on-windows)).

## Setting up with `kazari init`

`kazari init` asks for the base domain and the DNS provider, writes `/etc/kazari/kazari.yaml` and `/etc/kazari/kazari.env`, runs the [preflight check](#checking-the-setup), and installs and starts the service under systemd. It needs the binary first: install the [package](#installing-the-package) or run the [install script](#with-the-install-script), both of which end by naming this step.

To set up the server, run:

```sh
sudo kazari init
```

It asks for:

- **The base domain**, such as `art.example.com`. Kazari refuses the `example.com` placeholders.
- **An email address** for Let's Encrypt's notices about the certificate. Press Enter to leave it out.
- **The DNS provider**, `cloudflare` by default, or `self` to answer the challenge on port 53 with any DNS host ([providers](certificates.md#providers)).
- **The provider's token**, which it reads without showing it, and any other key the provider needs, such as Namecheap's API user.
- **Whether to install and start the service.** It asks only when run as root with the default configuration path.

It writes the token to `kazari.env`, readable by root alone, and refers to it from `kazari.yaml`, which the service's user must be able to read. Then it prints the checks, as `kazari check` does, and the next steps. Go on to [creating the first admin](#creating-the-first-admin).

### When a check fails

If a check fails, `kazari init` exits with status 1 and leaves the files in place. It enables the service but does not start it. Correct what the `fail` line names, in `kazari.yaml` or `kazari.env`, then check again and start the service:

```sh
sudo kazari check
sudo systemctl start kazari
```

With `tls.dns_provider: self`, the `dns challenge` check fails until the NS record exists, so add the record and open port 53 first ([answering the challenge without a token](certificates.md#answering-the-challenge-without-a-token)). Before the DNS records exist at all, `--no-check` skips every check except the configuration's.

### Answering from flags

To set up a server from cloud-init or a script, give the answers as flags and the token in `KAZARI_TLS_DNS_API_TOKEN`, which keeps it off the command line. `kazari init` asks nothing when standard input is not a terminal, or with `--yes`. As root, such as in cloud-init's `runcmd`, run:

```sh
export KAZARI_TLS_DNS_API_TOKEN="$(cat /root/dns-token)"
kazari init --yes --base-domain art.example.com --email ops@example.com \
  --dns-provider cloudflare --systemd
```

An answer that is missing or invalid stops it with status 2 before it writes anything, and the message names the flag that gives the answer. [`kazari init`](cli.md#init) in the CLI reference lists every flag.

### Running it again

To change an answer, such as the DNS provider after a failed check, run `kazari init` again. It replaces the files a package installed and the files it wrote itself, as long as nobody has edited them since.

A file you edited stays as it is: `kazari init` refuses to run until you either keep the file and run `kazari check`, or add `--force` to replace it.

## Running with Docker Compose

The Compose file runs the published image with the two configuration files beside it. In an empty directory, fetch the three files:

```sh
curl -fsSLO https://kazari.io/deploy/compose.yml
curl -fsSLO https://kazari.io/deploy/kazari.yaml
curl -fsSL https://kazari.io/deploy/kazari.env.example -o .env
```

Edit `kazari.yaml` with your domain and DNS provider, and put the provider's token in `.env`. With `tls.dns_provider: self` there is no token: add the [NS record](certificates.md#adding-the-ns-record) and uncomment the two port 53 lines in `compose.yml` instead ([running in Docker](certificates.md#running-in-docker)). Then start Kazari:

```sh
docker compose up -d
docker compose logs -f
```

The log shows `kazari started`, then `serving` with the addresses, then the setup link for the first admin and a `no users yet` line, and within a minute `certificate obtained` for `*.art.example.com`. Compose waits for the health check, which asks the server over its socket.

To check the DNS records and the token from inside the running container, run the [preflight check](#checking-the-setup):

```sh
docker compose exec kazari kazari check
```

Inside a container the `dns` lines cannot compare the records with the host's addresses, and say so instead: check that they show the host's public address.

The container keeps its data in the volume `kazari_data`. Go on to [creating the first admin](#creating-the-first-admin); the sections below pin a version, verify the image and run it without Compose.

### The image

Each release publishes an image at `ghcr.io/peterbooker/kazari`, built from the same binary as the archives and the packages. Anyone can pull it, without a GitHub account, and its [package page](https://github.com/PeterBooker/kazari/pkgs/container/kazari) lists every version.

The facts a deployment needs are:

| Item          | Value                                                                                              |
| ------------- | -------------------------------------------------------------------------------------------------- |
| Platforms     | `linux/amd64` and `linux/arm64`, under one tag                                                     |
| Tags          | each release version, such as `1.5.0`; `1.5` and `1` for the newest release of that line; `latest` for the newest of all ([which to follow](#pinning-a-version)) |
| Base          | distroless `static-debian13` (`static-debian12` up to 0.8.0), with no shell and no package manager |
| User          | `nonroot`, UID 65532                                                                               |
| Entrypoint    | `kazari`, with `serve` as the default command                                                      |
| Configuration | `/etc/kazari/kazari.yaml` when mounted, else the `KAZARI_*` environment                            |
| Data          | the volume `/var/lib/kazari`                                                                       |
| Ports         | 80 and 443                                                                                         |

The entrypoint is `kazari`, so the words after the image name are a Kazari command. To print the version an image holds, run:

```sh
docker run --rm ghcr.io/peterbooker/kazari:0.8.0 version
```

The image has no shell, so `docker exec kazari sh` fails. Run `kazari` itself instead, as the admin commands in this guide do.

### Pinning a version

By default the Compose file runs `latest`, which moves to the newest release whenever you pull, a new major version included. To choose how far a pull may move, set `KAZARI_VERSION` in `.env` to one of the tags:

| Tag      | Moves to                                                     |
| -------- | ------------------------------------------------------------ |
| `1`      | Every 1.x release: new features and fixes                    |
| `1.5`    | Patch releases of 1.5 only: fixes                            |
| `1.5.0`  | Nothing: that release for good                               |
| `latest` | Every release, a new major version included                  |

A 1.x release keeps what [CHANGELOG.md](https://github.com/PeterBooker/kazari/blob/main/CHANGELOG.md) promises to keep stable until a major release. A minor release can still ask for a step in its **Upgrading** notes, and migrations only go forward, so read the notes and [back up](ops.md#upgrading) before you pull. Pre-releases move none of these tags. Releases up to 1.4.0 have only their version tag and `latest`.

To follow the 1.x releases:

```sh
KAZARI_VERSION=1
```

To decide when every upgrade happens, pin a release instead, such as the newest on the [releases page](https://github.com/PeterBooker/kazari/releases):

```sh
KAZARI_VERSION=0.8.0
```

A tag can be pushed again, but a digest names one image for good. To pin the exact image you [verified](#verifying-the-image), add its digest after the version:

```sh
KAZARI_VERSION=0.8.0@sha256:0a687fe48ccdff25b5c42c61086de0d2a73cd6fb22a6d9fa9be1ab5eeeed32a8
```

Docker then pulls that digest and ignores the tag. [Upgrading under Docker Compose](ops.md#upgrading-under-docker-compose) moves a pinned instance to the next release.

### Verifying the image

The release workflow signs every image with keyless [cosign](https://docs.sigstore.dev/cosign/system_config/installation/), as it signs the checksums of the archives. To check that an image came from that workflow, run:

```sh
cosign verify ghcr.io/peterbooker/kazari:0.8.0 \
  --certificate-identity-regexp '^https://github.com/PeterBooker/kazari/\.github/workflows/release\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

It lists the checks it performed and prints the signed image's `docker-manifest-digest`, the digest to pin. Any error means the image is not one Kazari released.

Each image also carries an SBOM for each platform. To read the one for amd64, run:

```sh
docker buildx imagetools inspect ghcr.io/peterbooker/kazari:0.8.0 \
  --format '{{ json (index .SBOM "linux/amd64").SPDX }}'
```

### Running without Compose

To run the image with `docker run`, pass what the Compose file sets up: the ports, the configuration file, the data volume and the secrets. In the directory that holds `kazari.yaml` and `.env`, run:

```sh
docker run -d --name kazari --restart unless-stopped \
  -p 80:80 -p 443:443 \
  -v "$PWD/kazari.yaml:/etc/kazari/kazari.yaml:ro" \
  -v kazari_data:/var/lib/kazari \
  --env-file .env \
  ghcr.io/peterbooker/kazari:0.8.0
```

The log, from `docker logs -f kazari`, shows the same lines as under Compose. Wherever this guide runs `docker compose exec kazari kazari`, run `docker exec kazari kazari` instead.

Images after 0.8.0 check the server's health themselves, with `kazari admin health` every 30 seconds, so `docker ps` shows a container started this way as `healthy` too. In 0.8.0 and earlier only the Compose file checks it: `docker run --health-cmd` needs a shell, which the image lacks.

## Installing the package

Each release carries `.deb` and `.rpm` packages for amd64 and arm64. They install the binary at `/usr/bin/kazari`, the systemd unit, the two configuration files under `/etc/kazari`, which upgrades leave alone, and the reference files under `/usr/share/doc/kazari`. Download the package for your platform from the [releases page](https://github.com/PeterBooker/kazari/releases) and install it:

```sh
sudo apt install ./kazari_<version>_amd64.deb      # Debian and Ubuntu
sudo dnf install ./kazari-<version>.x86_64.rpm     # Fedora and RHEL
```

The package prints one next step, `sudo kazari init`, which writes both files and starts the service ([setting up with `kazari init`](#setting-up-with-kazari-init)). To set them up by hand instead, edit `/etc/kazari/kazari.yaml` with your domain and DNS provider, put the provider's token in `/etc/kazari/kazari.env`, or with `tls.dns_provider: self` add the [NS record](certificates.md#adding-the-ns-record) instead, then check and start:

```sh
sudo kazari check
sudo systemctl enable --now kazari
journalctl -u kazari -f
```

`kazari check` reports on the configuration, the DNS records, the token and the ports before anything runs ([checking the setup](#checking-the-setup)). The log then shows the same lines as under Compose. Go on to [creating the first admin](#creating-the-first-admin).

## Installing the binary

The binary is the server and the client in one. Install it with the script, or by hand with the release verified, then set it up under systemd.

### With the install script

The script installs the latest release into `/usr/local/bin`, after checking the download against the release's `checksums.txt`:

```sh
curl -fsSL https://kazari.io/install.sh | sh
```

It prints the installed version and the next step on a server, `sudo kazari init` ([setting up with `kazari init`](#setting-up-with-kazari-init)). To install a particular release or into another directory, set `KAZARI_VERSION` or `KAZARI_BINDIR` before `sh`. To read the script first, open <https://kazari.io/install.sh>.

For a laptop running Windows, the client comes as a zip ([installing on Windows](cli.md#installing-on-windows)).

### By hand, verifying the release

Each release on GitHub carries archives named `kazari_<version>_<os>_<arch>.tar.gz`, each holding the binary and the files in `deploy/`, a zip of the Windows client, with an SBOM each, a `checksums.txt`, and `checksums.txt.sigstore.json`, a Sigstore bundle signed with keyless cosign. Set `VERSION` to the release you want, the newest on the [releases page](https://github.com/PeterBooker/kazari/releases) unless you have a reason, then download the archive, the checksums and their signature:

```sh
VERSION=<version>
curl -LO https://github.com/PeterBooker/kazari/releases/download/$VERSION/kazari_${VERSION}_linux_amd64.tar.gz
curl -LO https://github.com/PeterBooker/kazari/releases/download/$VERSION/checksums.txt
curl -LO https://github.com/PeterBooker/kazari/releases/download/$VERSION/checksums.txt.sigstore.json
```

Verify the signature of the checksums, then the archive against them:

```sh
cosign verify-blob checksums.txt \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp '^https://github.com/PeterBooker/kazari/\.github/workflows/release\.yml@' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

sha256sum --check --ignore-missing checksums.txt
```

`sha256sum` prints the archive's name followed by `OK`.

Releases after 0.6.1 also record a build provenance attestation for each file, which names the workflow run that built it. To check the archive's with the [GitHub CLI](https://cli.github.com/), run:

```sh
gh attestation verify kazari_${VERSION}_linux_amd64.tar.gz --repo PeterBooker/kazari
```

Unpack the archive and install the binary:

```sh
tar -xzf kazari_${VERSION}_linux_amd64.tar.gz
sudo install -m 0755 kazari /usr/local/bin/kazari
kazari version
```

### Running under systemd

The unit runs the server as a confined, unprivileged user. `sudo kazari init` installs it with the two configuration files ([setting up with `kazari init`](#setting-up-with-kazari-init)). To put them in place by hand instead, from the archive's `deploy/` directory or from the site, run:

```sh
sudo mkdir -p /etc/kazari
sudo curl -fsSL https://kazari.io/deploy/kazari.yaml -o /etc/kazari/kazari.yaml
sudo curl -fsSL https://kazari.io/deploy/kazari.env.example -o /etc/kazari/kazari.env
sudo chmod 0600 /etc/kazari/kazari.env
sudo curl -fsSL https://kazari.io/deploy/kazari.service -o /etc/systemd/system/kazari.service
```

Edit `/etc/kazari/kazari.yaml` with your domain and DNS provider, and put the provider's token in `/etc/kazari/kazari.env`, or with `tls.dns_provider: self` add the [NS record](certificates.md#adding-the-ns-record) instead. Then check, enable and start the service:

```sh
sudo kazari check
sudo systemctl daemon-reload
sudo systemctl enable --now kazari
journalctl -u kazari -f
```

The unit does these things:

- `ExecStart=kazari serve --config /etc/kazari/kazari.yaml` starts the server, finding the binary in `/usr/local/bin` or `/usr/bin`.
- `Restart=on-failure` with `RestartSec=10s` restarts it after a failure, and `StartLimitIntervalSec=0` keeps doing so through a long outage instead of giving up.
- `EnvironmentFile=/etc/kazari/kazari.env` supplies the secrets. systemd reads it as root before dropping privileges, so mode `0600` is right. `sudo kazari check` and `sudo kazari admin` read the same file, because it sits beside `kazari.yaml`.
- `DynamicUser=yes` runs it as a transient unprivileged user. `StateDirectory=kazari` gives that user `/var/lib/kazari` (stored under `/var/lib/private/kazari`), the default `data_dir`.
- `AmbientCapabilities=CAP_NET_BIND_SERVICE` lets it bind ports 80 and 443 without root.
- `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateTmp=yes` and a system-call filter confine it to its state directory and `/tmp`.

Because the service user is dynamic, `/etc/kazari/kazari.yaml` must be world-readable (`0644`). That is one more reason to keep secrets in the environment file.

## Running behind a reverse proxy

If something else already terminates TLS on the host, run Kazari in *proxy mode*. It then serves plain HTTP on `listen.http` only, and takes the client IP from the header [`listen.client_ip_header`](configuration.md#listen) names.

Turn on proxy mode and bind the plain listener to the loopback address, in place of the `tls` section:

```yaml
base_domain: art.example.com

listen:
  proxy_mode: true
  http: "127.0.0.1:8080"
```

`listen.http` takes `host:port`: a bare `8080` fails validation. `kazari check` warns when the address is reachable from other networks.

In proxy mode Kazari needs no DNS provider token. Public URLs still use `https`, as [`external_scheme`](configuration.md#top-level) says. The proxy must hold a certificate for `art.example.com` and `*.art.example.com` and forward every host to Kazari with the `Host` header intact; [proxy examples](certificates.md#proxy-examples) has Caddy, nginx and Traefik configurations.

The `Caddyfile` in `deploy/` and the Caddy and nginx examples set the header Kazari reads by default. A proxy that only appends to `X-Forwarded-For`, such as a load balancer, needs `client_ip_header: X-Forwarded-For` under `listen` ([`listen`](configuration.md#listen)).

> [!WARNING]
> Use proxy mode behind exactly one proxy, and do not expose the plain port. A client that reaches the port directly can set the header Kazari reads and pick its own IP. Behind a chain of two proxies, such as a CDN and then a proxy, the per-IP limits apply to the outer proxy's address.

## Checking the setup

`kazari check` reads the configuration as `serve` would and reports on what the first start depends on, so a wrong record or a token without permission shows up before Let's Encrypt is asked. Run it on the server, before and after starting:

```sh
sudo kazari check
```

It prints one line per check and a summary:

```text
config       ok    /etc/kazari/kazari.yaml with /etc/kazari/kazari.env, base domain art.example.com, mode acme via cloudflare, data in /var/lib/kazari
data_dir     ok    /var/lib/kazari is writable
dns          ok    art.example.com -> 203.0.113.10 (this host)
dns          ok    api.art.example.com -> 203.0.113.10 (this host)
dns          ok    check-7f3a9c01.art.example.com -> 203.0.113.10 (this host)
dns token    ok    cloudflare wrote and removed a TXT record in zone example.com.
ports        ok    :443 is free
ports        ok    :80 is free
admin socket ok    /var/lib/kazari/admin.sock (no server listening yet)
metrics      skip  /metrics is not served on admin.art.example.com until telemetry.metrics.token is set, or scrape admin.listen on a private address
dashboard    ok    https://admin.art.example.com
telemetry    skip  no OTLP endpoint is set; nothing is exported

all checks passed
```

The first line names the configuration file and the dotenv files read. An `override` line after it names each key a `KAZARI_*` variable set, and an `env file` warning names a variable that changed nothing ([the `.env` file](configuration.md#the-env-file)).

The random host proves the wildcard record works. When Kazari cannot list the host's addresses, as inside a container, the `dns` lines say so instead of comparing: check that they show the host's public address. The token check writes a `_kazari-check` TXT record through the provider's API and removes it again, which is what issuance does; when the provider refuses, the line says what the token lacks. With `tls.dns_provider: self`, a `dns challenge` line replaces the token check: it follows the NS record to this server and fetches a test name through the system's resolvers, and writes nothing. With `tls.mode: files`, a `cert files` line opens both files and names what the certificate covers and when it expires. With `auth.oidc`, an `oidc` line fetches the provider's discovery document.

A `warn` line is worth reading but does not stop you: a host behind NAT or a proxy resolves to another address, and a port is in use while Kazari runs. The `dashboard` line names the address a browser uses for the [dashboard](dashboard.md), and warns when `admin.listen` is set without `admin.public_url`. A `fail` line exits with status 1; an invalid configuration exits with status 2 and lists every problem.

Once the server runs, `kazari admin ready` repeats the checks that still apply and adds the certificate and the disk ([checking readiness](ops.md#checking-readiness)).

## Creating the first admin

A fresh instance has no users. How the first admin comes to exist depends on how people sign in to the instance.

### With the setup link

By default, an instance signs people in with [built-in accounts](identity.md#built-in-accounts), and a fresh one prints a setup link when it starts:

```text
Kazari has no users yet. Open this link to create the first admin:

    https://art.example.com/account/setup?token=kzl_...

It works once, until 14:05 UTC. For a fresh one run: kazari admin setup-link
```

The link is written to standard error, beside the log and not as a log record. It shows in `journalctl -u kazari` and `docker compose logs`, and is not among the logs Kazari exports over OTLP.

Open the link in a browser. The page asks for a handle, an optional name and email, and a password at least [`auth.local.min_password_length`](configuration.md#authlocal) long. It creates the admin, asks you to continue as the new handle, then signs you in and opens your [account page](identity.md#the-account-page), with the connector address for your agent and a link to the [dashboard](dashboard.md). The dashboard opens with the same sign-in, without a second password.

The link works once, for the [setup link's lifetime](identity.md#tokens-lifetimes-and-rotation), and only while the instance has no user.

Each host answers a browser at its root with a page of its own: `https://art.example.com/` links to sign-in, the account page and the dashboard, and shows the connector address; `https://mcp.art.example.com/` says it is the connector address, to paste into an agent; `https://api.art.example.com/` says it is the API address, for scripts and the command line. If it has lapsed, or the log is out of reach, print a fresh one on the server:

```sh
sudo kazari admin setup-link
docker compose exec kazari kazari admin setup-link     # under Compose
```

From the dashboard, invite everyone else ([inviting a person](identity.md#inviting-a-person)). To publish from the command line or connect an agent with a key, issue yourself one on your [account page](identity.md#the-account-page), `https://art.example.com/account/`, or on the server:

```sh
sudo kazari admin keys issue peter --label laptop        # prints kzk_... once
```

The key is shown exactly once, so copy it now. A key issued without `--scopes` carries the member scopes (`artifacts:read`, `artifacts:write`, `artifacts:share`, `artifacts:review`, `artifacts:delete`) and acts as a member, even for an admin user.

### With an identity provider

With an `auth.oidc` section, people sign in at your identity provider and no setup link is printed. List your own address under `admin_emails`, and your first sign-in creates your user as an admin, whatever `allowed_domains` says ([provisioning policy](identity.md#provisioning-policy)):

```yaml
auth:
  oidc:
    admin_emails: [peter@example.com]
```

[Connecting an identity provider](identity.md#connecting-an-identity-provider) has the rest of the section.

### With two commands

On any instance, the first admin can also be created on the server, where the `kazari` command reaches the admin API over a Unix socket in the data directory and needs no token. This is the only way on an instance with `auth.local.enabled: false` and no identity provider. Under systemd, run it as root:

```sh
sudo kazari admin users create peter --email peter@example.com --role admin
sudo kazari admin keys issue peter --label laptop        # prints kzk_... once
```

Under Compose, the same commands run inside the container:

```sh
docker compose exec kazari kazari admin users create peter --email peter@example.com --role admin
docker compose exec kazari kazari admin keys issue peter --label laptop
```

On an instance with built-in accounts, a user created this way has no password until you give them a reset link with `kazari admin users reset-password peter`.

### Administering from another machine

To run admin commands from your laptop, issue the admin user a key that also holds the `admin` scope, and point the CLI at the admin host with it:

```sh
sudo kazari admin keys issue peter --label admin --scopes artifacts:read,artifacts:write,artifacts:share,artifacts:review,artifacts:delete,admin
```

```sh
export KAZARI_ADMIN_URL=https://admin.art.example.com KAZARI_ADMIN_TOKEN=kzk_...
kazari admin users list
```

An instance can also accept a fixed admin token, `KAZARI_AUTH_ADMIN_TOKEN` in the dotenv file, for scripts that run before any user exists; [the admin token](configuration.md#the-admin-token) covers it. If you set `admin.listen`, the admin host is served only on that address. A remote CLI then reaches it through an SSH tunnel, and the dashboard needs `admin.public_url` ([reaching the dashboard](dashboard.md#reaching-the-dashboard)).

## Verifying with a first publish

Publish a one-page site with your key to check the whole path, from the API to the wildcard certificate:

```sh
export KAZARI_URL=https://api.art.example.com
export KAZARI_TOKEN=kzk_...

mkdir -p site && echo '<!doctype html><title>Hello</title><h1>Hello</h1>' > site/index.html
kazari me
kazari publish ./site --slug hello        # prints https://hello.art.example.com/
curl -sI https://hello.art.example.com/
```

The `curl` shows the published page's response headers, served under the wildcard certificate. If the handshake fails, the certificate has not been issued yet: [the certificate is not issued](certificates.md#the-certificate-is-not-issued) says where to look.

## Next steps

- [MCP server](mcp.md): connect your agent to the instance.
- [Dashboard](dashboard.md): run the instance day to day from a browser.
- [Sign-in and identity](identity.md): invite people to built-in accounts, or let them sign in with their organisation account through an identity provider.
- [DNS and certificates](certificates.md): the records, the providers, other providers and proxy configurations.
- [Configuration](configuration.md): every key, its default and how to set it from the environment.
- [Operations](ops.md): backups, upgrades, logs, metrics and troubleshooting.
