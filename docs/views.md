# Page views

Kazari counts how often each page is opened in a browser, so the owner of a page can see whether anyone read it, and whether a client opened the share link they were sent. Counting happens on the server: there is no script, pixel or cookie on the page. This page explains what counts, what is kept, who sees it and how to read the numbers through the dashboard, the account pages, the command line, the API and MCP.

Analytics is on by default. [`analytics`](configuration.md#analytics) holds its settings.

## How counting works

A *view* is one page loaded into a browser tab. A *daily visitor* is one browser on one page on one day: Kazari tells browsers apart by a hash of the IP address and the user agent under a key that is replaced at midnight. Someone who opens a page on three days is three daily visitors of it, and someone who opens two pages on one day is a daily visitor of each.

Views add up in memory, and the `views-flush` job writes them to the database once a minute in one transaction, so serving a page costs no database work. A new view shows within a minute or two.

The dashboard's overview also shows *visitors of the instance*: each browser once a day, whichever pages it opened. Days counted before 1.2 have no such count, so the overview adds up the pages' daily visitors for them instead.

### What counts as a view

A view is a `GET` for an HTML file of an artifact, or for a [Markdown file](api.md#markdown-files) sent as a page, on its own address or a version's, that loads a page into a browser tab. These count too:

- a revalidation that ends in `304 Not Modified`, which is a browser showing the page again from its cache;
- a page with [review](review.md) on, which carries the comment layer;
- a page on a version's address, such as `https://q3-report--v3.art.example.com/`.

These do not count:

- scripts, styles, images and every other file that is not HTML;
- a page in a frame, a fetch from a script, a `HEAD` or a range request;
- a prefetch or prerender that a browser makes before anyone clicks;
- a request whose user agent names a crawler, a link preview, an AI assistant fetching for a user or a command-line client, or names nothing;
- a request that an [API key](identity.md#opening-a-page-with-an-api-key) opened, which is a tool's and counts as `bot`.

A mail scanner that opens links in a real browser looks like a person and counts. The `kazari_views_requests_total` metric shows how many requests each rule left out.

### Pages that must be asked for again

A view is counted when the browser asks the server for the page, so Kazari makes every page revalidate while analytics is on. A page on a version's address, which is otherwise cached for good with `immutable`, is sent with `no-cache` instead. The ETag stays the same, so a repeat load costs a `304` and no body. Scripts, styles and images keep `immutable`.

For the same reason, a version's [`_headers`](api.md#response-headers) cannot let a browser keep an HTML page. Kazari drops `max-age`, `s-maxage`, `immutable` and the `stale-` directives from a page's `Cache-Control` and adds `no-cache`. It keeps `no-store` and `private`.

A single-page app is counted when its page is loaded. A change of route inside the app makes no request and is not counted.

### CDNs and caches in front of Kazari

A cache in front of the server that answers for it hides the views it answers. Configure a CDN to pass HTML through, or to revalidate it on every request. Kazari already sends HTML with `no-cache`, which a cache that follows the standard honours.

## What is kept

Kazari stores daily totals and nothing finer. For each page and day it keeps:

- the views, the daily visitors, and how many views came from members and through share links;
- the views of each file;
- the views and daily visitors through each share link;
- the views of each version;
- the views from each referring site, with [`analytics.referrers`](configuration.md#analytics) on;
- the visitors of the instance, once a day.

It keeps no request log, IP address or user agent. To carry a day's visitors across a restart, it stores the day's key and, for each page, share link and the instance, a *sketch* of the day's visitors: at most 32 bits of each visitor's hash, and past 4,096 visitors a fixed 16 KB that estimates their number with a standard error of about 0.8%. At the first flush after midnight the key and the sketches are deleted and the counts remain, so a visitor cannot be followed from one day to the next. A server that was down at midnight deletes them when it starts, with analytics on or off.

While a day's key is stored, someone who holds the database, a backup taken that day among them, can test whether a given address and user agent opened a page that day. [`analytics.visitor_window: month`](#counting-visitors-over-a-month) keeps the key and the sketches longer.

On a members-only page, Kazari also records which members opened it, with their first and last view and a count. `analytics.readers: false` turns that off.

### Referring sites

To see which sites send readers to a page, turn referrers on:

```yaml
analytics:
  referrers: true
```

Kazari then keeps the host of the page a view came from, such as `news.ycombinator.com`, without its path, port or a leading `www.`. It drops the instance's own hosts and IP addresses. A page keeps at most 50 hosts a day: past that, views still count, but new hosts are not kept.

Many views come with no referrer at all. Desktop apps, many mail clients and chat apps send none, and browsers send only the origin of the page a link was on.

### How long counts are kept

The daily counts are kept for [`analytics.retention`](configuration.md#analytics), 366 days by default, and the `views-prune` job deletes older ones. The members who opened a page are removed once their last view is older than the retention. Removing a page for good deletes its counts with it.

## Who sees what

A page's views are for its owner and for the admins of the instance:

| Who | Sees |
| --- | ---- |
| The page's owner | Its views, files, share links, versions and referring sites |
| An admin | The same for every page, the whole instance, and the members who opened each page |
| Any other member | Nothing, also when the [write policy](configuration.md#auth) lets them change the page |

An admin is someone with the admin role who signed in, or uses a key with the `admin` scope. An admin's ordinary key sees what a member's does. A key restricted to some slugs sees only the pages it can reach.

## Reading the numbers

Every report covers a range of days, today included. By default the range is 30 days, or the retention when that is shorter. A report also gives the totals of the as many days before the range, for the trend, unless those days are past the retention.

The ways to read them are:

- **The account page**, for a page's owner: a views column under [Your pages](identity.md#the-account-page), and a Views section on each page's own page with a chart, the files, the share links, the versions and the referring sites.
- **The dashboard**, for admins: the [Views panel](dashboard.md#page-views) of the overview and the Views section of each page, with the members who opened it.
- **The command line**: [`kazari views`](cli.md#views) for your own pages, and [`kazari admin views`](cli.md#page-views) for the instance.
- **The API**: [`GET /v1/views` and `GET /v1/artifacts/{slug}/views`](api.md#page-views).
- **MCP**: the [`get_views`](mcp.md#page-views) tool, and `views_30d` on every artifact an agent reads.

For example, to see the last week of one of your pages:

```sh
kazari views q3-report --days 7
```

It prints the totals, the most viewed files, the days with views, the share links opened, the versions viewed and the referring sites.

### Has the client opened the link?

Each share link a page was opened through is listed with its label, its views and daily visitors, and the first and last day it was opened. A link that is missing from the list has not been opened in the range.

### Daily visitors add up

Daily visitors are counted per page and per day, so a total over a week or over several pages counts one person more than once. Read them as reach over time, not as people. The overview's visitors of the instance count each browser once a day.

## Counting visitors over a month

Daily visitors cannot say how many people opened a page in a week: someone who came on three days is three of them. To count each visitor once a calendar month as well, set the window a visitor is told apart in to a month:

```yaml
analytics:
  visitor_window: month
```

A page's report and the instance's summary then carry `unique_visitors`, and the dashboard shows it on the page. Over a range within one month it is the people who opened the page in the range, each once. Over a range that spans two months, someone who came in both counts twice, since the months have different keys. A day counted while the window was a day adds its daily visitors.

The key is then kept until the month ends, and each day's sketches until [`analytics.retention`](configuration.md#analytics) removes them. That keeps more about a visitor than a window of a day does:

- Within a month a visitor can be told apart from one day to the next, and while the month's key is stored its sketches can be tested for a given address and user agent, as a day's can.
- Once the month ends the key is deleted. The sketches that stay no longer say whose address a visitor had, but a visitor has the same 32 bits in every sketch of the month, so they still show that one visitor opened this page and that one, on these days.
- A backup taken during a month holds that month's key, and with it the month's sketches can be tested for as long as both are kept.

Changing the window or [`analytics.timezone`](configuration.md#counting-days-in-your-time-zone) starts a new key: the day's visitors are counted afresh from the change, and someone who came before and after it counts twice in that month's `unique_visitors`. Changing the window back to a day deletes the sketches of the days before.

## Counting days in your time zone

A day runs from midnight to midnight in [`analytics.timezone`](configuration.md#counting-days-in-your-time-zone), which is `UTC` by default. Set it once, before the first views are counted:

```yaml
analytics:
  timezone: Europe/Oslo
```

Days already stored keep the zone they were counted in. After a change, the hours where an old day and a new day overlap are added to the same day.

## Limits

Between two flushes Kazari holds at most 100,000 counts, such as a page and a day or a file and a day. The day's sketches take about 64 MiB of memory together at most, and one sketch at most 16 KB however many visitors it counts, so a busy page leaves room for the others. Past the first limit it counts the view as `dropped`; past the second it counts the view but no new visitor, so serving never takes more memory. The `kazari_views_visitors_uncounted_total` metric counts the views whose new visitor was left out.

A failed flush keeps its counts for the next run, within the same limit, and the dashboard lists the failing job under Needs attention. When the server stops, it writes the counts it holds after the last request has finished, so a crash loses at most the last minute.

## Turning analytics off

To count nothing, turn analytics off:

```yaml
analytics:
  enabled: false
```

The dashboard and the account pages then say nothing of views, `kazari views` and the API answer `404` with `analytics is off on this instance`, and agents are not offered `get_views`. The counts already stored stay until analytics is on again and the `views-prune` job removes those past the retention. The key that tells visitors apart is deleted when the server starts with analytics off, and with a window of a day the sketches too.

## Troubleshooting

### Every visitor is one visitor

When the daily visitors stay at one however many people open a page, Kazari sees every request coming from the same address: the proxy's. Set [`listen.client_ip_header`](configuration.md#listen) to the header your proxy fills with the client's address, `X-Real-IP` or `X-Forwarded-For`.

### No views on a page people open

A cache in front of Kazari is answering for it ([CDNs and caches](#cdns-and-caches-in-front-of-kazari)), or the readers use a tool that names itself as a bot or preview. The `kazari_views_requests_total` metric counts the requests left out, by reason.

### `analytics is off on this instance`

The instance has `analytics.enabled: false`. An admin turns it on in the [configuration](configuration.md#analytics).

### `days must be between 1 and N`

The range asked for is longer than the retention keeps. Ask for at most `N` days, or leave `--days` out for the default range.
