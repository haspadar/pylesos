# Hobot examples

Start Hobot with the [quick start](../README.md#quick-start-with-docker). Run recipe commands from the repository root. Replace the `.invalid` URLs in the request files with authorized targets. For browser examples, match the selectors and Ajax URL to your page.

| Scenario | Request |
| --- | --- |
| [Configure defaults and verify caller overrides locally](configuration/) | Executable loopback fixture and partial override |
| [Diagnose an authorized source and export an Operation](diagnose/) | [Plan](diagnose/plan.json), executable local fixture |
| [Use a proxy pool or choose a specific exit](proxy-routing/) | [JSON](proxy-routing/request.json) |
| [Send an ordered HTTP chain](http-chain/) | [JSON](http-chain/request.json) |
| [Set HTTP headers for a target request](request-headers/) | [JSON](request-headers/request.json) |
| [Execute a bounded retry policy with a local 500/500/200 fixture](retry-policy/) | Go example |
| [Retry guaranteed read-only POST or pre-response browser failures](explicit-retry/) | Two executable loopback fixtures |
| [Control plain retries per operation](retry-control/) | [JSON](retry-control/request.json) |
| [Download files and validate both HTTP statuses](binary-download/) | [JSON](binary-download/request.json) |
| [Request a pass through a configured FlareSolverr](cloudflare/) | [JSON](cloudflare/request.json) |
| [Extract fields from an HTTP JSON response](http-json/) | [JSON](http-json/request.json) |
| [Extract JSON values from a page element](embedded-json/) | [JSON](embedded-json/request.json) |
| [Read initial DOM while an image hangs](browser-readiness/) | Executable loopback fixture |
| [Capture an Ajax response while running Chromium steps](ajax-capture/) | [JSON](ajax-capture/request.json) |

See the [result contract](../SCENARIOS.md#result-contract) for response fields and limits, and [the HTTP API](../README.md#http-api) for operation options.

[Initial browser navigation retries](browser-navigation-retry/) reuse `retry_policy` before scenario actions, with no replay after successful navigation.

[Allowlisted redirect retries](redirect-retries/) keep safe plain reads under one route and retry budget while admitting every actual host.
