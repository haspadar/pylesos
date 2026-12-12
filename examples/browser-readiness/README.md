# Choose initial browser readiness

Run a native local Hobot server from the repository root, then run the fixture in
another terminal. Go and Chrome/Chromium are required

```sh
go run . serve --addr 127.0.0.1:3030
```

```sh
go run ./examples/browser-readiness -api http://127.0.0.1:3030/fetch
```

The example serves only a loopback page, with a JavaScript-generated telephone
link and an image that never responds. It warms Chromium, then sends one browser
Operation with `wait_until:load` and one with `wait_until:domcontentloaded`. Each
uses an initial navigation budget of 1500 ms and an overall budget of 10000 ms
with three permitted attempts. Load returns API 504 after the committed page
fails to finish; it cannot retry after commit. DOMContentLoaded returns API 200,
source 200, the `X-Fixture` header and HTML containing the generated telephone
link. The fixture verifies exactly two initial GETs total and prints measured
latencies. It closes the hanging resource with the operation's browser context

`wait_until` is browser-only and case sensitive. Omission retains load. It changes
only initial GET readiness, not step or extraction waits. Asynchronous fields may
still need explicit `wait_for`. Retry policy, redirects, refusal handling,
status/header attribution and cancellation keep their existing semantics. No
solver, route change or external content is used

A diagnostic browser case can use the same option; a selected passing case keeps
it in the exported Operation. Diagnose does not permit retry policies

```json
{"cases":[{"name":"dom","transport":"browser","operation":{"mode":"browser","wait_until":"domcontentloaded","request":{"url":"http://127.0.0.1:8081/card"}},"check":{"status":200,"contains":"tel:123"}}]}
```

Run local regressions, including final-document attribution and no scenario replay

```sh
HOBOT_REQUIRE_CHROME=1 go test -run 'TestBrowserReadiness|TestReadinessWatcher|TestBrowserReportsTheDocumentAfterNavigation|TestBrowserPolicyNeverReplaysAfterNavigation|TestBrowserPolicyRepeatsDocumentWithFragment' .
```
