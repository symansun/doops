module doops

go 1.24.0

toolchain go1.25.14

require (
	github.com/gorilla/websocket v1.5.3
	github.com/user/doops/dosqlir v0.0.0
	golang.org/x/term v0.40.0
	gopkg.in/yaml.v3 v3.0.1
)

require golang.org/x/sys v0.41.0

replace github.com/user/doops/dosqlir => ../dosqlir
