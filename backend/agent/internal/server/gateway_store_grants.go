package server

// ScopeGrant identifies one authorized (cluster, instance) target scope.
// "*" is the only wildcard.
type ScopeGrant struct {
	Cluster  string
	Instance string
}
