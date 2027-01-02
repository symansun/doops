package agentserver

const (
	CosErrManifestInvalid    = "cos_manifest_invalid"
	CosErrPermissionsMissing = "cos_snapshot_permissions_missing"
)

type CosFailure struct {
	Category string `json:"-" yaml:"-"`
}

func (e *CosFailure) Error() string { return e.Category }

func CosFail(category string) error { return &CosFailure{Category: category} }

type CosSyncFile struct {
	Path       string `json:"path"`
	URL        string `json:"url"`
	Size       int64  `json:"size"`
	Executable *bool  `json:"executable"`
}
