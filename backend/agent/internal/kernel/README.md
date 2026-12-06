# Kernel boundary

`kernel.ScrubURLCredentials` owns URL tokenization and credential removal for
free-form tunnel and historical audit errors. It has no dependency on the
server package, persistence, HTTP types, or runtime state. The server keeps a
small adapter in `audit_error_scrub.go` so existing call sites and error text
remain unchanged. The current reverse dependency is one-way: server calls the
kernel boundary, while the kernel imports only `net/url` and `strings`.

The boundary review covered four candidate slices. Authentication in
`auth_http.go` reaches `GatewayStore`, token state, request metadata, and audit
writers. Credential lifecycle files reach the store, grants, materialization,
and HTTP/audit types. Tunnel files reach connection state, dispatch, execution,
and audit lifecycle. The URL scrubber was the smallest slice because its only
call edges are the server adapter, proxy finish paths, and audit scrub rewrite,
so the extraction adds no reverse dependency or API change.
