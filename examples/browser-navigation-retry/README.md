# Retry the initial browser navigation

Use [request.json](request.json) only for an initial GET URL that is safe to repeat.
The included [local page](site/index.html) contains these selectors. With native
Hobot running, start `python3 -m http.server 8081 --bind 127.0.0.1 --directory examples/browser-navigation-retry/site`, replace the reserved URL in the request with
`http://127.0.0.1:8081/`, and send it to `POST /fetch` with
`Content-Type: application/json`. This static page always succeeds; the Chromium
regressions below supply the temporary failure and action counters.

If the initial document returns 503 then 200, Chromium navigates twice and clicks
`#details` once. A failed click, later navigation, captured response or extraction
never repeats navigation or steps. Exhaustion returns the last document's status,
headers and HTML without running steps. No policy means one navigation.

The existing retry policy bounds apply. Completed, explicitly selected HTTP responses can retry in browser mode.
Navigation errors and attempt timeouts are terminal by default; the separate
[`errors` opt-in and executable fixture](../explicit-retry/) allow only proven
pre-response failures, before any redirect, source-document commit or scenario action. `attempt_timeout_ms` caps each initial navigation, while the overall
budget also covers startup, host admission, delays, steps and extraction. All
attempts keep one isolated browser context, its cookies and its proxy. Every
additional navigation passes the shared host pacer. Foreign redirected hosts,
403 and any Cf-Mitigated header remain terminal. Retry-After on 5xx prevents
replay; explicitly selected 429 uses the existing bounded Retry-After rules.

Run the local Chromium regressions with:

```sh
HOBOT_REQUIRE_CHROME=1 go test -run 'TestBrowser.*Policy|TestBrowserInitialNavigationPolicy' .
```
