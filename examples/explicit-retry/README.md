# Explicit POST and initial browser error retries

Start a native local Hobot server from the repository root:

```sh
go run . serve
```

In another terminal, run each self-checking example:

```sh
go run ./examples/explicit-retry
go run ./examples/explicit-retry -browser
```

Use `-api http://127.0.0.1:PORT/fetch` for a different native API port. Each example starts its own loopback upstream and sends one scenario API call. The browser example first warms Chromium outside its short navigation budget. No protected source, external session, solver or proxy is involved

The POST example sends a read-only JSON query. Its first response is lost after the upstream completes the read. The caller guarantees safe identical replay with `retry_policy.read_only_post:true` and selects `errors:["transport"]`, `statuses:[]`. It verifies two POST calls with the original body, Content-Type and custom header, then returns `read recovered`

The browser example selects `errors:["timeout"]`, `statuses:[]`. Its first GET never sends headers; the 500ms attempt timeout stops it, then a second GET recovers. Only then does Hobot click once and capture the resulting 503 response as `action once`. That AJAX status does not trigger retry. The example verifies two initial GETs, one action and zero overlapping upstream attempts

Both examples use attempts 2, backoff_ms 100, overall_timeout_ms 5000 and attempt_timeout_ms 500; max_backoff_ms remains 30000. They print the exact submitted Operation and checked counters. Browser errors omitted means no error replay; POST errors omitted also means no error replay. Existing plain GET/HEAD keep their old error defaults; explicit errors [] disables error replay in every mode. statuses retains its independent default [502,503,504]

401/403, any Cf-Mitigated header, parent cancellation, overall expiry and unselected failures remain terminal. Browser errors after headers, redirects or document commit, aborted/uncertain navigation, TLS/permanent DNS and failures in actions/extraction never qualify. No retry is promised merely because attempts remain: the next wait/pacer may exceed the remaining overall budget, or navigation safety/stopping may not be provable. POST policy rejects chains, Cloudflare and redirect_hosts; cross-origin redirects including port changes stop before forwarding

[Full contract and error classes](../../README.md#explicit-read-only-post-and-failure-selection) · [Agent scenarios](../../SCENARIOS.md)

Run deterministic HTTP/Chromium regressions locally:

```sh
HOBOT_REQUIRE_CHROME=1 go test -race -shuffle=on -count=1 -run 'TestExplicit|TestBrowserExplicit' .
```

Chromium may transparently retry a GET when a socket closes inside one navigation. The transport regression uses Fetch.failRequest on a loopback URL to inject one terminal CDP error per Navigate; it counts navigation commands independently of HTTP requests. Step execution is always counted separately
