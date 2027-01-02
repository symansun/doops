package builtinskills

import "embed"

// Root is the root directory name inside FS containing all builtin Skill packages.
const Root = "skills_builtin"

// FS holds the embedded Gateway-side builtin system Skill packages.
//
// This package is intentionally separate from internal/server so that
// doops-agent binaries never import or embed Gateway inspection scripts
// (such as host-security malware/reverse-shell detection rules), while
// doops-gateway registers FS via pkg/gatewaycmd at startup.
//
//go:embed all:skills_builtin
var FS embed.FS
