# DoOps Client & Shared Protocol (`client/`)

This directory holds:

- **`client/cmd/doops/`** (Go module `doops`): the standalone operator CLI binary (`~/.local/bin/doops`), released via GitHub Releases and installed by `backend/scripts/install.sh`.
- **`client/protocol/`** (Go module `github.com/user/doops/protocol`): the zero-dependency shared wire contract (`api/`, `protocol/`, `release/`) consumed by `gateway/` and `agent/` with **zero** MongoDB, AWS SDK, HTTP handler, or control-plane imports.
