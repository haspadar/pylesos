# Ordered HTTP requests

Plain mode accepts one request or a chain. Requests in a chain run in order and share cookies. The result describes the final response. Replace the `.invalid` URLs and payload with endpoints you are authorized to call.

[Request body](request.json)

```sh
curl --json @examples/http-chain/request.json http://127.0.0.1:3030/fetch
```
