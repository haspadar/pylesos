# pylesos

pylesos is a Go service that fetches HTTP resources and JavaScript-rendered pages. Its local HTTP API supports ordered HTTP request chains with shared cookies and browser scenarios that interact with a page and return its HTML, selected text, or a captured response body.

## Architecture

`FetchHandler` validates the JSON request and sets an operation deadline. The `Fetcher` interface connects the handler to the plain HTTP and Chromium adapters. HTTP contract tests can supply a fake fetcher without Chrome; browser integration tests separately exercise real Chromium scenarios. These components currently live in one Go package.

## Requirements

- Go 1.27.5
- Chrome or Chromium installed for browser requests and browser tests
- Make, Bash, and Git to run `make check`
- CGO and a C compiler for race-enabled tests

## Quick start

Start the service on its loopback default address:

```sh
go run . serve
```

In another terminal, fetch `https://example.com` with a plain HTTP request:

```sh
curl -sS http://127.0.0.1:3030/fetch \
  -H 'Content-Type: application/json' \
  -d '{"request":{"url":"https://example.com"}}'
```

The API responds with JSON containing the upstream `status`, `headers`, and `body`.
The standalone `go run . fetch <url>` command also performs a direct GET and writes the response body to stdout.

## HTTP API

Send one JSON document with `Content-Type: application/json` to `POST /fetch`. Unknown fields and extra JSON documents are rejected. The default mode is `plain`.

An operation accepts:

| Field | Description |
| --- | --- |
| `mode` | `plain` (default) or `browser` |
| `request` | One request; required for `browser` and mutually exclusive with `requests` |
| `requests` | Ordered array of requests for `plain` mode |
| `steps` | Browser actions: `click` or `wait_for`, each with a CSS `selector`; a click may include `wait_for_response` |
| `result` | Browser result selection: page HTML by default, selected visible `text`, or a captured `response_body` |
| `timeout_ms` | Operation timeout in milliseconds; defaults to 10000 and accepts 1–60000 |

Each request has a required HTTP(S) `url`, optional `method` (defaults to `GET`), optional string-valued `headers`, and optional `body`. Allowed methods are GET, HEAD, POST, PUT, PATCH, DELETE, and OPTIONS. A string body is sent as-is; a JSON object or array is sent as JSON and gets `Content-Type: application/json` when no content type is supplied. Requests in a plain chain run in order and share cookies; the result describes the final response.

Illustrative request-chain example: replace the example.com endpoints and request data with the endpoints and payloads for your use case.

```sh
curl -sS http://127.0.0.1:3030/fetch \
  -H 'Content-Type: application/json' \
  -d '{
    "mode": "plain",
    "requests": [
      {"method": "GET", "url": "https://example.com/catalog"},
      {"method": "POST", "url": "https://example.com/api/items", "body": {"page": 2}}
    ]
  }'
```

Responses from the upstream site, including HTTP errors such as 403 or 429, are returned as a normal service JSON response with the upstream status. Service failures use an HTTP error status and an `error` field.

## Browser scenarios

Browser mode requires Chrome or Chromium installed. The service starts Chromium on its first browser request, reuses the process, and creates an isolated browser context for each scenario. One browser scenario runs at a time; while it is busy, another browser request receives HTTP 503. Plain requests remain available.

Illustrative browser example: replace the example.com endpoint, selectors, and request details with elements and endpoints from the target page.

```sh
curl -sS http://127.0.0.1:3030/fetch \
  -H 'Content-Type: application/json' \
  -d '{
    "mode": "browser",
    "request": {
      "url": "https://example.com/catalog",
      "headers": {"Accept-Language": "en-US"}
    },
    "steps": [
      {
        "action": "click",
        "selector": "button.more",
        "wait_for_response": {
          "method": "POST",
          "url": "https://example.com/api/items",
          "save_as": "items"
        }
      }
    ],
    "result": {"type": "response_body", "from": "items"},
    "timeout_ms": 15000
  }'
```

Browser requests must contain exactly one GET request without a body. Only `Accept`, `Accept-Language`, and `User-Agent` headers are supported. Each step uses a CSS selector. `wait_for` waits until its selected element is visible. `click` clicks the element; optional `wait_for_response` matches the exact method and URL and saves that response under `save_as`. The response wait is registered before the click runs.

`result.type` may be `html` (the default), `text`, or `response_body`. For `text`, provide a CSS `selector`; it returns the selected element's visible text. For `response_body`, `from` must name a response captured by a step. HTML and text results include the current document's status and headers; a captured response body includes the matched response's status and headers.

The JSON request is limited to 1 MiB. A response body or extracted HTML/text is limited to 4 MiB. Plain mode accepts 1–8 requests; browser mode accepts up to 16 steps. Selectors are limited to 1024 characters, and response names to 64 characters.

## Listen address

The default bind is `127.0.0.1:3030`. The API has no authentication. To listen on another interface, replace the documentation-only address `192.0.2.10` below with the trusted interface's IP address:

```sh
go run . serve --addr 192.0.2.10:3030
```

The server rejects unspecified addresses such as `0.0.0.0` and `::`. The selected interface must be reachable only by trusted clients; restrict access at the network level when needed. The bind address itself does not filter clients. Do not expose the service to untrusted networks.

For local visual debugging, `--headed` opens a visible Chromium window on the first browser request:

```sh
go run . serve --headed
```

Without this flag, Chromium runs headless. `--headed` is a server startup flag, not an API request field.

## Checks

Run the project checks with:

```sh
make check
```

The command verifies the linter configuration and Go formatting, requires Go packages, builds the service binary, runs static analysis and tests with the race detector and randomized test order, and reports coverage. The first run installs golangci-lint 2.16.0 under `.tools/`; network access is required for the tool and its Go dependencies. Locally, browser tests use Chrome or Chromium when available and skip when no executable is found unless the required mode is enabled.

Coverage reports are written to `.coverage/coverage.out` and `.coverage/coverage.html`; no coverage threshold is enforced. The build uses a temporary directory and leaves no binary in the checkout.

GitHub Actions runs the same `make check` on pull requests and pushes to `main` using `ubuntu-24.04`, its preinstalled Chrome, and the setup-go cache keyed by `go.sum`. CI sets `PYLESOS_REQUIRE_CHROME=1`: missing Chrome is a test failure, and browser startup or scenario errors always fail the tests. Both coverage reports must be present for the artifact upload to succeed.

To require browser integration tests locally as well:

```sh
PYLESOS_REQUIRE_CHROME=1 make check
```
