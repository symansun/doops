package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

// This scope cannot be created or managed through the generic credential API.
// Tier C read-only fallback: new writes are retired in favor of managed opaque
// credentials bound via inventory_machine_credentials.
const machineVaultScope CredentialScope = "machine_login"

func machineLoginMAC(purpose, text string) (string, error) {
	key, err := secretKeyFromEnv()
	if err != nil {
		return "", err
	}
	derive := hmac.New(sha256.New, key)
	derive.Write([]byte("doops/machine-login/v1/" + purpose))
	mac := hmac.New(sha256.New, derive.Sum(nil))
	mac.Write([]byte(text))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// Bind the row's identity as well as the managed resource/version to its ciphertext.
func machineLoginAAD(credID, versionID, digest, assetID, username string) []byte {
	return append(credentialPayloadAAD(credID, versionID, CredentialTypeOpaque, digest), "\x00"+assetID+"\x00"+username...)
}

type resolvedMachineLogin struct {
	AssetID      string
	Address      string
	Username     string
	Password     string
	CredentialID string
	VersionID    string
}

var (
	errMachineLoginNotFound          = errors.New("machine_login_not_found")
	errMachineLoginUsernameRequired  = errors.New("machine_login_username_required")
	errMachineTargetAddressMissing   = errors.New("machine_address_missing")
	errMachineLoginTargetUnavailable = errors.New("machine_not_found")
)
