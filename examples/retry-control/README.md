# Return the first outcome

Run against a local Hobot instance:

```sh
curl --fail-with-body --silent --show-error http://localhost:3030/fetch \
  -H 'Content-Type: application/json' --data-binary @examples/retry-control/request.json
```

Replace the target URL with your endpoint. The optional top-level boolean `retry: false` skips only Hobot's extra plain retryFetcher attempt, when the caller requires exactly one operation attempt. Omission or `true` preserves the existing single bodyless GET/HEAD policy and its exclusions. Null and non-booleans return API HTTP 400. Browser rejects any explicit retry option; plain chains accept it without gaining replay eligibility. A single entry in `requests` follows the single-request policy.

An upstream 503 returns API HTTP 200 with `status: 503`, upstream headers and the selected response format. Text and base64 are unchanged; named selections retain the existing single-result fallback on an upstream refusal. Service failures still use their own HTTP error code and `error`; check both statuses. No automatic retry follows HTTP 403, 429, Retry-After or Cf-Mitigated. Admission, breakers, pacing, providers, Chromium, solver behavior and the assigned proxy are unchanged; this option never switches proxies.

Exercise delayed local HTTP 503 fixtures (one attempt with false, two with omission/true) and validation:

```sh
go test -count=1 -run 'TestPlainRetryOptionDelayed503|TestRetryOption' .
```

To let Hobot own multiple attempts, use the [bounded policy example](../retry-policy/)
