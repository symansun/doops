# DoOps Agent (`agent/`)

`agent/` owns the intranet execution plane (`module github.com/user/doops/agent`):

- `cmd/agent/`: the `doops-agent` binary (outbound WebSocket tunnel to Gateway, local tool execution, SFTP/SSH, K8s/Helm, doagent ACP bridge, Edge tunnel).
- `cmd/doops-shell/`: the filtered shell wrapper invoked inside the Agent container.
- `pkg/agentserver/`: pure Agent runtime and shared zero-DB/zero-S3 transport primitives.
- `pkg/dispatcher/`: command guard & risk assessment policy engine.
- `dosql-engine/`: standalone static Go database engine (`mysql`, `postgres`, `mongodb`).
- `Dockerfile`, `Dockerfile.base.light`, `runtime-versions.env`, `agent-entrypoint.sh`, `sandbox-entrypoint.sh`, `adopt_agent.py`, `configure_kubeconfig.py`.

## Hard Security & Dependency Boundary

`agent/go.mod` and `doops-agent` strictly exclude:
- MongoDB drivers (`go.mongodb.org/mongo-driver`)
- AWS S3 / COS SDKs (`github.com/aws/aws-sdk-go-v2`)
- Gateway builtin inspection scripts (`gateway/internal/builtinskills`)
- Gateway control-plane code (`github.com/user/doops/gateway`)

This boundary is enforced by `agent/cmd/agent/binary_hygiene_test.go` (`TestAgentBinaryExcludesGatewayBuiltinSkills`).
