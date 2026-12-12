# Send target request headers

Use this plain operation for a JSON endpoint, replacing the `.invalid` URL with an authorized endpoint:

[Request body](request.json)

```sh
curl --json @examples/request-headers/request.json http://127.0.0.1:3030/fetch
```

These are target headers, separate from `Content-Type: application/json` on the API call. Plain accepts valid string-valued headers. Header names are case-insensitive, and Go controls transport framing. Same-origin redirects retain supplied headers; a change of scheme, hostname or effective port strips them all. A cross-origin redirect that would replay a body is returned as the target response instead of being followed.

Browser accepts only `User-Agent`, `Accept` and `Accept-Language`. Its User-Agent is shared by HTTP requests and `navigator.userAgent`, scoped to one operation. An omitted or explicitly empty User-Agent uses the Chromium default. Header keys that differ only by case are rejected as duplicates. This does not set Client Hints or `navigator.platform`. Extra headers apply to page requests, including other origins, but Chromium may replace them: local tests observe its own Accept on navigation and the supplied Accept on page `fetch`. Choose plain for an endpoint requiring an exact Accept. Browser rejects arbitrary headers, Authorization and Cookie; cookies are managed by its isolated context. See [the HTTP API](../../README.md#http-api).
