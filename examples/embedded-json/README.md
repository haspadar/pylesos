# Read JSON embedded in a page

Suppose the page includes a data element:

```html
<script id="page-data" type="application/json">
{"listing":{"title":"Example","price":150}}
</script>
```

Select the element with CSS and select values within its JSON with JSON Pointer:

[Request body](request.json)

```sh
curl --json @examples/embedded-json/request.json http://127.0.0.1:3030/fetch
```

Chromium locates the first matching element and reads its `textContent`, including for hidden elements such as scripts. The content must be valid JSON. JavaScript assignments such as `window.DATA = {...}` are outside this source format. Several pointers using the same selector share one read and validation. Hobot finds values without materializing the full document as an object tree.
