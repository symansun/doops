package server

// auditPersistence is the minimal lifecycle contract used by security and
// rejected-registration audit paths.
type auditPersistence interface {
	StartAudit(AuditEvent) (int64, error)
	FinishAudit(int64, AuditFinish) error
}

var _ auditPersistence = (*GatewayStore)(nil)
