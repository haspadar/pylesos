# Download bytes without saving an error page

Request response-body encoding at the operation level, not inside `request`:

[Request body](request.json)

```sh
curl --json @examples/binary-download/request.json http://127.0.0.1:3030/fetch
```

The API returns HTTP 200 for target responses, including target HTTP 403 or 404. Service failures instead return HTTP 4xx/5xx and an `error` field. Do not treat an API HTTP 200 as a successful download. The response marker `body_encoding: "base64"` also appears on encoded target error bodies; validate `status` before decoding or writing a file.

Run `php examples/binary-download/download.php` with PHP's curl extension. Replace the target URL before running. The client does not follow redirects of the API itself, checks both statuses and the encoding marker, validates base64, and writes to `download.bin` only after validation:

[PHP download client](download.php)

The option preserves arbitrary bytes, including invalid UTF-8. It applies to the final plain response, including empty bodies, with a default 100 MiB (104857600 byte) source-body limit before encoding and after automatic transport decompression. The server configures it with `serve --plain-base64-limit` or Compose `HOBOT_PLAIN_BASE64_LIMIT`; API callers cannot override it. Oversized responses fail with service HTTP 502 and only `error`, without partial base64. Base64 adds about 4/3 overhead (`4 * ceil(bytes / 3)` characters); allow about 133.33 MiB plus JSON for a 100 MiB body. See [server configuration and memory capacity guidance](../../README.md#binary-http-responses) before raising concurrent downloads. Intermediate chain responses and ordinary text remain limited to 4 MiB. It is not supported with browser mode or named `results`. HTTP transport decompression still follows Go's normal behavior.

## Parallel file downloads

Run `go run . serve` for the default 20 operations per source host, or `go run . serve --host-concurrency 8` for an explicit limit. With Compose, use `docker compose up --build -d` for the default or `HOBOT_HOST_CONCURRENCY=8 docker compose up --build -d` for an explicit limit.

Clients may send concurrent plain file operations with `body_encoding: "base64"`. Plain and browser share the configured host slots, including operations waiting to start. Starts remain spaced by 250 ms per host; each other host has independent slots and pacing. A full host returns service HTTP 503 with `error`, so check that before decoding the file. Chromium defaults to one active scenario. See [browser and global limits](../proxy-routing/) to configure concurrency. Chains reserve every listed source host for the full operation; redirects and page subresources do not acquire extra slots.
