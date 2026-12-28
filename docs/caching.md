# Caching — the Velocity Engine

The Velocity Engine is nginx's FastCGI cache, configured per site, plus a WordPress plugin that
tells the panel exactly which pages to invalidate. There is no third-party cache plugin and no
purge module.

The important property: **a cache hit never runs PHP**. nginx serves it from disk. That is why
cached throughput is roughly 1,500× the uncached rate on the same machine.

## What is cached

Anonymous `GET` and `HEAD` requests that return 200 or 301. That is it.

## What is never cached

A request bypasses the cache entirely if **any** of these is true:

| Condition | Why |
| --- | --- |
| the method is `POST` | it changes something |
| the request has an `Authorization` header | the page is for whoever signed in |
| there is a query string | `?add-to-cart=`, `?s=search`, tracking parameters |
| a login cookie is present | `wordpress_logged_in_`, `wp-postpass_`, `comment_author_` |
| a cart cookie is present | `woocommerce_cart_hash`, `woocommerce_items_in_cart`, `wp_woocommerce_session_` |
| the path is dynamic | `/wp-admin`, `/wp-login.php`, `/wp-cron.php`, `/xmlrpc.php`, `/wp-json/`, `/feed`, `/cart`, `/checkout`, `/my-account`, `/addons`, `/wc-api` |

On `php` and `laravel` sites Slipstream cannot know the name of your login cookie, so **any** cookie
skips the cache, except the ones set by Google Analytics and Ads, Meta, Microsoft Clarity and Ads, and
Hotjar.

A default Laravel site is therefore not cached. Its `web` routes set a session cookie on every response,
and Laravel marks any response with no `Cache-Control` of its own as `no-cache, private`. To have a public
route cached, take it out of the `web` group and give it a shareable header, for example with Laravel's
`cache.headers:public` middleware.

A page is also never **stored** if PHP's response says it is not for sharing:

| Response | Why |
| --- | --- |
| it sends `Set-Cookie` | storing it would give one visitor's cookie to everyone after them |
| `Cache-Control` has `no-store`, `no-cache` or `private` | the application marked it as personal |
| `Vary` names anything but `Accept-Encoding` | the page differs per visitor in a way the cache key does not cover |

These show as `MISS` on every request. If a public page never becomes a `HIT`, look for a plugin
setting a cookie on it: `curl -s -o /dev/null -D - https://example.com/ | grep -i set-cookie`. Such a
page is slower under load too: visitors asking for the same one at the same moment are sent to PHP one
after another, each waiting up to 5 seconds. On WordPress sites a 404 is the exception to the
`Cache-Control` row: WordPress marks them all `no-store`, and they are still held for 60 seconds so a
scanner cannot start PHP for every missing URL. The lifetime in `Cache-Control` and
`Expires` is ignored; how long a page is kept is the profile's TTL.

Check any URL:

```bash
curl -sI https://example.com/        | grep -i x-slipstream-cache   # HIT / MISS
curl -sI https://example.com/cart/   | grep -i x-slipstream-cache   # BYPASS
```

`HIT` served from cache · `MISS` generated and stored · `BYPASS` never eligible ·
`STALE` served stale while revalidating · `UPDATING` a refresh is in flight.

## Pre-compressed storage

Most panels store cached HTML uncompressed and gzip it on every request. That makes gzip the
throughput ceiling — we measured 944 req/s doing it that way versus 2,884 req/s without compression
at all.

Slipstream has PHP compress its own output (`zlib.output_compression`), so nginx caches the
**already-compressed** body and serves hits verbatim. The cache key includes a normalised
`Accept-Encoding` bucket so a gzip variant and an identity variant are stored separately and never
served to the wrong client. That single change took cached WooCommerce throughput from 944 to
8,664 req/s on a 2-core box.

## Coalescing, stale-while-revalidate, stale-if-error

Three behaviours that matter when a popular page expires:

- **Request coalescing** (`fastcgi_cache_lock`, WordPress and WooCommerce sites): if 500 visitors hit an
  expired page at once, one request regenerates it and the rest wait briefly for that result. Without
  this you get a stampede: 500 simultaneous PHP renders on a box that can serve six.
- **Stale-while-revalidate** — an expired page is served immediately from the stale copy while the
  refresh happens in the background. Visitors never wait for a regeneration.
  If the refreshed page may no longer be stored, the old copy is still served, until it is purged or is
  older than the profile's TTL plus its stale window: about 1 hour on Commerce, 2 on Balanced and 4
  days on Maximum.
- **Stale-if-error** — if PHP returns 500/503, times out or the upstream is down, the stale copy is
  served instead of an error page. A crashed PHP pool degrades to slightly-old content rather than
  an outage.

## Invalidation

The Slipstream connector — a WordPress mu-plugin installed automatically — watches for content
changes and asks the panel to purge **exactly the affected URLs**, not the whole site:

Publishing or updating a post purges that post's permalink, the home page, its post-type archive,
the feed, each of its categories and tags, the author archive and the year/month archives. A new
comment purges only that post. Switching theme, activating or deactivating a plugin, editing a menu
or saving the customiser purges everything, because those can change any page.

Each purge removes both the plain and the gzip copy of the page, and takes effect at once.
It runs again 5 seconds later, for a page PHP was already building from the old content. A page that
takes longer than that to build can still store the old version until its TTL ends or the next purge.

Changing a site's cache settings, or upgrading to a version that renders its nginx config differently,
empties that site's cache. Each site is rendered once per version, so if you go back to an older version
and then update to the same one again, apply each site's cache settings again yourself.

Purge manually:

```bash
slipctl purge <site-id>                              # everything
slipctl purge <site-id> https://example.com/a-page/  # specific URLs
```

## Object cache

Separate from the page cache. The page cache stores finished HTML; the object cache stores the
database query results WordPress builds that HTML from, and is what speeds up logged-in traffic
and cache misses.

**APCu is the default**, and on a single server it beats Redis: it lives in the PHP process, so
there is no socket round trip and no serialisation. Measured on a WooCommerce store, forcing Redis
made things *slower* — 4.13 req/s versus 4.56 with APCu. Redis remains available for when you
genuinely have more than one application server.

**wp-cli and PHP-FPM have separate APCu segments**, and no amount of flushing from one reaches
the other. An FPM *reload* does not clear it either: the master process survives and keeps its
shared memory. Only a restart does.

The drop-in works around that instead of living with it. Every key carries an epoch read from
`shared/.slipstream-cache-epoch`, a file both processes can see. A flush writes a new epoch, so
the next request in every process computes different keys and the old ones are unreachable.
`wp cache flush` from the command line therefore takes effect on the web tier immediately, and so
does anything else that flushes: activating a theme, changing an option, a restore.

This used to be a real trap rather than a footnote. wp-cli runs with `apc.enable_cli=0`, so the
segment is never initialised in that process, and the drop-in's guard against that case did
nothing: PHP hoists top-level function and class declarations, so a bare `return` above them
never stopped them being declared. On a wp-cli invocation `wp_cache_set()`, `wp_cache_add()`,
`wp_cache_delete()` and `wp_cache_incr()` all returned false, `wp_cache_add()` could not take the
lock WordPress uses it for, and `wp cache flush` died with "APC must be enabled to use
APCUIterator". On a server with no APCu extension at all it was worse: the first cache write
fatalled the site. The drop-in now detects the case and falls back to a request-scoped cache,
which is what WordPress does natively.

## Cache warming

```bash
POST /api/sites/{id}/warm
```

Crawls the site's sitemap and requests each URL so the cache is populated before visitors arrive.
Worth doing after a deployment or a full purge.

## Tuning

Per site: `cache_enabled`, `cache_ttl_sec` (0 = the profile default), and the profile itself
(Balanced 10 min / Commerce 5 min / Maximum 24 h). See [Concepts](./concepts.md#profiles).

Cache files live in `/var/cache/slipstream/<domain>/`, with an in-memory key zone sized per site
and a disk cap. Entries are evicted least-recently-used when the cap is reached, so the cache
cannot fill the disk.

## When caching is not the answer

The page cache does nothing for logged-in users, cart and checkout, or an API returning per-user
JSON. If those are your bottleneck, the levers are the object cache, the application's own query
count, and PHP's own speed — not the page cache. [Benchmarks](./benchmarks.md) has the measured
uncacheable numbers, including the 24% cost of the `open_basedir` jail we keep on purpose.
