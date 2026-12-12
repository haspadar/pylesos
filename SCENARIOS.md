# Hobot scenarios

See [Examples](examples/) for runnable request files and recipe guidance. Send one JSON document with `Content-Type: application/json` to `POST /fetch`.

## Choose a source

| Data you need | Scenario |
| --- | --- |
| An HTTP response or the final response of an HTTP chain | Use `mode: "plain"` with `request` or `requests` |
| Values from a JSON endpoint | Use `plain` with named `json_value` results |
| Page HTML | Use `browser` with an `html` result |
| Text that appears after a click | Use `click`, `wait_for` and a `text` result |
| JSON stored in the page DOM | Use `browser` and `json_value` with a CSS `selector` |
| A response triggered by a click | Use `click` with `wait_for_response`, then `response_body` or `json_value` |

Use `results` to request one or more named values. For a single string in the legacy `body` field, use `result` in browser mode or omit the selection in plain mode.

## Use proxies and run operations concurrently

See [the example](examples/proxy-routing/).

## Send target request headers

See [the example](examples/request-headers/).

## Download bytes without saving an error page

See [the example](examples/binary-download/).

## Bound upstream silence independently

Use a short idle limit and a longer overall deadline for plain transfers that may take time while still making progress:

```json
{
  "mode": "plain",
  "timeout_ms": 6000,
  "idle_timeout_ms": 1000,
  "request": {"url": "https://files.example.invalid/export"}
}
```

A three-second body transfer succeeds when reads arrive less than one second apart; a silent upstream fails after the idle interval. The overall six-second deadline still caps the complete operation and any eligible retry. Zero or omission disables idle control; positive values are plain-only integers up to 300000. Check service HTTP 504 with `error` separately from an upstream HTTP status in a successful API result.

The first phase waits for complete response headers from transport entry, including connect and request transmission. Partial headers do not reset it. Body timing observes nonempty transport reads, before automatic gzip decompression with the standard HTTP transport. Redirects and each chain request restart the idle interval while keeping the overall deadline and proxy. See [phase precision and retry rules](README.md#independent-overall-and-idle-limits).

## Let the client own retries

Use top-level `"retry": false` in a plain operation to return the first outcome. Omission and `true` retain the existing bounded retry policy; they do not enable retries for chains, writes, HTTP 403/challenge refusals or browser scenarios. Explicit browser `retry`, null and non-booleans return API HTTP 400. Plain chains accept the option without being replayed. Upstream 503 remains API HTTP 200 with `status: 503` and the existing response format, including the single-result fallback for named selections on upstream refusal. Host policies, solving and the assigned proxy remain unchanged. See the [runnable example](examples/retry-control/).

## Parallel file downloads

See [the example](examples/binary-download/README.md#parallel-file-downloads).

## Fetch a page behind Cloudflare

See [the example](examples/cloudflare/).

## Read values from an HTTP JSON endpoint

See [the example](examples/http-json/).

## Read JSON embedded in a page

See [the example](examples/embedded-json/).

## Return HTML and a value from AJAX

See [the example](examples/ajax-capture/).

## Result contract

| Type | Additional fields | Value |
| --- | --- | --- |
| `html` | None | Final page HTML |
| `text` | `selector` | Visible element text |
| `response_body` | `from` | Saved HTTP response body as a string |
| `json_value` in plain mode | `pointer` | Value in the final HTTP response |
| `json_value` in browser mode | `pointer` and either `selector` or `from` | Value in the element text or saved response |

`from` must match a step's `save_as`. A [JSON Pointer](https://www.rfc-editor.org/rfc/rfc6901.html) is an exact path. For example, `/items/0/price` selects the first item's price, and `""` selects the whole document. Escape `/` as `~1` and `~` as `~0` in keys.

- Send `result` or `results`. A named result object has 1–8 entries. Plain mode supports only `json_value` entries
- Names are limited to 64 bytes; selectors and JSON Pointers to 1024 bytes. One deadline covers the steps and extraction
- A final HTTP JSON source may be up to 16 MiB. Distinct embedded JSON sources may total up to 16 MiB. Saved Ajax bodies remain limited to 4 MiB in total. Encoded result values are limited to 4 MiB in total
- An invalid request or pointer syntax returns HTTP 400. Invalid source JSON, duplicate keys, or a missing path returns a service error with the result name, without partial named values. A present JSON `null` is a valid result
- An upstream error status, block page, or response without content during initial browser navigation skips the scenario steps and retains the single-result response shape. Check the service HTTP code and the upstream `status` before reading `results`

## Check the scenarios locally

```sh
HOBOT_REQUIRE_CHROME=1 go test -count=1 -run 'TestPlainRetryOptionDelayed503|TestRetryOption|TestPlainHeadersAcrossRedirects|TestBrowserUserAgentMatchesNetworkAndPage|TestBrowserRejectsUnsupportedHeaders|TestPlainBase64|TestPlainExtractsFromLargeJSONResponse|TestBrowserExtractsJSONFromHiddenElement|TestBrowserRunsClickAndReturnsAjaxBody' .
```

The tests use local pages and JSON endpoints, including documents larger than 4 MiB. Header fixtures inspect actual network headers and page JavaScript; they do not call external sites.
