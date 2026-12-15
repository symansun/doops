package server

import (
	"fmt"
	"os"
	"strings"
)

const (
	auditStorageEnv      = "DOOPS_AUDIT_STORAGE"
	auditStorageModeDB   = "db"
	auditStorageModeFile = "file"
)

func gatewayAuditStorageMode() (string, error) {
	switch mode := strings.ToLower(strings.TrimSpace(os.Getenv(auditStorageEnv))); mode {
	case "", auditStorageModeDB:
		return auditStorageModeDB, nil
	case auditStorageModeFile:
		return auditStorageModeFile, nil
	default:
		return "", fmt.Errorf("gateway_audit_storage_invalid: %s=%q is not supported (allowed: db, file)", auditStorageEnv, mode)
	}
}
