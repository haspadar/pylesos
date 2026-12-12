# Hobot

[Quick start](#quick-start-with-docker) · [Examples](examples/) · [HTTP API](#http-api) · [Documentation](#documentation) · [Checks](#checks)

Hobot is a self-hosted HTTP API for fetching pages, chaining HTTP requests with shared cookies, and running scripted Chromium workflows.

Use [`hobot diagnose`](examples/diagnose/) to compare an explicit bounded plan against an authorized source, inspect transport/extraction failures, and export a manually selected Operation. Start with the executable loopback example

Use `plain` for HTTP requests and `browser` when you need JavaScript, page interaction, selected text, or a captured AJAX response.

## Quick start with Docker

With Docker Engine 28 or newer and Docker Compose v2, clone and start the service:

```sh
git clone https://github.com/haspadar/hobot.git
cd hobot
docker compose up --build -d
```

The image includes headless Chromium. Compose publishes the API at `127.0.0.1:3030` on your machine.

To set an explicit per-host operation limit (20 by default):

```sh
HOBOT_HOST_CONCURRENCY=8 docker compose up --build -d
```

## Configuration

Shipped configurable defaults live in [`defaults.json`](defaults.json), embedded in the standalone binary. Use one optional partial `--config` override; explicitly supplied flags win. Serve and diagnose use the same `request_defaults`, while Operation fields express the caller's own requirements. See [configuration scope, precedence, API value semantics and the executable local example](examples/configuration/)

```sh
hobot serve --config examples/configuration/override.json --timeout-ms 4000 --print-config
```

`--print-config` shows effective settings with proxy and solver endpoints redacted, without making requests. Help takes its defaults from the bundled file. The compatibility flag `--proxy-config` remains available separately from `--config`

## First request

Fetch example.com over plain HTTP:

```sh
curl -sS http://127.0.0.1:3030/fetch \
  -H 'Content-Type: application/json' \
  -d '{"request":{"url":"https://example.com"}}'
```

The response is JSON with the upstream status, headers, and body. For example, its shape is:

```json
{"status":200,"headers":{"Content-Type":["text/html"]},"body":"<!doctype html>..."}
```

For a reproducible browser example, use the included local page, which contains
an `h1`. With a native Hobot (`go run . serve`), start its fixture in another
terminal:

```sh
python3 -m http.server 8081 --bind 127.0.0.1 --directory examples/browser-navigation-retry/site
```

Then wait for its heading and return the visible text:

```sh
curl -sS http://127.0.0.1:3030/fetch \
  -H 'Content-Type: application/json' \
  -d '{
    "mode": "browser",
    "request": {"url": "http://127.0.0.1:8081/"},
    "steps": [{"action": "wait_for", "selector": "h1"}],
    "result": {"type": "text", "selector": "h1"}
  }'
```

The browser result has `"status":200` and `"body":"Browser fixture"` (along with response headers). Browser mode starts Chrome on its first request, reuses it, and isolates each scenario's browser context. The fixture URL above is for native Hobot: a container's loopback points to the container itself. The [container check](scripts/check-container.sh) runs both transports against its own local fixture.

## Run without Compose

From the repository directory, build the image and run it in the foreground:

```sh
docker build --pull -t hobot .
docker run --rm --init --shm-size=256m \
  --cap-drop=ALL --security-opt no-new-privileges:true \
  --security-opt seccomp=./docker/seccomp.json \
  -p 127.0.0.1:3030:3030 hobot
```

The container runs as a non-root user. The included seccomp profile is based on [Moby’s default profile](https://github.com/moby/profiles/blob/a0fa70805f742f7da15b367770d802ea2a86c68b/seccomp/default.json) and allows Chromium to create the namespaces used by its sandbox. See the [profile license](docker/LICENSE.seccomp).

For Compose, use `docker compose logs -f hobot` to follow logs and `docker compose down` to stop. Rebuild with `docker compose build --pull --no-cache` to pick up Debian security updates, then run `docker compose up -d`.

## Run from source

With Go 1.27.5 installed, run `go run . serve`. Install Chrome or Chromium to use browser mode. For a visible browser window during local debugging, run `go run . serve --headed`.

Start with the default limit or an explicit positive integer:

```sh
go run . serve
go run . serve --host-concurrency 8
```

For `docker run`, append `serve --addr 0.0.0.0:3030 --allow-wildcard --host-concurrency 8` after the image name. Zero, negative and non-integer limits fail startup. Slots include operations waiting for their paced start; exhaustion immediately returns service HTTP 503 with an `error` field. Chromium defaults to one simultaneous scenario.

The standalone command `go run . fetch <url>` makes a direct GET and writes the response body to stdout.

<a id="recipes"></a>
<a id="set-request-headers"></a>
<a id="ordered-http-requests"></a>
<a id="click-and-capture-an-ajax-response"></a>
<a id="multiple-results-and-json-fields"></a>

## Examples

Browse the [example catalog](examples/) for request files and commands:

- [Ordered HTTP requests](examples/http-chain/) with shared cookies and [custom target headers](examples/request-headers/)
- [Chromium click and AJAX capture](examples/ajax-capture/) and [JSON embedded in a page](examples/embedded-json/)
- [Fields from an HTTP JSON endpoint](examples/http-json/)
- [Parallel operations through proxies](examples/proxy-routing/) and [binary downloads](examples/binary-download/)
- [FlareSolverr integration](examples/cloudflare/)

## HTTP API

Send one JSON document with `Content-Type: application/json` to `POST /fetch`. Unknown fields and extra JSON documents are rejected.

| Field | Description |
| --- | --- |
| `mode` | `plain` (default) or `browser` |
| `wait_until` | Browser initial GET readiness: `load` (default) or `domcontentloaded` |
| `request` | One request; required for `browser`, mutually exclusive with `requests` |
| `requests` | Ordered requests for `plain` mode |
| `steps` | Browser `click` or `wait_for` actions, each with a CSS `selector`; `click` may include `wait_for_response` |
| `result` | One result: `html` (default), visible `text`, or a captured `response_body` |
| `results` | Named selections. Plain mode supports `json_value`; browser mode also supports HTML, text and captured bodies |
| `proxy` | Optional name of a configured proxy or rotating pool for the whole operation |
| `body_encoding` | Optional `base64` for a single-result plain operation; encodes the final response bytes in `body` and adds the same field to the response |
| `timeout_ms` | Operation timeout in milliseconds; uses the effective request default (shipped 10000) and accepts 1–300000 |
| `idle_timeout_ms` | Plain upstream inactivity limit in milliseconds; integer 0–300000, zero disables it; omission/null uses the effective plain default (shipped zero) |

Requests require an HTTP(S) URL. The method defaults to `GET`; allowed methods are GET, HEAD, POST, PUT, PATCH, DELETE, and OPTIONS. Headers are string-valued. A string body is sent as-is; an object or array is sent as JSON and gets `Content-Type: application/json` unless supplied. Plain mode accepts 1–8 requests. A plain request may set `cloudflare` to `true` to solve Cloudflare and apply the pass; see [Cloudflare bypass](#cloudflare-bypass). Browser mode requires exactly one GET request without a body and supports only `Accept`, `Accept-Language`, and `User-Agent` headers. A `wait_for` action waits for its element to become visible. `wait_for_response` matches the exact method and URL and saves the response using `save_as`; `response_body` selects it using `from`. HTML and text results include the current document status and headers; a captured response includes the matched response status and headers.

A single-result fetch returns JSON with the upstream `status`, `headers` (header names mapped to arrays of strings), and `body`. An upstream HTTP error such as 403 or 429 is still a normal fetch result (the service responds with HTTP 200); errors generated by hobot use an HTTP 4xx or 5xx status and an `error` field. Plain mode strips supplied headers when a redirect crosses origins. If a cross-origin redirect would resend a request body, hobot returns that redirect response from the upstream instead.

Limits: request JSON 1 MiB; ordinary response body or extracted results 4 MiB; final plain/base64 source body 100 MiB by default (server configurable); HTTP and embedded JSON sources up to 16 MiB when extracting values; browser scenario 16 steps; CSS selector 1024 characters; saved response name 64 characters. Chromium defaults to one simultaneous scenario. Browser requests beyond its configured capacity receive HTTP 503.

### Initial browser readiness

Set `"wait_until":"domcontentloaded"` to proceed when the initial main document
fires DOMContentLoaded. This allows HTML extraction after parser-time JavaScript
and DOMContentLoaded handlers even if an image or another subresource never
finishes. Omission or `"load"` retains the existing load wait. Values are case
sensitive; null, empty strings, unknown values and use in plain mode return API
HTTP 400. This is a per-operation option, not a server default

```json
{"mode":"browser","wait_until":"domcontentloaded","timeout_ms":40000,"request":{"url":"http://127.0.0.1:8081/card"},"result":{"type":"html"}}
```

Readiness applies only to initial navigation, including its HTTP redirects, and
is tied to the main document loader. It does not wait for all asynchronous data
or change how steps and extraction wait; add an explicit `wait_for` when needed.
HTML/text retain current document status and headers; a later scenario navigation
still supplies its own document metadata. A captured response retains its own
metadata. Source 401/403 or Cf-Mitigated remain terminal before steps

The existing `timeout_ms` or policy `overall_timeout_ms` still bounds the whole
operation. With `retry_policy`, `attempt_timeout_ms` bounds initial navigation
through the selected event. This option does not make post-response/commit
failures retryable, and steps/extraction never replay. Existing redirect, retry,
cancellation and refusal rules apply. Diagnose accepts this option on browser
cases and preserves it in its report and exported Operation; diagnostic retry
policies remain forbidden

Run the [loopback hanging-image example](examples/browser-readiness/) to compare
both readiness values and verify one initial GET per operation

### Binary HTTP responses

For files or other arbitrary bytes, set `body_encoding` to `base64` on a plain operation:

[Example request and PHP client](examples/binary-download/).

The single result includes `"body_encoding":"base64"`, and `body` contains standard padded base64. Decode it to recover the exact response bytes, including invalid UTF-8. For example, bytes `ff d8 ff` produce `"body":"/9j/"`. The option also applies to the final response of a `requests` chain, upstream HTTP errors, and empty bodies. The final plain/base64 response defaults to a 100 MiB (104857600 byte) server-side source-body limit, checked before encoding and after Go's automatic HTTP decompression. Chunked responses without Content-Length are bounded too. An oversized body returns service HTTP 502 with only an `error`, never partial base64. HTTP transport decompression otherwise follows Go's normal behavior.

Configure the byte limit with `go run . serve --plain-base64-limit 104857600`, or `HOBOT_PLAIN_BASE64_LIMIT=104857600 docker compose up --build -d`. For `docker run`, append `serve --addr 0.0.0.0:3030 --allow-wildcard --plain-base64-limit 104857600` after the image name. It must be a positive integer below MaxInt64; invalid values fail startup. API callers cannot set or raise this limit. Intermediate chain responses and ordinary text responses keep their 4 MiB limit; JSON extraction and browser limits are unchanged.

Base64 uses `4 * ceil(bytes / 3)` characters, about 4/3 of the source size: 100 MiB becomes 139810136 characters (about 133.33 MiB), plus the JSON envelope. Size client response buffers and reverse-proxy limits accordingly. Bodies are buffered before encoding and JSON serialization, so peak process memory is higher than source plus encoded size, including transient read/encoding buffers and garbage collection. Twenty simultaneous 100 MiB bodies alone total 1.95 GiB raw plus 2.60 GiB encoded; temporary copies and JSON buffers can take the process well above 4.56 GiB. The existing per-host default of 20 is not a global memory budget: other hosts have independent slots, and serialization may outlive a host slot. Use the existing `--host-concurrency` / `HOBOT_HOST_CONCURRENCY` and caller concurrency controls to fit available memory; the 100 MiB default does not guarantee twenty maximum-sized downloads fit a small machine.

Omitting the option or setting it to an empty string preserves the existing text response and omits the response marker. Unsupported encodings and combinations with browser mode or named `results` return HTTP 400.

### Independent overall and idle limits

For plain operations, opt in to an upstream inactivity limit separately from the overall deadline:

```json
{
  "mode": "plain",
  "timeout_ms": 6000,
  "idle_timeout_ms": 1000,
  "request": {"url": "https://example.invalid/export"}
}
```

This allows a transfer lasting more than one second while body reads keep making progress, but stops a silent upstream after one second. `timeout_ms` still caps the entire operation, including admission, solving, chains and retries. `idle_timeout_ms` is an integer from 0 to 300000; explicit zero disables it; omission/null uses the effective plain default (shipped zero). Positive values require plain mode; invalid values return HTTP 400. A server override can enable idle by default; callers can still explicitly send zero to disable it. Browser mode does not inherit the plain idle default.

Each outgoing HTTP exchange starts its idle timer at transport entry, including connection setup and sending the request, until complete final response headers arrive. Partial header bytes and interim responses do not reset this phase: this is a complete-header wait limit, not a byte-accurate header inactivity detector. After headers, each nonempty body read resets the timer. With the standard HTTP transport, automatic gzip progress is observed on compressed body reads before decompression; caller-supplied content encodings keep their usual behavior. Transport buffering and HTTP framing mean this is read-progress timing, not packet timing.

Redirects and chain requests each get a fresh idle interval, using the same operation deadline and selected proxy. Admission pacing and solver work are outside the idle timer. Cancellation still interrupts the operation. Exhausted idle failures return service HTTP 504 with an `error` containing `upstream idle timeout`, without a partial result. They qualify as temporary network failures under the existing bounded retry policy; they do not enable retries for chains or writes. A completed upstream HTTP status, including 403 or 504, remains a normal result and is separate from service timeout errors.

### Proxy routes and concurrency

See the [example proxy config](examples/proxy-routing/proxies.json). Update the
endpoint addresses for your environment and start the server:

```sh
hobot serve --proxy-config examples/proxy-routing/proxies.json
```

Set `"proxy": "east"` in a `plain` or `browser` operation to use a named endpoint or
`"proxy": "outbound"` to cycle through a pool. Each concurrent `POST /fetch`
is an independent operation. For example, two callers selecting `outbound`
can fetch through different endpoints at the same time. An operation keeps
its endpoint for the full request chain, redirects and automatic retry.
Chromium applies the endpoint to the isolated browser context, including
subresources.
An omitted `proxy` field uses the usual transport behavior. Unknown routes
and proxy routing with `cloudflare: true` return HTTP 400. Chromium also
rejects endpoints with URL credentials and pools containing them.

Endpoint schemes are `http`, `https`, `socks5` and `socks5h`. Credentials may
be included as URL user information. Keep the configuration file private.
For Docker, mount the file read-only and use proxy addresses reachable from
inside the container.

The optional global limit `max_concurrency` is shared across routes and modes,
in addition to the per-host limit. `--max-concurrency N` overrides the file.
Zero or omission leaves the global limit unset. Set `browser_concurrency` or
`--browser-concurrency N` to run multiple isolated Chromium contexts in one
process. The flag overrides the file, and the default is one. A full limit
returns HTTP 503.

### Host limits and temporary failures

The service shares a per-host operation limit between plain HTTP and Chromium. It allows up to 20 concurrent operations by default, configurable with `serve --host-concurrency <positive-integer>`, and spaces operation starts by 250 ms. The limit covers hosts listed in `request` or `requests`. Each chain reserves its listed hosts for the full operation. Without redirect_hosts, redirect targets and browser subresources do not acquire their own host slots. Explicit allowlisted plain retries admit each actual host as described below.

Plain operations accept the optional top-level boolean `retry`. Omission or `true` preserves the existing retry policy; `false` skips only the additional retryFetcher attempt. Null and non-boolean values return API HTTP 400. Browser mode rejects an explicit `retry` (including `true`); plain chains accept it but are never replayed. A single entry in `requests` retains the same eligibility as `request`. This option does not change host admission, pacing, breakers, providers, Chromium or solver retries, 429/Retry-After handling, or route affinity, and never switches proxies. HTTP 403 and `Cf-Mitigated` refusals are not automatically retried. The response retains the upstream `status`, headers and existing response format (including base64 and the single-result fallback for upstream refusals with named selections); upstream 503 still returns API HTTP 200. See the [runnable example](examples/retry-control/).

Plain HTTP retries a single bodyless GET or HEAD once after 250 ms on a temporary network failure or upstream 502, 503, or 504. The same operation deadline applies to both attempts. A response with `Retry-After` or `Cf-Mitigated` is returned immediately. Request chains, browser scenarios without an explicit navigation policy, and responses from a different host are never replayed.

Three consecutive temporary failures attributed to the requested host in single-request operations without browser steps open the circuit for that host and outbound route for 30 seconds. After that, one operation can probe recovery. A chain updates each recovering host from the last attributable outcome in that chain. A saturated host or open circuit returns service HTTP 503 with an `error` field. An upstream 503 still appears in the fetch result's `status` field.

### Explicit plain retry policy

Hobot executes the complete retry loop. Send one operation with one bodyless GET or HEAD; the client supplies parameters and receives its final outcome. Policies on POST, other methods, request chains or Cloudflare solving return HTTP 400. Browser GET operations accept the same policy for initial navigation only, as described below. A single-entry `requests` array is eligible too.

| Field | Values and default | Scope |
| --- | --- | --- |
| `retry` | Boolean; omission/true retains one legacy retry, false returns the first outcome | Mutually exclusive with `retry_policy` |
| `retry_policy.attempts` | Required integer 1..10, includes the first attempt | Replaces the legacy retry count |
| `retry_policy.backoff_ms` | Required integer 1..30000 | First retry delay |
| `retry_policy.max_backoff_ms` | Integer backoff_ms..30000; default 30000 | Ceiling on doubled delays, no jitter |
| `retry_policy.redirect_hosts` | Optional nonempty unique list of exact hostnames including the initial host | Opts safe plain reads into allowlisted redirect retries |
| `retry_policy.statuses` | Unique array of HTTP 429 or 500..599; default [502,503,504] | Explicit [500] enables HTTP 500; [429] enables bounded rate-limit waiting; [] disables status retries (error selection below remains independent) |
| `timeout_ms` | Existing integer 1..300000; omission/zero selects the effective request default (shipped 10000) | Overall operation deadline, including all retries |
| `overall_timeout_ms` | Integer 1..1800000; policy required | Explicit larger/smaller overall budget; conflicts with any explicit timeout_ms |
| `attempt_timeout_ms` | Integer 1..300000; policy required; omitted means no separate attempt timer | Caps each attempt, including headers and body, inside the overall deadline |
| `idle_timeout_ms` | Existing integer 0..300000; effective plain default (shipped 0) | Transport-entry to complete headers, then nonempty body reads; resets per exchange |

Precedence: the caller's cancellation always stops work; the overall deadline bounds admission, all attempts and backoff. Within an attempt the earliest of overall, attempt and idle expiry wins. The policy replaces the implicit retry; omission of the policy preserves `retry` behavior. `overall_timeout_ms` selects the overall deadline only when supplied, without redefining `timeout_ms` or relaxing its limit. New policy/budget fields reject null, wrong types, unknown fields and conflicting options; attempts/backoff_ms are required even when attempts is 1. New budget fields reject zero. Short totals and attempt limits greater than the total are accepted deliberately: the overall deadline still wins.

```json
{
  "request": {"url": "https://files.example.invalid/export"},
  "retry_policy": {"attempts": 3, "backoff_ms": 500, "statuses": [500, 502, 503, 504]},
  "overall_timeout_ms": 365000,
  "attempt_timeout_ms": 120000,
  "idle_timeout_ms": 30000
}
```

Three full 120-second attempts and 500/1000ms delays need 361500ms before admission and processing overhead. Reserve that overhead explicitly, as in the 365000ms example; the former 300000ms total cannot hold that schedule. The server extends the response write deadline for this operation only, with a five-second response margin. The 30-minute overall ceiling bounds opt-in operations; proxy/client HTTP timeouts must also allow the chosen budget.

By default on plain GET/HEAD, a policy retries configured 5xx and temporary transport failures (including attempt/idle timeouts, premature EOF, reset, refusal and temporary DNS errors). Explicit `errors` can narrow or disable those failures. HTTP 429 requires explicit inclusion in `statuses`; omission and legacy `retry` never retry it. Completed 403, unlisted statuses, Cf-Mitigated, errors after a terminal HTTP refusal, and failures on a different redirected host without redirect_hosts remain terminal. For every status other than opted-in 429, Retry-After still prevents replay. No proxy rotation, challenge replay or browser scenario replay is added. POST requires the separate guarantee below.

For opted-in 429, Hobot waits for the greater of exponential backoff and Retry-After: a nonnegative integer in seconds or an HTTP date. A past date or zero still respects backoff and host pacing. `max_backoff_ms` caps only exponential backoff: it never shortens a server-requested pause. If the pause exceeds the fixed local limit of 30 seconds or cannot fit the remaining overall deadline, Hobot returns the original 429 with its headers and body. Missing Retry-After uses at least one second; malformed, empty or multiple Retry-After values fail closed with the original 429. Cancellation interrupts waiting. Attempt timeouts cover attempts, while the overall deadline covers admission, waiting and attempts.

One route, retained host leases and a shared attempt count cover the entire operation. Without redirect_hosts, the operation retains its original single host lease. Policies explicitly including 429 also pass every additional attempt through the shared per-host pacer; they retain the slot throughout waiting. Existing policies without 429 or redirect_hosts retain their pacing and circuit accounting. Exhaustion returns the last outcome without an extra implicit retry. Run `go run ./examples/retry-policy -rate-limit` against a native local server for a single API call that receives 429, waits at least one second, then recovers to 200.

Delays are `min(backoff_ms * 2^retry_index, max_backoff_ms)`. If a next delay cannot fit before the overall deadline, Hobot returns the last outcome immediately. Cancellation/overall expiry during a running attempt or a scheduled delay returns a service error. Count exhaustion returns the final upstream response (API 200 with its `status`, headers and existing body/result format), or the final transport error (API 502; timeouts 504), with no extra implicit attempt. See the [runnable local 500/500/200 example](examples/retry-policy/).

### Explicit read-only POST and failure selection

Extend the existing per-operation `retry_policy`; no server configuration or client retry loop is needed. The public [agent recipe catalog](examples/) links the [two executable loopback examples](examples/explicit-retry/)

| Field inside `retry_policy` | Meaning and default |
| --- | --- |
| `read_only_post` | Boolean, default `false`; `true` requires exactly one plain POST, without Cloudflare or `redirect_hosts` |
| `errors` | Unique strings `"transport"` and/or `"timeout"`; `[]` retries no errors. Omitted on existing plain GET/HEAD preserves their existing error classes; omitted on POST or browser retries no errors |

Explicit null, unknown classes, duplicates and incorrect types return API HTTP 400. Explicit empty `errors` survives policy serialization. Diagnose keeps its existing plan restrictions and does not execute retry policies. `statuses` independently retains its existing default `[502,503,504]` and accepts unique 429 or 500..599 codes; `[]` disables status retries. `attempts`, `backoff_ms`, `max_backoff_ms`, `attempt_timeout_ms`, `overall_timeout_ms` and `idle_timeout_ms` keep their existing bounds and defaults

For POST, the caller's `read_only_post:true` guarantee means the endpoint only reads data and has no externally visible side effects, and repeating the identical operation is safe even if the server completed the previous request but its response was lost. This is a semantic guarantee the service cannot verify; an idempotency key or a potentially idempotent write is insufficient. If completion is ambiguous, Hobot retries only a selected error class under this explicit guarantee. Without it POST never gains policy replay, and chains and other write methods remain ineligible

```json
{
  "request": {
    "method": "POST", "url": "http://127.0.0.1:8081/search",
    "headers": {"Content-Type":"application/json"}, "body":{"query":"pear"}
  },
  "retry_policy": {
    "attempts":3, "backoff_ms":100, "read_only_post":true,
    "errors":["transport","timeout"], "statuses":[502,503,504]
  },
  "attempt_timeout_ms":1000, "overall_timeout_ms":4000
}
```

Plain `transport` selects premature EOF, unexpected EOF, connection reset/refusal and temporary DNS errors; `timeout` selects attempt/idle/transport timeouts. Parent cancellation and overall expiry are always terminal. Unselected errors and statuses, 401/403, any `Cf-Mitigated` header and existing Retry-After exclusions are terminal. A transport error while reading a terminal HTTP response cannot turn that response into a retry

Every POST attempt starts with the original body bytes and supplied header contract, the same route and identity, and the same overall budget. With the standard Go transport, opted-in POST uses fresh HTTP/1 connections to prevent hidden connection/HTTP2 retries from exceeding policy attempts; same-origin redirect behavior is retained. All cross-origin redirects stop at the redirect response before forwarding, including 301/302/303/307/308, scheme or port changes, and bodyless POST. Headers are never transferred to another origin to recover a failure

### Initial browser navigation retries

Browser operations may opt into the same `retry_policy` for an initial GET URL
that is safe to repeat. The loop ends at successful navigation, before any steps.
Completed initial HTTP responses selected by `statuses` may retry. Navigation
errors and timeouts remain terminal unless `errors` explicitly selects their class,
subject to the pre-response safety rules below. Clicks, later navigations, captured responses,
steps and extraction never cause replay. Exhaustion returns the last initial
document's status, headers and HTML without executing steps. Omission preserves
one navigation, and the boolean `retry` remains plain-only.

`attempt_timeout_ms` caps each initial navigation, including its selected readiness event; it
does not cap later steps or extraction. `overall_timeout_ms` covers startup,
admission, all navigations, waiting, steps and extraction. Attempts retain one
isolated browser context, cookies and proxy, and each additional navigation passes
the shared host pacer. The existing policy bounds and refusal guards apply:
foreign redirected hosts, 403 and any Cf-Mitigated header remain terminal;
Retry-After prevents 5xx replay, while explicitly selected 429 uses the bounded
waiting rules above. See the [generic request and regression command](examples/browser-navigation-retry/).

Browser error selection uses the same `errors` field, for example:

```json
{
  "mode":"browser", "request":{"url":"http://127.0.0.1:8081/page"},
  "retry_policy":{"attempts":3,"backoff_ms":100,"statuses":[],"errors":["transport","timeout"]},
  "attempt_timeout_ms":1000,"overall_timeout_ms":4000,
  "steps":[{"action":"wait_for","selector":"h1"}],
  "result":{"type":"text","selector":"h1"}
}
```

Browser `transport` allows only Chromium `ERR_CONNECTION_RESET`, `ERR_CONNECTION_CLOSED`, `ERR_CONNECTION_REFUSED` and `ERR_EMPTY_RESPONSE`. Browser `timeout` allows attempt expiry, `ERR_TIMED_OUT` and `ERR_CONNECTION_TIMED_OUT`. Only an initial GET with no document response, redirect, document commit or same-document transition qualifies. A Chromium internal error document is not a successful source-document commit. A known network failure must have a matching terminal network event; a timed-out navigation must additionally acknowledge StopLoading before retry. No outstanding document request is allowed to overlap the next attempt

Aborted or otherwise ambiguous navigation, TLS/certificate errors, permanent DNS failures, redirect failures, and timeouts after headers/commit are terminal even with `errors` selected. Once any initial HTTP response was returned, subsequent navigation errors are terminal. Startup failures, steps, captured AJAX responses, later navigation and extraction never qualify. A retry may therefore not happen despite remaining attempts: safety cannot be established, the stop cannot be confirmed, the backoff/pacing cannot fit, or the overall deadline/cancellation intervenes. Attempt counts bound Hobot navigation commands, not Chromium's internal transparent network exchanges; the local transport regression injects one deterministic CDP failure per navigation. No refusal recovery changes the route, headers, identity or browser settings

### Allowlisted redirect retries

For one safe bodyless plain GET or HEAD, `retry_policy.redirect_hosts` may list
all exact hostnames in the redirect chain, including the initial host. Omission
preserves the existing foreign-host retry exclusion. Entries cannot contain
schemes, paths, ports, credentials or wildcards; empty/null lists and duplicate
normalized names are rejected. Only HTTP(S) targets without URL credentials are
eligible. A redirect to a hostname outside the list returns the redirect response
without contacting its target. Browser mode, writes, request chains and
Cloudflare solving reject this option.

The retry loop replays the original safe chain, preserving path and query, one
proxy, one attempt count and the existing deadlines. Every HTTP hop passes the
actual host's shared capacity, pacing and circuit policy. Visited hosts keep
slots until the operation ends; unvisited allowlist entries reserve none. A
return to a host reuses its lease. Saturated admission fails immediately, so
opposite chains do not wait for each other's slots. Cancellation releases all
slots. Only the actual host's outcome affects its circuit.

Caller headers and Host overrides are stripped on origin changes, and cookies
are partitioned by scheme, hostname and effective port across attempts. No
source credentials reach another origin, including sibling-domain cookies.
403 and any Cf-Mitigated response remain terminal. Explicit 429 selection and
Retry-After retain their existing bounds; Retry-After on 5xx prevents replay.
See the [generic request and local regressions](examples/redirect-retries/).

### Cloudflare bypass

A plain request can solve Cloudflare before fetching: set `"cloudflare": true` on the request. Hobot earns the pass through an external FlareSolverr-compatible service, caches it (the `cf_clearance` cookie and User-Agent) per host, and applies it as `Cookie` and `User-Agent` headers. Each protected outgoing request drops its host pass on a network failure or a 403/`Cf-Mitigated` response, including intermediate requests in a chain. Caller cancellation and result processing errors (such as invalid JSON or a body limit) preserve the pass. Browser mode rejects the flag.

The solver is off unless the service is started with its address:

```sh
go run . serve --flare-solverr http://127.0.0.1:8191
```

Three flags tune the solving:

| Flag | Default | Meaning |
| --- | --- | --- |
| `--flare-solverr-timeout` | `60s` | Local deadline per solve attempt (at least `1ms`) |
| `--flare-solverr-attempts` | `3` | Solve attempts in a row before giving up |
| `--flare-solverr-backoff` | `500ms` | Pause between attempts |

A solve can take its full per-attempt timeout and retries need room, so a Cloudflare request should set a generous `timeout_ms` (up to 300000). Concurrent callers for one host share a solve bounded to five minutes; each caller waits with its own deadline, and its cancellation does not cancel the shared work. Only temporary solver failures (network errors, attempt timeouts, HTTP 429/5xx and challenge failures) are retried. Malformed replies, incomplete passes and other HTTP errors fail immediately.

## Network access

The default bind is `127.0.0.1:3030`. The API has no authentication. To listen on another interface, replace the documentation-only address below with a trusted interface's IP:

```sh
go run . serve --addr 192.0.2.10:3030
```

Unspecified addresses require an explicit `--allow-wildcard` flag. The image uses it to accept traffic on the container interface; the Compose port mapping restricts host access to loopback. For container-to-container calls, attach only trusted services to the network. The API can make outbound requests on behalf of callers, so keep it off public and untrusted networks.

## Documentation

| Resource | Contents |
| --- | --- |
| [Examples](examples/) | Request files and commands for users and agents |
| [HTTP API](#http-api) | Operation fields, service errors, and server limits |
| [Result contract](SCENARIOS.md#result-contract) | Result shapes, JSON Pointer, and extraction limits |
| [Network access](#network-access) | Binding and trusted clients |
| [Architecture](#architecture) | Request handling and transport boundaries |

## Checks

Run the project checks with:

```sh
make check
```

This verifies formatting, lint, build, static analysis, and tests with the race detector and randomized test order; it also reports coverage. The first run installs golangci-lint 2.16.0 under `.tools/` and needs network access for the tool and Go dependencies. Browser tests use Chrome/Chromium when available and skip if none is found. To require browser integration tests locally:

```sh
HOBOT_REQUIRE_CHROME=1 make check
```

Coverage reports are written to `.coverage/coverage.out` and `.coverage/coverage.html`; there is no coverage threshold. GitHub Actions runs `make check` on pull requests and pushes to `main` on `ubuntu-24.04`, with Chrome installed and `HOBOT_REQUIRE_CHROME=1`.

The container CI job runs Hadolint, validates Compose, builds the image, and exercises both transports against a local fixture. To lint locally, run `hadolint Dockerfile` and `docker compose config --quiet`.

CI also checks reachable Go vulnerabilities with `govulncheck` and scans new commits for secrets with Gitleaks. Trivy scans the built image and uploads a `trivy` artifact for high and critical vulnerabilities. Trivy findings are report-only while the baseline is reviewed.

## Architecture

`FetchHandler` validates each operation and applies its deadline. The `Fetcher` interface connects it to the plain HTTP and Chromium implementations. Contract tests use a fake fetcher; browser integration tests exercise Chromium. The components currently live in one Go package.
