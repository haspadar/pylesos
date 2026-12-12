# Hobot scenarios

Send one JSON document with `Content-Type: application/json` to `POST /fetch`. The client defines the requests, browser steps, and output field names. Browser steps run in order, and page results are read after the last step.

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

The operator defines proxy and pool names in the [server configuration](README.md#proxy-routes-and-concurrency). Use those names in the top-level `proxy` field. This example takes the next exit from the `outbound` pool:

```json
{
  "mode": "browser",
  "proxy": "outbound",
  "request": {"url": "https://example.invalid/catalog"},
  "result": {"type": "html"}
}
```

To run two jobs through specific endpoints, send separate concurrent `POST /fetch` requests with `"proxy": "east"` and `"proxy": "west"`. Use the pool name in both requests to let the service select their endpoints in round-robin order across all callers. The same field works in `plain`, including a chain defined with `requests`. Each operation keeps its assigned exit for its entire lifetime. In plain mode this covers the HTTP chain, redirects and automatic retry. In browser mode it covers navigation, page requests and subresources.

Use concurrent HTTP calls for independent operations. Items in `requests` run sequentially as one plain operation. The server applies its per-host limit and pacing, plus any configured global limit. To overlap browser operations, set `browser_concurrency` in the configuration or pass `--browser-concurrency` at startup. The browser limit defaults to one. A full limit returns service HTTP 503 with an `error` field.

An unknown name returns HTTP 400. A browser route must use endpoints without URL credentials. Operations using a configured proxy cannot also request `cloudflare: true`.

## Send target request headers

Use this plain operation for a JSON endpoint, replacing the `.invalid` URL with an authorized endpoint:

```json
{
  "mode": "plain",
  "request": {
    "url": "https://api.example.invalid/catalog",
    "headers": {
      "User-Agent": "CatalogClient/1.0",
      "Accept": "application/json",
      "X-Trace-Id": "catalog"
    }
  }
}
```

These are target headers, separate from `Content-Type: application/json` on the API call. Plain accepts valid string-valued headers. Same-origin redirects retain supplied headers; a change of scheme, hostname or effective port strips them all. A cross-origin redirect that would replay a body is returned as the target response instead of being followed.

Browser accepts only `User-Agent`, `Accept` and `Accept-Language`. Its User-Agent is shared by HTTP requests and `navigator.userAgent`, scoped to one operation. An omitted or explicitly empty User-Agent uses the Chromium default. Header keys that differ only by case are rejected as duplicates. This does not set Client Hints or `navigator.platform`. Extra headers apply to page requests, including other origins, but Chromium may replace them: local tests observe its own Accept on navigation and the supplied Accept on page `fetch`. Choose plain for an endpoint requiring an exact Accept. Browser rejects arbitrary headers, Authorization and Cookie; cookies are managed by its isolated context. See [the full header contract](README.md#set-request-headers).

## Download bytes without saving an error page

Request response-body encoding at the operation level, not inside `request`:

```json
{
  "mode": "plain",
  "body_encoding": "base64",
  "request": {
    "url": "https://files.example.invalid/photo",
    "headers": {
      "User-Agent": "MediaReader/1.0",
      "Accept": "application/octet-stream"
    }
  }
}
```

The API returns HTTP 200 for target responses, including target HTTP 403 or 404. Service failures instead return HTTP 4xx/5xx and an `error` field. Do not treat an API HTTP 200 as a successful download. The response marker `body_encoding: "base64"` also appears on encoded target error bodies; validate `status` before decoding or writing a file.

For example, save this as `download.php` and run `php download.php` with PHP's curl extension. Replace the target URL before running. The client does not follow redirects of the API itself, checks both statuses and the encoding marker, validates base64, and writes to a caller-chosen path only after validation:

```php
<?php

$handle = curl_init('http://127.0.0.1:3030/fetch');
if ($handle === false) {
    throw new RuntimeException('Cannot initialize HTTP client');
}
curl_setopt_array($handle, [
    CURLOPT_POST => true,
    CURLOPT_HTTPHEADER => ['Content-Type: application/json'],
    CURLOPT_POSTFIELDS => json_encode([
        'mode' => 'plain',
        'body_encoding' => 'base64',
        'request' => [
            'url' => 'https://files.example.invalid/photo',
            'headers' => ['User-Agent' => 'MediaReader/1.0', 'Accept' => 'application/octet-stream'],
        ],
    ], JSON_THROW_ON_ERROR),
    CURLOPT_RETURNTRANSFER => true,
    CURLOPT_FOLLOWLOCATION => false,
    CURLOPT_TIMEOUT => 30,
]);
$response = curl_exec($handle);
$serviceStatus = curl_getinfo($handle, CURLINFO_RESPONSE_CODE);
if ($response === false || $serviceStatus !== 200) {
    throw new RuntimeException('Fetch service failed: HTTP ' . $serviceStatus);
}
$result = json_decode($response, true, 512, JSON_THROW_ON_ERROR);
if (!is_array($result) || !is_int($result['status'] ?? null)
    || $result['status'] < 200 || $result['status'] >= 300
    || ($result['body_encoding'] ?? null) !== 'base64'
    || !is_string($result['body'] ?? null)) {
    throw new RuntimeException('Target failed or response encoding is invalid');
}
$bytes = base64_decode($result['body'], true);
if ($bytes === false || base64_encode($bytes) !== $result['body']) {
    throw new RuntimeException('Invalid base64 response');
}
if (file_put_contents('download.bin', $bytes) !== strlen($bytes)) {
    throw new RuntimeException('Cannot write download');
}
```

The option preserves arbitrary bytes, including invalid UTF-8. It applies to the final plain response, including empty bodies, with a default 100 MiB (104857600 byte) source-body limit before encoding and after automatic transport decompression. The server configures it with `serve --plain-base64-limit` or Compose `HOBOT_PLAIN_BASE64_LIMIT`; API callers cannot override it. Oversized responses fail with service HTTP 502 and only `error`, without partial base64. Base64 adds about 4/3 overhead (`4 * ceil(bytes / 3)` characters); allow about 133.33 MiB plus JSON for a 100 MiB body. See [server configuration and memory capacity guidance](README.md#binary-http-responses) before raising concurrent downloads. Intermediate chain responses and ordinary text remain limited to 4 MiB. It is not supported with browser mode or named `results`. HTTP transport decompression still follows Go's normal behavior.

## Parallel file downloads

Run `go run . serve` for the default 20 operations per source host, or `go run . serve --host-concurrency 8` for an explicit limit. With Compose, use `docker compose up --build -d` for the default or `HOBOT_HOST_CONCURRENCY=8 docker compose up --build -d` for an explicit limit.

Clients may send concurrent plain file operations with `body_encoding: "base64"`. Plain and browser share the configured host slots, including operations waiting to start. Starts remain spaced by 250 ms per host; each other host has independent slots and pacing. A full host returns service HTTP 503 with `error`, so check that before decoding the file. Chromium defaults to one active scenario. See [browser and global limits](#use-proxies-and-run-operations-concurrently) to configure concurrency. Chains reserve every listed source host for the full operation; redirects and page subresources do not acquire extra slots.

## Fetch a page behind Cloudflare

For a page behind Cloudflare, add `cloudflare` to a plain request. Hobot earns the pass through its FlareSolverr service and applies it as `Cookie` and `User-Agent` headers:

```json
{
  "request": {"url": "https://example.invalid/catalog", "cloudflare": true},
  "timeout_ms": 120000
}
```

Enable the solver at startup with `--flare-solverr`; without it the flag has no effect. Solving can take up to the per-attempt timeout, so give the request a generous `timeout_ms`. Browser mode does not support the flag. A configured solver must return a transferable pass containing a nonempty `cf_clearance` and User-Agent. Even if the solver loads the target page, a response without that cookie fails with `incomplete pass`: Hobot requests a pass, not the solver's page body. If ordinary HTTP succeeds with the required request headers, use plain without the flag. See [Cloudflare bypass](README.md#cloudflare-bypass).

## Read values from an HTTP JSON endpoint

```json
{
  "request": {"url": "https://example.invalid/api/listings"},
  "results": {
    "first": {"type": "json_value", "pointer": "/items/0"},
    "total": {"type": "json_value", "pointer": "/total"}
  }
}
```

If `/items/0` is an object and `/total` is a number, `results.first` is an object and `results.total` is a number. For a request chain, the source is the body of the final response. A final redirect, HTTP error, HEAD response, or 204/205 response retains the single-result response shape so callers can inspect the status and body. JSON extraction accepts identity and gzip content encoding.

## Read JSON embedded in a page

Suppose the page includes a data element:

```html
<script id="page-data" type="application/json">
{"listing":{"title":"Example","price":150}}
</script>
```

Select the element with CSS and select values within its JSON with JSON Pointer:

```json
{
  "mode": "browser",
  "request": {"url": "https://example.invalid/listings/42"},
  "results": {
    "listing": {
      "type": "json_value",
      "selector": "script#page-data",
      "pointer": "/listing"
    },
    "price": {
      "type": "json_value",
      "selector": "script#page-data",
      "pointer": "/listing/price"
    }
  }
}
```

Chromium locates the first matching element and reads its `textContent`, including for hidden elements such as scripts. The content must be valid JSON. JavaScript assignments such as `window.DATA = {...}` are outside this source format. Several pointers using the same selector share one read and validation. Hobot finds values without materializing the full document as an object tree.

## Return HTML and a value from AJAX

```json
{
  "mode": "browser",
  "request": {"url": "https://example.invalid/listings/42"},
  "steps": [
    {
      "action": "click",
      "selector": "button.show-phone",
      "wait_for_response": {
        "method": "POST",
        "url": "https://example.invalid/api/listings/42/contact",
        "save_as": "contact_response"
      }
    },
    {"action": "wait_for", "selector": ".listing-details"}
  ],
  "results": {
    "content": {"type": "html"},
    "phone": {
      "type": "json_value",
      "from": "contact_response",
      "pointer": "/contact/phone"
    }
  },
  "timeout_ms": 15000
}
```

If the Ajax body contains `{"contact":{"phone":"+12025550142"}}`, read `results.phone` and `results.content`. For named browser results, top-level `status` and `headers` describe the final document.

The response wait is registered before the click. Match the method and full URL, including its query string. If a click updates text in an already visible element, a visibility wait can finish before the text changes. Use a selector that matches only after the update, or wait for the corresponding network response.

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
HOBOT_REQUIRE_CHROME=1 go test -count=1 -run 'TestPlainHeadersAcrossRedirects|TestBrowserUserAgentMatchesNetworkAndPage|TestBrowserRejectsUnsupportedHeaders|TestPlainBase64|TestPlainExtractsFromLargeJSONResponse|TestBrowserExtractsJSONFromHiddenElement|TestBrowserRunsClickAndReturnsAjaxBody' .
```

The tests use local pages and JSON endpoints, including documents larger than 4 MiB. Header fixtures inspect actual network headers and page JavaScript; they do not call external sites.
