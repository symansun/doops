package agentserver

type CredentialType string

const (
	CredentialTypeRegistry       CredentialType = "registry"
	CredentialTypeTLS            CredentialType = "tls"
	CredentialTypeOpaque         CredentialType = "opaque"
	CredentialTypeHelmRepository CredentialType = "helmRepository"
	CredentialTypeGitToken       CredentialType = "gitToken"
	// CredentialTypeModelProvider is the doagent model provider configuration a
	// target Agent receives from the Gateway instead of a mounted settings file.
	CredentialTypeModelProvider CredentialType = "modelProvider"
)

type CredentialUse string

const (
	CredentialUseImagePull     CredentialUse = "imagePull"
	CredentialUseGitCheckout   CredentialUse = "gitCheckout"
	CredentialUseHelmPull      CredentialUse = "helmPull"
	CredentialUseTLS           CredentialUse = "tls"
	CredentialUseOpaqueSecret  CredentialUse = "opaqueSecret"
	CredentialUseDatabase      CredentialUse = "database"
	CredentialUseModelProvider CredentialUse = "modelProvider"
)
