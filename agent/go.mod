module github.com/user/doops/agent

go 1.26.12

require (
	github.com/creack/pty v1.1.24
	github.com/gorilla/websocket v1.5.3
	github.com/user/doops/protocol v0.0.0
	golang.org/x/crypto v0.61.0
	golang.org/x/sys v0.51.0
	gopkg.in/yaml.v3 v3.0.1
	mvdan.cc/sh/v3 v3.11.0
)

replace github.com/user/doops/protocol => ../client/protocol
