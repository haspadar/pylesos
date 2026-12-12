# Diagnose an authorized source

Build the native CLI and run a complete example against a stable local page. Chromium must be installed. The example creates an ephemeral loopback server and adjusts the [plan](plan.json) to its port; no external source is contacted

```sh
go build -o /tmp/hobot .
go run ./examples/diagnose -hobot /tmp/hobot -output /tmp/fixture-operation.json
```

The new output file contains an ordinary `POST /fetch` Operation. Its loopback URL is illustrative: the example stops its fixture when finished. Use a new output path on each run; existing files are never overwritten

For your own or explicitly authorized source, edit a copy of the plan and run:

```sh
hobot diagnose --plan plan.json --budget 60s --max-attempts 8
hobot diagnose --plan plan.json --json
hobot diagnose --plan plan.json --select browser-text --output operation.json
```

## Guide for agents

1. Establish authorization and the data required: HTML, original binary bytes, HTTP JSON, rendered DOM or an Ajax response. Use a local fixture while designing steps and checks
2. Start with one `plain` case. For original bytes use `body_encoding: "base64"`; checks operate on decoded bytes. For HTTP JSON use the normal named `json_value` results and JSON Pointer
3. Add a `browser` case when JavaScript or DOM extraction is required. Reuse an explicit `step_set` for `wait_for`, `click` and GET/HEAD `wait_for_response`. Choose `text`, `html`, `response_body` or named results through the normal Operation contract
4. Add only individual comparisons you need. `header_sets` share ordinary Accept, Accept-Language and User-Agent values. Inline headers and a named set cannot be combined. A case may reference a concrete `proxy` name from `--config` (or legacy `--proxy-config`); pools and implicit environment proxies are excluded. Routes are parameters, not automatic escalation
5. Inspect source status, client status/phase, response chain and content check separately. A 200 page can be an unrelated page. `check` requires status plus `contains`, `content_type`, positive `min_bytes` or named `result` + `equals`. JSON equality is structural and preserves integer/decimal precision without expanding exponent powers. Exponents with more than 20 significant digits compare conservatively by their original numeric notation; equivalent alternative notation can fail rather than produce a false pass. `contains` and `min_bytes` check the single body; named outputs use `equals`
6. Select a case manually only after the data is correct. `--select NAME --output FILE` creates a public Operation with resolved headers/steps, explicit plain `retry:false`, and proxy by name. It stores no cookies or proxy credentials. The receiving service must configure that proxy name

Plans contain 1–16 unique named cases for the same URL. Cases run sequentially once each; defaults are a 60-second total budget and at most eight cases. The `diagnose` section of `--config` can override these shipped defaults; explicit CLI flags win. Serve and diagnose share effective `request_defaults`; per-operation fields still override them, and explicit idle zero is retained in exports. See the [configuration guide and local round-trip example](../configuration/). `retry_policy`, `retry:true`, request chains, bodies and `cloudflare:true` are rejected. Only GET/HEAD are allowed, and Chromium blocks other HTTP methods, including script requests and forms. New popup/worker/out-of-process frame targets are paused and closed before their scripts run, producing `child_target_blocked`; those scenarios are intentionally unsupported by diagnose. A GET can still have application side effects: use read-only authorized pages and fixtures

HTTP 401/403 or detected challenge stops the whole series. No remaining route, header set or solver runs. Detection covers `Cf-Mitigated: challenge` and `_cf_chl_opt`; it is not a universal protection classifier. A content-check failure must be inspected rather than treated as permission to bypass access controls

## Read the report

`source_status` belongs to the source, while `client_status`, `client_http_status`, `phase` and `error_kind` describe the local attempt. The HTTP-like client code is a diagnostic classification, not a call to a running Hobot API. An upstream refusal can therefore show source 403 with client classification 200 and `refusal`

A missing selector after successful navigation shows source 200, client timeout, phase `extraction` and `selector_unavailable`. Network silence shows phase `network` for plain, or `navigation` for Chromium. Steps have their own phase. The response chain includes observed statuses, including redirects; Chromium may also record a refused subresource. Solver chains are unavailable. Durations use wall-clock milliseconds

Text and `--json` show the selected Operation configuration and transport defaults. They omit response bodies, response headers, cookies, proxy endpoints, raw error messages and URL query/fragment. The exported Operation retains the supplied public query; credential-like query keys are rejected before execution. Use only public URLs and ordinary header values in plans. The key-name filter cannot detect arbitrary secrets in a public-looking query, path, selector or allowed header: the plan author must exclude them before diagnostics and export. The file is published atomically only after a complete write, with mode 0600 and no overwrite. TLS validation stays enabled; no client impersonation or automatic UA substitution is performed. Chromium background networking, component updates and prediction features are disabled for diagnosis as a best-effort reduction, not a network sandbox; tests deny unrelated proxy CONNECT traffic. Chromium can replace navigation Accept while applying the configured value to page fetches

Exit 0 means every requested case ran and passed. Exit 1 means an invalid plan, failed check/client, refusal or incomplete budget/attempt limit. JSON is still emitted for executed comparisons; errors go to stderr. A selected successful case can be exported even if a different comparison failed; the command then still exits 1. No case is automatically selected by status or speed

## Optional reference curl

Add a case with `"transport":"curl"` and a plain Operation, then explicitly pass `--enable-curl`. The installed curl runs with TLS validation, its default TLS/UA/headers and supplied ordinary headers; `.curlrc` and environment proxies are disabled. The same PlainFetcher owns cookies, redirects, limits and JSON extraction. The reference rejects nonzero `idle_timeout_ms`, including an inherited default; explicitly use zero in the case to disable it. Final headers are observed before body completion, informational 1xx are skipped, HTTP/2 and HTTP/3 dump versions are normalized for parsing without changing protocol negotiation, and raw transfer framing is decoded once by the shared HTTP reader. Output is bounded by the plain binary limit plus HTTP header allowance

Curl is a comparison transport, not a portable Hobot mode. It cannot be exported as a plain Operation. Use a passing plain/browser case for export

## Optional FlareSolverr control fixture

A `"transport":"flaresolverr"` case requires both `--flare-solverr http://127.0.0.1:8191` and `--control-fixture`. Both source and solver must use literal loopback addresses or localhost. This mode is limited to a trusted local control fixture and a GET HTML Operation on the solver's own route, without supplied headers, proxy, steps, result extraction, body encoding or idle limits

One `request.get` is sent to `/v1`. The returned `solution.status`, optional headers and rendered `solution.response` are checked without requesting a pass or fetching the source again. The solver owns its browser, TLS, UA, redirects, subrequests and any internal retries; the CLI cannot enforce read-only behavior or observe those internal attempts. A loopback initial URL does not prove that the solver stayed local after a redirect or script request. Use an imitation or an isolated controlled fixture that cannot redirect or request external resources. An external final `solution.url` is rejected, but that is an after-the-fact check, not a network sandbox. Diagnose never follows that returned URL or starts an external fallback. The local deadline bounds waiting; it does not prove that the external service stopped its work

A solver may return rendered HTML rather than original bytes. Cookies and UA from its solution are neither reused nor exported. A response without a clearance cookie is valid for this control comparison, unlike Hobot's regular pass acquisition, which requires a complete clearance and UA. The solver case cannot produce a portable Operation. It never runs after a refusal from another case
