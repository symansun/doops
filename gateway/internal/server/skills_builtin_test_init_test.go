package server

import (
	"path/filepath"

	"github.com/user/doops/gateway/internal/builtinskills"
)

func init() {
	RegisterBuiltinSkillPackages(builtinskills.FS, builtinskills.Root)
}

func builtinSkillDiskPath(elem ...string) string {
	parts := append([]string{"..", "builtinskills", builtinskills.Root}, elem...)
	return filepath.Join(parts...)
}
