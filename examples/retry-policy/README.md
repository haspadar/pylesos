# Let Hobot execute a bounded retry policy

Start the native server from the repository root in one terminal:

```sh
go run . serve --addr 127.0.0.1:3030
```

In another terminal, run:

```sh
go run ./examples/retry-policy
```

The example starts a loopback upstream, sends exactly one `POST /fetch`, and verifies upstream HTTP 500, 500, 200, exactly three upstream calls and minimum gaps of 500ms and 1000ms. It prints a JSON report. Use `-api http://127.0.0.1:PORT/fetch` for another native local server. A container needs a reachable upstream address; the loopback fixture assumes a native server on the same machine.

The operation sets `retry_policy` to `{"attempts":3,"backoff_ms":500,"max_backoff_ms":30000,"statuses":[500]}`, `attempt_timeout_ms:120000`, `idle_timeout_ms:30000` and `overall_timeout_ms:365000`. The attempt count includes the first call. Delay doubles after each failure, capped at 30000ms; there is no jitter. Three full 120-second attempts plus delays need 361500ms before admission and processing overhead, so this example reserves 365000ms overall. A shorter total is accepted as an explicit caller choice and can stop the operation earlier. Hobot never silently raises a budget or guarantees every configured attempt will fit.

Omit `max_backoff_ms` for a 30000ms ceiling; omit `statuses` for [502,503,504]. HTTP 500 requires explicit opt-in. An empty `statuses:[]` retries only temporary transport failures. Cancellation, overall expiry, 403 and challenge markers never trigger a replay. Retry-After remains terminal for statuses other than explicitly opted-in 429. Terminal HTTP responses retain their status, headers and body; exhausted transport/attempt/idle failures return a service error without a partial body. There is no implicit retry after the policy. One proxy route and host lease cover the entire operation.

See the [field table and precedence](../../README.md#explicit-plain-retry-policy) and [scenarios](../../SCENARIOS.md#control-attempts-and-delay).

## Explicit rate-limit waiting

```sh
go run ./examples/retry-policy -rate-limit
```

This mode sends one API call with `statuses:[429]` and two total attempts. The loopback upstream returns 429 with `Retry-After: 1`, then 200. The example verifies the second call arrives at least one second later and prints the actual gap. Omission, `retry:false`, `retry:true` and policies without 429 do not retry 429.

429 waits for max(backoff, Retry-After), supporting delta seconds and HTTP dates. The server pause is never shortened by max_backoff_ms. Beyond 30 seconds or the remaining overall deadline, the original 429 is returned intact. Missing Retry-After waits at least one second; invalid, empty or multiple values fail closed. All attempts retain one route and host lease; additional attempts in this policy use the shared host pacer. Attempt timeouts do not include waiting; cancellation and the overall budget do.
