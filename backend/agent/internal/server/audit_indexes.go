package server

import (
	_ "embed"
)

//go:embed audit_indexes.sql
var auditIndexesSQL string

// An index is listed once per filter combination whose plan must use it.
