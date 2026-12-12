# Retry safe reads across known redirect hosts

[Request body](request.json) uses reserved example names. Supply every exact
hostname the operation may contact, including the initial host. This is an
operator-controlled opt-in for one safe, bodyless plain GET or HEAD; it is not
available for browser mode, writes, Cloudflare solving or request chains.

The original URL, path and query are replayed within one attempt budget. No URL
is replaced by an inferred canonical address. Redirects outside the list return
the upstream redirect without contacting its target. The usual HTTP(S), URL
credentials, redirect count and response size guards still apply. List entries
are hostnames or IP literals, without URL schemes, paths, ports or wildcards;
case and a terminal DNS dot are normalized, and duplicates are rejected.

Each actual hostname obtains its own shared capacity, pacing and circuit lease
for the chosen route. Unvisited names reserve no capacity. A return to a host
reuses its slot; opposite chains fail saturated admission immediately rather
than waiting for one another. All slots are released after completion or
cancellation. Pacing and HTTP exchanges use the existing attempt and overall
budgets, and the proxy is selected only once.

Caller headers and Host overrides are removed at origin changes. Cookie jars
are isolated by scheme, hostname and effective port, including parent-domain
cookies, and survive retry attempts. A foreign origin receives none of the
source's credentials. HTTP 403 and any Cf-Mitigated response remain terminal.
429 requires explicit status selection and retains the bounded Retry-After
rules; Retry-After on 5xx still prevents retry.

The local regression creates its own HTTP servers and requires no donor or
external site:

```sh
go test -race -shuffle=on -run '^TestRedirectRetry' .
```

It covers 127.0.0.1 to localhost recovery from 429/503, capacity-one cycles,
cancellation, proxy stickiness, pacing, breaker attribution and credential
isolation across sibling hosts and ports. Without redirect_hosts, existing
foreign-host retry exclusions remain unchanged.
