package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// This scope cannot be created or managed through the generic credential API.
const machineVaultScope CredentialScope = "machine_login"

var ErrMachineLoginConflict = errors.New("a different password is already stored for this account")

// machineLoginAccountsSQL aggregates the visible login accounts. SQLite orders
// inside the aggregate; MySQL cannot, so scanInventoryMachine sorts the decoded
// array and both dialects return the same order to callers.
func machineLoginAccountsSQL(dialect gatewaySQLDialect) string {
	return `(SELECT ` + gatewayJSONOrderedArraySQL(dialect, "json_object('username', a.username, 'credential_id', a.credential_id)", "a.username") + `
 FROM inventory_machine_login_accounts a WHERE a.asset_id=m.asset_id)`
}

func (s *GatewayStore) machineLoginMAC(purpose, text string) (string, error) {
	key, err := s.secretKey()
	if err != nil {
		return "", err
	}
	derive := hmac.New(sha256.New, key)
	derive.Write([]byte("doops/machine-login/v1/" + purpose))
	mac := hmac.New(sha256.New, derive.Sum(nil))
	mac.Write([]byte(text))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// Check the installation key even when planning a previously unseen account.
// Only a write transaction may initialize the marker on an empty vault.
func (s *GatewayStore) checkMachineLoginKey(tx *sql.Tx, initialize bool) error {
	mac, err := s.machineLoginMAC("vault-key", "v1")
	if err != nil {
		return err
	}
	var stored string
	err = tx.QueryRow(`SELECT key_mac FROM inventory_machine_login_key WHERE singleton=1`).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		var hasAccounts bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM inventory_machine_login_accounts)`).Scan(&hasAccounts); err != nil {
			return err
		}
		if hasAccounts {
			return errors.New("machine login vault key marker missing")
		}
		if initialize {
			_, err := tx.Exec(`INSERT INTO inventory_machine_login_key(singleton,key_mac) VALUES(1,?)`, mac)
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !hmac.Equal([]byte(stored), []byte(mac)) {
		return ErrSecretKeyUnavailable
	}
	return nil
}

// Bind the row's identity as well as the managed resource/version to its ciphertext.
func machineLoginAAD(credID, versionID, digest, assetID, username string) []byte {
	return append(credentialPayloadAAD(credID, versionID, CredentialTypeOpaque, digest), "\x00"+assetID+"\x00"+username...)
}

func (s *GatewayStore) planMachineLogin(tx *sql.Tx, assetID, username, password string) (bool, error) {
	if err := s.checkMachineLoginKey(tx, false); err != nil {
		return false, err
	}
	return s.matchMachineLogin(tx, assetID, username, password)
}

func (s *GatewayStore) matchMachineLogin(tx *sql.Tx, assetID, username, password string) (bool, error) {
	// Preserve a broken mapping as a scan error instead of treating it as a new account.
	var credID, versionID, ciphertext, digest string
	err := tx.QueryRow(`SELECT c.id,v.id,v.payload_ciphertext,v.payload_digest
 FROM inventory_machine_login_accounts a
 LEFT JOIN credentials c ON c.id=a.credential_id AND c.scope=? AND c.type='opaque' AND c.state='active'
 LEFT JOIN credential_versions v ON v.id=a.version_id AND v.credential_id=c.id AND v.state='active'
 WHERE a.asset_id=? AND a.username=?`, machineVaultScope, assetID, username).Scan(&credID, &versionID, &ciphertext, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	plain, err := s.decryptSecretWithAAD(ciphertext, machineLoginAAD(credID, versionID, digest, assetID, username))
	if err != nil {
		return false, err
	}
	var payload struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(plain), &payload); err != nil || payload.Data["username"] != username || payload.Data["password"] == "" {
		return false, ErrCredentialPayloadInvalid
	}
	if !hmac.Equal([]byte(payload.Data["password"]), []byte(password)) {
		return false, ErrMachineLoginConflict
	}
	return true, nil
}

// The inventory importer holds the writer reservation and has authorized the admin.
// Its transaction also contains the machine insert and the import receipt.
func (s *GatewayStore) storeMachineLogin(tx *sql.Tx, assetID, username, password string, auth TokenAuth) error {
	if !safeMachineID(assetID) || username == "" || username != strings.TrimSpace(username) || password == "" || auth.UserID == "" {
		return ErrCredentialPayloadInvalid
	}
	if err := s.checkMachineLoginKey(tx, true); err != nil {
		return err
	}
	if stored, err := s.matchMachineLogin(tx, assetID, username, password); err != nil || stored {
		return err
	}
	credID, versionID := "cred_"+randomHex(12), "credver_"+randomHex(12)
	payload, err := json.Marshal(map[string]map[string]string{"data": {"username": username, "password": password}})
	if err != nil {
		return err
	}
	digest, err := s.machineLoginMAC("payload/"+credID, string(payload))
	if err != nil {
		return err
	}
	ciphertext, err := s.encryptSecretWithAAD(string(payload), machineLoginAAD(credID, versionID, digest, assetID, username))
	if err != nil {
		return err
	}
	now := formatTime(time.Now().UTC())
	if _, err := tx.Exec(`INSERT INTO credentials(id,name,scope,owner_id,type,state,revoked_at,created_by,created_at,updated_at)
 VALUES(?,?,?,?, 'opaque','active','',?,?,?)`, credID, credID, machineVaultScope, auth.UserID, auth.UserID, now, now); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO credential_versions(id,credential_id,payload_ciphertext,payload_digest,state,revoked_at,created_by,created_at,promoted_at)
 VALUES(?,?,?,?,'active','',?,?,?)`, versionID, credID, ciphertext, digest, auth.UserID, now, now); err != nil {
		return err
	}
	// Foreign-key enforcement is connection-specific in SQLite. Require the asset
	// in this transaction even on gateway connections with foreign_keys disabled.
	res, err := tx.Exec(`INSERT INTO inventory_machine_login_accounts(asset_id,username,credential_id,version_id)
 SELECT asset_id,?,?,? FROM inventory_machines WHERE asset_id=?`, username, credID, versionID, assetID)
	if err != nil {
		return err
	}
	count, err := res.RowsAffected()
	if err == nil && count != 1 {
		return errors.New("machine login asset missing")
	}
	return err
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

// resolveMachineLogin resolves a visible inventory machine and decrypts its
// stored login account from inventory_machine_login_accounts under the same
// visibility boundary as listInventoryMachines.
func (s *GatewayStore) resolveMachineLogin(auth TokenAuth, assetID, requestedUser string) (*resolvedMachineLogin, error) {
	assetID = strings.TrimSpace(assetID)
	requestedUser = strings.TrimSpace(requestedUser)
	if !safeMachineID(assetID) {
		return nil, errMachineLoginTargetUnavailable
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	actor, err := resolveInventoryActor(context.Background(), tx, auth)
	if err != nil {
		return nil, err
	}
	if !actor.active {
		return nil, errMachineLoginTargetUnavailable
	}
	var address string
	if actor.isAdmin {
		err = tx.QueryRow(`SELECT address FROM inventory_machines WHERE asset_id=?`, assetID).Scan(&address)
	} else {
		err = tx.QueryRow(`SELECT m.address FROM inventory_machines m
 WHERE m.asset_id=? AND m.cluster<>'' AND m.instance<>''
   AND EXISTS (SELECT 1 FROM grants g WHERE g.user_id=? AND g.cluster IN ('*',m.cluster) AND g.instance IN ('*',m.instance))`,
			assetID, actor.userID).Scan(&address)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errMachineLoginTargetUnavailable
	}
	if err != nil {
		return nil, err
	}
	address = strings.TrimSpace(address)
	if address == "" {
		return nil, errMachineTargetAddressMissing
	}
	if err := s.checkMachineLoginKey(tx, false); err != nil {
		return nil, err
	}

	type acctRow struct {
		username   string
		credID     string
		versionID  string
		ciphertext string
		digest     string
	}
	var rows *sql.Rows
	if requestedUser != "" {
		rows, err = tx.Query(`SELECT a.username,c.id,v.id,v.payload_ciphertext,v.payload_digest
 FROM inventory_machine_login_accounts a
 LEFT JOIN credentials c ON c.id=a.credential_id AND c.scope=? AND c.type='opaque' AND c.state='active'
 LEFT JOIN credential_versions v ON v.id=a.version_id AND v.credential_id=c.id AND v.state='active'
 WHERE a.asset_id=? AND a.username=?`, machineVaultScope, assetID, requestedUser)
	} else {
		rows, err = tx.Query(`SELECT a.username,c.id,v.id,v.payload_ciphertext,v.payload_digest
 FROM inventory_machine_login_accounts a
 LEFT JOIN credentials c ON c.id=a.credential_id AND c.scope=? AND c.type='opaque' AND c.state='active'
 LEFT JOIN credential_versions v ON v.id=a.version_id AND v.credential_id=c.id AND v.state='active'
 WHERE a.asset_id=? ORDER BY a.username`, machineVaultScope, assetID)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var matched []acctRow
	for rows.Next() {
		var r acctRow
		if err := rows.Scan(&r.username, &r.credID, &r.versionID, &r.ciphertext, &r.digest); err != nil {
			return nil, err
		}
		matched = append(matched, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(matched) == 0 {
		return nil, errMachineLoginNotFound
	}
	if len(matched) > 1 {
		names := make([]string, len(matched))
		for i, m := range matched {
			names[i] = m.username
		}
		return nil, fmt.Errorf("%w: specify username (%s)", errMachineLoginUsernameRequired, strings.Join(names, ", "))
	}
	chosen := matched[0]
	plain, err := s.decryptSecretWithAAD(chosen.ciphertext, machineLoginAAD(chosen.credID, chosen.versionID, chosen.digest, assetID, chosen.username))
	if err != nil {
		return nil, err
	}
	var payload struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(plain), &payload); err != nil || payload.Data["username"] != chosen.username || payload.Data["password"] == "" {
		return nil, ErrCredentialPayloadInvalid
	}
	return &resolvedMachineLogin{
		AssetID:      assetID,
		Address:      address,
		Username:     chosen.username,
		Password:     payload.Data["password"],
		CredentialID: chosen.credID,
		VersionID:    chosen.versionID,
	}, nil
}
