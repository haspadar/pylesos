# Sucker scenarios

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

## Fetch a page behind Cloudflare

For a page behind Cloudflare, add `cloudflare` to a plain request. Sucker earns the pass through its FlareSolverr service and applies it as `Cookie` and `User-Agent` headers:

```json
{
  "request": {"url": "https://example.invalid/catalog", "cloudflare": true},
  "timeout_ms": 120000
}
```

Enable the solver at startup with `--flare-solverr`; without it the flag has no effect. Solving can take up to the per-attempt timeout, so give the request a generous `timeout_ms`. Browser mode does not support the flag. See [Cloudflare bypass](README.md#cloudflare-bypass).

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

Chromium locates the first matching element and reads its `textContent`, including for hidden elements such as scripts. The content must be valid JSON. JavaScript assignments such as `window.DATA = {...}` are outside this source format. Several pointers using the same selector share one read and validation. Sucker finds values without materializing the full document as an object tree.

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
SUCKER_REQUIRE_CHROME=1 go test -count=1 -run 'TestPlainExtractsFromLargeJSONResponse|TestBrowserExtractsJSONFromHiddenElement|TestBrowserRunsClickAndReturnsAjaxBody' .
```

The tests use local pages and JSON endpoints, including documents larger than 4 MiB.
