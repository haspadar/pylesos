# Use proxies and run operations concurrently

The operator defines proxy and pool names in the [server configuration](../../README.md#proxy-routes-and-concurrency). Use those names in the top-level `proxy` field. The [example config](proxies.json) defines two local proxy addresses. Set them to reachable proxy endpoints before running `hobot serve --proxy-config examples/proxy-routing/proxies.json`. This example takes the next exit from the `outbound` pool:

[Request body](request.json)

```sh
curl --json @examples/proxy-routing/request.json http://127.0.0.1:3030/fetch
```

To run two jobs through specific endpoints, send separate concurrent `POST /fetch` requests with `"proxy": "east"` and `"proxy": "west"`. Use the pool name in both requests to let the service select their endpoints in round-robin order across all callers. See the [plain request](plain-request.json) for a named endpoint. The same field works with a chain defined in `requests`. Each operation keeps its assigned exit for its entire lifetime. In plain mode this covers the HTTP chain, redirects and automatic retry. In browser mode it covers navigation, page requests and subresources.

Use concurrent HTTP calls for independent operations. Items in `requests` run sequentially as one plain operation. The server applies its per-host limit and pacing, plus any configured global limit. To overlap browser operations, set `browser_concurrency` in the configuration or pass `--browser-concurrency` at startup. The browser limit defaults to one. A full limit returns service HTTP 503 with an `error` field.

An unknown name returns HTTP 400. A browser route must use endpoints without URL credentials. Operations using a configured proxy cannot also request `cloudflare: true`.
