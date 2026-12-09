# redirects

Follow the redirects of a URL with Go and see every hop: status code,
protocol, TLS version and whether HTTPS was downgraded to HTTP.

## Library

```bash
go get github.com/sbroekhoven/redirects
```

```go
data := redirects.Get("https://example.com/short-link")
if data.Error {
	log.Fatal(data.ErrorMessage)
}
for _, hop := range data.Redirects {
	fmt.Println(hop.Number, hop.StatusCode, hop.URL)
}
```

When the URL comes from untrusted users, for example in a web service, block
requests to internal addresses such as `localhost`, private networks and cloud
metadata endpoints:

```go
data := redirects.GetWithOptions(url, redirects.Options{BlockPrivateIPs: true})
```

This blocks loopback, private, link-local, carrier-grade NAT, NAT64, 6to4,
Teredo and reserved ranges. The address is checked after DNS resolution, so a
hostname that resolves to an internal address is blocked too. Only ports 80
and 443 are allowed, unless you set `AllowedPorts`.

To limit the time of the whole lookup, for example to the lifetime of an
HTTP request, pass a context:

```go
ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
defer cancel()
data := redirects.GetWithContext(ctx, url, redirects.Options{
	BlockPrivateIPs: true,
	MaxRedirects:    10,
	Timeout:         5 * time.Second, // per hop
})
if final := data.Final(); final != nil {
	fmt.Println("ends at", final.URL)
}
```

### Behaviour

- Follows the status codes 301, 302, 303, 307 and 308. Redirects in HTML
  (`<meta http-equiv="refresh">`) or JavaScript are not followed.
- Stops after 20 redirects and gives up on a hop after 30 seconds, unless
  `MaxRedirects` or `Timeout` say otherwise.
- A URL without a scheme, like `bit.ly/abc`, is requested over `http://`, and
  a note is added to `Data.Warnings`. Only `http` and `https` are allowed.
- Errors are returned in `Data.Error` and `Data.ErrorMessage`, together with
  the hops that were followed before the error.

## CLI

```bash
go install github.com/sbroekhoven/redirects/cmd/redirects@latest
redirects https://example.com/short-link
redirects -json https://example.com/short-link
redirects -markdown https://example.com/short-link
redirects -block-private -max-redirects 5 -timeout 10s https://example.com/short-link
```

Run `redirects -h` for all options.
