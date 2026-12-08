package server

// gatewayCopyLegacyColumns is the copier's allowance for historical columns
// that an older SQLite release still wrote, but a fresh store never creates:
// audit_events.project/environment/template/namespace were console-era audit
// scope fields, and users.account_type was the pre-0.3.19 account classification.
// No runtime code reads either group, and the MySQL DDL defines them with defaults.
var gatewayCopyLegacyColumns = map[string][]string{
	"audit_events": {"environment", "namespace", "project", "template"},
	"users":        {"account_type"},
}

// gatewayCopyLegacyColumn reports whether table.column is one of the frozen
// legacy columns. Such a column is never copied: the destination keeps its
// DDL default, and the report records that the value was skipped.
func gatewayCopyLegacyColumn(table, column string) bool {
	for _, legacy := range gatewayCopyLegacyColumns[table] {
		if legacy == column {
			return true
		}
	}
	return false
}
