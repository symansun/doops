package server

// GrantUser lets a user operate every target matched by cluster/instance.
// "*" is the only wildcard. Repeating an existing grant is a no-op.

// targetGrantPredicate accepts SQL fragments. Request values are bound to placeholders.
func targetGrantPredicate(grantAlias, cluster, instance string) string {
	return grantAlias + ".cluster IN ('*'," + cluster + ") AND " +
		grantAlias + ".instance IN ('*'," + instance + ")"
}

// UserCanUseTarget is the only target authorization check. Platform admins can
// use every target; other users need a grant matching cluster and instance.

// UserHasAnyTargetGrant reports whether an active user holds at least one
// target grant (or is a platform admin).

// MySQL reports changed rows, not matched rows: repeating the same value
// yields 0 for a row that exists. Re-check existence inside the same
// transaction and keep the not-found error only for a truly absent user.

// migrateGrantActions converts per-action grants into target grants. A grant
// with any recognized action becomes full use of its target; "*"/"admin" on
// */* becomes the user's admin flag. Rows that granted nothing are dropped.

type ScopeGrant struct {
	Cluster  string
	Instance string
}
