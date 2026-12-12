# Return HTML and a value from AJAX

[Request body](request.json)

```sh
curl --json @examples/ajax-capture/request.json http://127.0.0.1:3030/fetch
```

If the Ajax body contains `{"contact":{"phone":"+12025550142"}}`, read `results.phone` and `results.content`. For named browser results, top-level `status` and `headers` describe the final document.

The response wait is registered before the click. Match the method and full URL, including its query string. If a click updates text in an already visible element, a visibility wait can finish before the text changes. Use a selector that matches only after the update, or wait for the corresponding network response.


## Return just the captured body

Use the [single-result request](response-body-request.json) to return the raw captured response as the result body. Match the method, full response URL, and page selector to your target.

Check the click-and-capture behavior locally against the browser integration fixture:

```sh
HOBOT_REQUIRE_CHROME=1 go test -v -run '^TestBrowserRunsClickAndReturnsAjaxBody$' .
```
