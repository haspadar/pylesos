# Hobot scenarios

See [Examples](examples/) for runnable request files and recipe guidance. Send one JSON document with `Content-Type: application/json` to `POST /fetch`.

## Diagnose a new authorized source

Use [the CLI guide and local fixture](examples/diagnose/) before choosing a scenario. `hobot diagnose --plan plan.json` compares explicitly listed transports and routes, checks the expected content, and separates source status from client phase. Select a passing plain/browser case with `--select NAME --output operation.json`. A 401/403 or challenge ends the entire plan

## Apply configuration defaults

Use the [single-file configuration guide](examples/configuration/) for administrator overrides and effective request defaults. Diagnose and serve should use the same config and request-default flags. Keep profile-specific timeout and retry requirements explicit in the Operation; explicit idle zero survives diagnostic export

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

## Read initial HTML before a slow image finishes

Use `"wait_until":"domcontentloaded"` on a browser Operation when the required
fields are available after parsing and DOMContentLoaded handlers. Omit it or use
`"load"` for the compatible default. [The executable loopback fixture](examples/browser-readiness/)
compares both modes with an image that never completes

```json
{"mode":"browser","wait_until":"domcontentloaded","timeout_ms":40000,"request":{"url":"http://127.0.0.1:8081/card"},"result":{"type":"html"}}
```

The option selects only initial main-document readiness. For later asynchronous
fields, explicitly wait for a suitable element. Do not emulate readiness with a
short timeout or retries after commit. `attempt_timeout_ms` with `retry_policy`
ends at the selected event; the whole-operation deadline remains active during
steps and extraction. Status/headers retain document or captured-response
attribution, and 401/403/challenge remain terminal. Diagnose browser plans and
exported Operations preserve the option, while diagnostic retries stay forbidden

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

A three-second body transfer succeeds when reads arrive less than one second apart; a silent upstream fails after the idle interval. The overall six-second deadline still caps the complete operation and any eligible retry. Explicit zero disables idle control; omission/null inherits the effective plain default (shipped zero); positive values are plain-only integers up to 300000. Check service HTTP 504 with `error` separately from an upstream HTTP status in a successful API result.

The first phase waits for complete response headers from transport entry, including connect and request transmission. Partial headers do not reset it. Body timing observes nonempty transport reads, before automatic gzip decompression with the standard HTTP transport. Redirects and each chain request restart the idle interval while keeping the overall deadline and proxy. See [phase precision and retry rules](README.md#independent-overall-and-idle-limits).

## Preserve default retry behavior

Omit both `retry` and `retry_policy` to retain one retry after 250ms for an eligible bodyless plain GET/HEAD on temporary transport failures or HTTP 502/503/504. HTTP 500 is terminal. `retry:true` is equivalent; `retry:false` returns the first outcome. Chains and browser scenarios are never replayed.

```json
{"request":{"url":"https://files.example.invalid/export"},"timeout_ms":10000}
```

## Control attempts and delay

Send one API operation; Hobot performs all upstream attempts:

```json
{
  "request":{"url":"https://files.example.invalid/export"},
  "retry_policy":{"attempts":3,"backoff_ms":500,"statuses":[500,502,503,504]},
  "attempt_timeout_ms":120000,
  "idle_timeout_ms":30000,
  "overall_timeout_ms":365000
}
```

The attempts include the first; delays are 500ms and 1000ms, capped by max_backoff_ms (default 30000). Statuses default to [502,503,504]; use [] for transport failures only. The total includes admission, attempts and delays; 361500ms covers three full 120-second attempts plus delays before overhead. The 365000ms total reserves some overhead and the separate 30-second idle timer detects upstream silence. Earlier cancellation or any shorter deadline can prevent later attempts. No extra implicit retry follows exhaustion, no exit changes during retries, and 403/challenge refusals are terminal. Retry-After remains terminal except for explicit 429 opt-in. See [field constraints and precedence](README.md#explicit-plain-retry-policy) and the [runnable local upstream fixture](examples/retry-policy/).

To opt into rate-limit retries on the same route, set `"retry_policy":{"attempts":2,"backoff_ms":500,"statuses":[429]}`. One API call can then receive 429 and recover to 200. Hobot waits for max(backoff, Retry-After), accepting delta seconds or HTTP dates. It never truncates the server pause to max_backoff_ms. A pause beyond 30 seconds or the remaining overall deadline returns the original 429. Without the header, it waits at least one second; malformed, empty or multiple values return the original 429. Cancellation interrupts the wait. Every extra attempt uses the shared host pacer, one host lease and the selected proxy. This does not enable challenge/403 retries or change other statuses with Retry-After. Run `go run ./examples/retry-policy -rate-limit` to verify the delay and recovery locally.

## Repeat a guaranteed read-only POST

Use `retry_policy.read_only_post:true` only when the caller guarantees that the POST has no side effects and identical replay remains safe after ambiguous completion. Set `errors` explicitly to select lost-response transport failures and/or timeouts; omission selects no POST errors

```json
{"request":{"method":"POST","url":"http://127.0.0.1:8081/search","body":{"query":"pear"}},"retry_policy":{"attempts":3,"backoff_ms":100,"read_only_post":true,"errors":["transport","timeout"],"statuses":[502,503,504]},"attempt_timeout_ms":1000,"overall_timeout_ms":4000}
```

The body, header contract, route, delays and shared budget are retained. Chains, Cloudflare and `redirect_hosts` cannot combine with POST policy. All cross-origin redirects stop before forwarding, including port changes and 307/308. Without this opt-in POST is never replayed by policy. See [field defaults and the caller guarantee](README.md#explicit-read-only-post-and-failure-selection)

## Retry initial browser errors before actions

```json
{"mode":"browser","request":{"url":"http://127.0.0.1:8081/page"},"retry_policy":{"attempts":3,"backoff_ms":100,"statuses":[],"errors":["transport","timeout"]},"attempt_timeout_ms":1000,"overall_timeout_ms":4000,"steps":[{"action":"wait_for","selector":"h1"}],"result":{"type":"text","selector":"h1"}}
```

`errors` is omitted by default in browser policy, selecting no navigation errors; `[]` explicitly disables error retries. Only known temporary Chromium transport failures or pre-response timeouts qualify. A timed-out navigation must stop completely before the next attempt. Any response headers, redirect, source-document commit, aborted or ambiguous navigation, TLS/permanent DNS failure makes error retry terminal. Steps and extraction run once after successful navigation and never cause replay

For both options `statuses` still defaults to [502,503,504], attempts include the first, and existing backoff and deadline fields apply. 401/403, challenge and unselected failures remain terminal; no route or identification changes recover a refusal. Even with attempts remaining, an unsafe/ambiguous navigation or a delay/pacer beyond the remaining overall budget prevents another attempt. The [full error classes and stop rules](README.md#initial-browser-navigation-retries) define the boundary. Run both [executable loopback examples](examples/explicit-retry/); Chromium may make transparent network exchanges within one navigation, so transport regressions inject one CDP failure per Navigate

## One attempt per parallel batch item

For independent concurrent downloads, send a separate operation per item with `retry:false`:

```json
{"retry":false,"request":{"url":"https://files.example.invalid/file-a"}}
```

```json
{"retry":false,"request":{"url":"https://files.example.invalid/file-b"}}
```

The client may send these API calls concurrently; each is one upstream attempt. Alternatively set `retry_policy:{"attempts":1,"backoff_ms":500}` without `retry`. Do not put batch items in `requests`: that field is a sequential chain. Check the API HTTP code separately from the result's upstream status. See [retry control](examples/retry-control/).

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
