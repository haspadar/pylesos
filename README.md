# Hobot

Hobot is a self-hosted HTTP API for fetching pages, chaining HTTP requests with shared cookies, and running scripted Chromium workflows.

Use `plain` for HTTP requests and `browser` when you need JavaScript, page interaction, selected text, or a captured AJAX response.

## Start here for agents

Read [SCENARIOS.md](SCENARIOS.md) before building a request or integrating Hobot. It shows how to select JSON fields, run browser clicks and waits, capture AJAX responses, set request headers, download binary files, and [send concurrent requests through proxy pools](SCENARIOS.md#use-proxies-and-run-operations-concurrently).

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

To load the page in Chrome and return the visible text of its heading, wait for the heading to appear:

```sh
curl -sS http://127.0.0.1:3030/fetch \
  -H 'Content-Type: application/json' \
  -d '{
    "mode": "browser",
    "request": {"url": "https://example.com"},
    "steps": [{"action": "wait_for", "selector": "h1"}],
    "result": {"type": "text", "selector": "h1"}
  }'
```

The browser result has `"status":200` and `"body":"Example Domain"` (along with response headers). Browser mode starts Chrome on its first request, reuses it, and isolates each scenario's browser context.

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

## Recipes

### Set request headers

Headers for the target belong inside `request.headers`; the outer curl header describes the API request. Replace the documentation-only URL with an authorized endpoint:

```sh
curl -sS --fail-with-body http://127.0.0.1:3030/fetch \
  -H 'Content-Type: application/json' \
  -d '{
    "mode": "plain",
    "request": {
      "url": "https://api.example.invalid/catalog",
      "headers": {
        "User-Agent": "CatalogClient/1.0",
        "Accept": "application/json",
        "X-Trace-Id": "catalog"
      }
    }
  }'
```

Plain mode accepts arbitrary valid string-valued headers, including `User-Agent`, `Accept` and application headers. Header names are case-insensitive. Go owns transport framing; this is not a raw wire-header API. No donor-facing identity is chosen for the caller: set the desired User-Agent explicitly. Across an origin change (scheme, hostname or effective port), supplied headers are stripped, including custom API keys, cookies and User-Agent. Same-origin redirects retain them. A cross-origin redirect that would resend a body is returned without following it.

Browser mode accepts only `Accept`, `Accept-Language` and `User-Agent`; `Cookie`, `Authorization` and arbitrary application headers are rejected. User-Agent applies to HTTP requests and `navigator.userAgent` within the operation and does not persist to the next operation. An omitted or explicitly empty User-Agent uses the Chromium default. Browser header keys that differ only by case are rejected as duplicates. It does not configure User-Agent Client Hints or `navigator.platform`. The other two headers use Chromium extra headers for the page and its requests, including other origins; Chromium can replace them for particular request types. In the local Chromium fixture, navigation uses Chromium's own Accept while page `fetch` uses the supplied Accept. Use plain mode when the exact Accept value is required at an HTTP endpoint. Browser cookies come from the isolated page context, with no caller-supplied cookie header API.

The API's HTTP status describes the service. HTTP 200 with `{"status":403,...}` means the target answered 403; service HTTP 400/502/503 with `{"error":"..."}` means the operation failed. Check both layers before parsing or saving `body`. See the [binary decoding example and agent scenarios](SCENARIOS.md#download-bytes-without-saving-an-error-page).

### Ordered HTTP requests

Plain mode accepts one request or a chain. Requests in a chain run in order and share cookies; the result describes the final response. Replace the `.invalid` URLs and payload with endpoints you are authorized to call:

```sh
curl -sS http://127.0.0.1:3030/fetch \
  -H 'Content-Type: application/json' \
  -d '{
    "requests": [
      {"url": "https://api.example.invalid/session"},
      {"method": "POST", "url": "https://api.example.invalid/items", "body": {"page": 2}}
    ]
  }'
```

### Binary HTTP responses

For files or other arbitrary bytes, set `body_encoding` to `base64` on a plain operation:

```json
{"body_encoding":"base64","request":{"url":"https://files.example.invalid/photo"}}
```

The single result includes `"body_encoding":"base64"`, and `body` contains standard padded base64. Decode it to recover the exact response bytes, including invalid UTF-8. For example, bytes `ff d8 ff` produce `"body":"/9j/"`. The option also applies to the final response of a `requests` chain, upstream HTTP errors, and empty bodies. The final plain/base64 response defaults to a 100 MiB (104857600 byte) server-side source-body limit, checked before encoding and after Go's automatic HTTP decompression. Chunked responses without Content-Length are bounded too. An oversized body returns service HTTP 502 with only an `error`, never partial base64. HTTP transport decompression otherwise follows Go's normal behavior.

Configure the byte limit with `go run . serve --plain-base64-limit 104857600`, or `HOBOT_PLAIN_BASE64_LIMIT=104857600 docker compose up --build -d`. For `docker run`, append `serve --addr 0.0.0.0:3030 --allow-wildcard --plain-base64-limit 104857600` after the image name. It must be a positive integer below MaxInt64; invalid values fail startup. API callers cannot set or raise this limit. Intermediate chain responses and ordinary text responses keep their 4 MiB limit; JSON extraction and browser limits are unchanged.

Base64 uses `4 * ceil(bytes / 3)` characters, about 4/3 of the source size: 100 MiB becomes 139810136 characters (about 133.33 MiB), plus the JSON envelope. Size client response buffers and reverse-proxy limits accordingly. Bodies are buffered before encoding and JSON serialization, so peak process memory is higher than source plus encoded size, including transient read/encoding buffers and garbage collection. Twenty simultaneous 100 MiB bodies alone total 1.95 GiB raw plus 2.60 GiB encoded; temporary copies and JSON buffers can take the process well above 4.56 GiB. The existing per-host default of 20 is not a global memory budget: other hosts have independent slots, and serialization may outlive a host slot. Use the existing `--host-concurrency` / `HOBOT_HOST_CONCURRENCY` and caller concurrency controls to fit available memory; the 100 MiB default does not guarantee twenty maximum-sized downloads fit a small machine.

Omitting the option or setting it to an empty string preserves the existing text response and omits the response marker. Unsupported encodings and combinations with browser mode or named `results` return HTTP 400.

### Click and capture an AJAX response

Replace the URL, CSS selector, method, and exact response URL with values from your page. The response wait is registered before the click:

```sh
curl -sS http://127.0.0.1:3030/fetch \
  -H 'Content-Type: application/json' \
  -d '{
    "mode": "browser",
    "request": {"url": "https://site.example.invalid/catalog"},
    "steps": [{
      "action": "click",
      "selector": "button.load-more",
      "wait_for_response": {
        "method": "GET",
        "url": "https://site.example.invalid/api/items?page=2",
        "save_as": "items"
      }
    }],
    "result": {"type": "response_body", "from": "items"},
    "timeout_ms": 15000
  }'
```

To check the recipe locally without an external site, run the browser integration test that exercises the same click-and-capture behavior:

```sh
HOBOT_REQUIRE_CHROME=1 go test -v -run '^TestBrowserRunsClickAndReturnsAjaxBody$' .
```

### Multiple results and JSON fields

Use `results` to return several values from one operation. Select page HTML or text, captured response bodies, or typed JSON values from an HTTP response, an Ajax response, or data embedded in a page. See [scenario examples and the result contract](SCENARIOS.md).

## HTTP API

Send one JSON document with `Content-Type: application/json` to `POST /fetch`. Unknown fields and extra JSON documents are rejected.

| Field | Description |
| --- | --- |
| `mode` | `plain` (default) or `browser` |
| `request` | One request; required for `browser`, mutually exclusive with `requests` |
| `requests` | Ordered requests for `plain` mode |
| `steps` | Browser `click` or `wait_for` actions, each with a CSS `selector`; `click` may include `wait_for_response` |
| `result` | One result: `html` (default), visible `text`, or a captured `response_body` |
| `results` | Named selections. Plain mode supports `json_value`; browser mode also supports HTML, text and captured bodies |
| `proxy` | Optional name of a configured proxy or rotating pool for the whole operation |
| `body_encoding` | Optional `base64` for a single-result plain operation; encodes the final response bytes in `body` and adds the same field to the response |
| `timeout_ms` | Operation timeout in milliseconds; defaults to 10000 and accepts 1–300000 |

Requests require an HTTP(S) URL. The method defaults to `GET`; allowed methods are GET, HEAD, POST, PUT, PATCH, DELETE, and OPTIONS. Headers are string-valued. A string body is sent as-is; an object or array is sent as JSON and gets `Content-Type: application/json` unless supplied. Plain mode accepts 1–8 requests. A plain request may set `cloudflare` to `true` to solve Cloudflare and apply the pass; see [Cloudflare bypass](#cloudflare-bypass). Browser mode requires exactly one GET request without a body and supports only `Accept`, `Accept-Language`, and `User-Agent` headers. A `wait_for` action waits for its element to become visible. `wait_for_response` matches the exact method and URL and saves the response using `save_as`; `response_body` selects it using `from`. HTML and text results include the current document status and headers; a captured response includes the matched response status and headers.

A single-result fetch returns JSON with the upstream `status`, `headers` (header names mapped to arrays of strings), and `body`. An upstream HTTP error such as 403 or 429 is still a normal fetch result (the service responds with HTTP 200); errors generated by hobot use an HTTP 4xx or 5xx status and an `error` field. Plain mode strips supplied headers when a redirect crosses origins. If a cross-origin redirect would resend a request body, hobot returns that redirect response from the upstream instead.

Limits: request JSON 1 MiB; ordinary response body or extracted results 4 MiB; final plain/base64 source body 100 MiB by default (server configurable); HTTP and embedded JSON sources up to 16 MiB when extracting values; browser scenario 16 steps; CSS selector 1024 characters; saved response name 64 characters. Chromium defaults to one simultaneous scenario. Browser requests beyond its configured capacity receive HTTP 503.

### Proxy routes and concurrency

Start the server with `hobot serve --proxy-config /path/to/proxies.json`:

```json
{
  "max_concurrency": 4,
  "browser_concurrency": 2,
  "proxies": {
    "east": "http://127.0.0.1:8081",
    "west": "socks5://127.0.0.1:1082"
  },
  "pools": {
    "outbound": ["east", "west"]
  }
}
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

The service shares a per-host operation limit between plain HTTP and Chromium. It allows up to 20 concurrent operations by default, configurable with `serve --host-concurrency <positive-integer>`, and spaces operation starts by 250 ms. The limit covers hosts listed in `request` or `requests`. Each chain reserves its listed hosts for the full operation. Redirect targets and browser subresources do not acquire their own host slots.

Plain HTTP retries a single bodyless GET or HEAD once after 250 ms on a temporary network failure or upstream 502, 503, or 504. The same operation deadline applies to both attempts. A response with `Retry-After` or `Cf-Mitigated` is returned immediately. Request chains, browser scenarios, and responses from a different host are never replayed.

Three consecutive temporary failures attributed to the requested host in single-request operations without browser steps open the circuit for that host and outbound route for 30 seconds. After that, one operation can probe recovery. A chain updates each recovering host from the last attributable outcome in that chain. A saturated host or open circuit returns service HTTP 503 with an `error` field. An upstream 503 still appears in the fetch result's `status` field.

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
