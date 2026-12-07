package server

import "context"

// imageLedgerPersistence is the domain boundary used by image ledger HTTP
// handlers so repository catalog reads and scan triggers depend on contract
// operations rather than SQL handles or the concrete GatewayStore type.
type imageLedgerPersistence interface {
	auditPersistence

	UserIsPlatformAdmin(string) bool
	UserCanUseTarget(string, string, string) bool
	AuthorizeCredentialUse(CredentialUseRequest) (AuthorizedCredentialUse, error)
	imageLedgerTablesReady(context.Context) bool
	QueryImageLedger(context.Context, TokenAuth, imageLedgerFilter) (imageLedgerResponse, error)
	GetImageRepositoryDetail(context.Context, TokenAuth, string) (*ImageRepositoryRecord, error)
	UpsertImageRegistry(context.Context, TokenAuth, imageRegistryUpsertInput) (string, error)
	DeleteImageRegistry(context.Context, TokenAuth, string, bool) error
	DeleteImageRepository(context.Context, TokenAuth, string) error
	ListMonitorSchedules(context.Context) ([]monitorScheduleRecord, error)
	GetPlatformSkill(context.Context, TokenAuth, string) (platformSkillRecord, error)
}

var _ imageLedgerPersistence = (*GatewayStore)(nil)
