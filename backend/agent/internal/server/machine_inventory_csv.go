package server

import (
	"crypto/sha256"

	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	machineLoginScope     = "machine_and_credentials"
	machineMetadataScope  = "machine_metadata"
	inventoryCSVBytes     = 1 << 20
	inventoryCSVRows      = 2000
	inventoryHostRequired = "host_asset_id must reference a registered or valid in-batch physical machine"
)

var errInventoryInsertSkipped = errors.New("inventory insert did not create a row")

var errMachineLoginCredentials = machineInventoryProblem{http.StatusUnprocessableEntity, "machine_login_credentials_not_supported", "machine_metadata accepts metadata only; manage SSH credentials via /v1/credentials and action=bind_credential"}

// Match entire header names only. Other unknown columns keep the CSV header error.
var inventoryLoginHeader = regexp.MustCompile(`(?i)^(?:(?:(?:ssh|server|host|machine)[ _-]?)?(?:(?:login|initial)[ _-]?)?(?:(?:user|account)(?:[ _-]?name)?|password|passwd|pwd)|login(?:[ _-]?name)?|` +
	`(?:服务器|主机|机器)?(?:初始|登录|登陆)?(?:[账帐][户号]|用户名|用户|登[录陆]名|密码|口令)(?:[/／](?:密码|口令))?)$`)

func inventoryBatchID(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

var inventoryCSVColumns = []string{"asset_id", "name", "kind", "address", "cpu_count", "memory_gib", "disk_gib", "host_asset_id", "created_at"}

type inventoryRowResult struct {
	Line             int    `json:"line"`
	AssetID          string `json:"asset_id"`
	Status           string `json:"status"`
	Message          string `json:"message"`
	Code             string `json:"code"`
	Field            string `json:"field,omitempty"`
	CredentialStatus string `json:"credential_status,omitempty"`
}
type inventoryCSVRow struct {
	machine machineInventoryInput
	result  inventoryRowResult
}
type inventoryBatchContent struct {
	PreviewToken string               `json:"preview_token,omitempty"`
	BatchID      string               `json:"batch_id"`
	AttemptID    int64                `json:"attempt_id,omitempty"`
	Rows         []inventoryRowResult `json:"rows"`
}

type inventoryCredentialResult struct {
	Status   string `json:"status"`
	Saved    int    `json:"saved"` // Number of credentials written by this batch.
	Expected *int   `json:"expected,omitempty"`
	Existing *int   `json:"existing,omitempty"`
}

type inventoryBatch struct {
	inventoryBatchContent
	Scope            string                    `json:"scope"`
	CredentialResult inventoryCredentialResult `json:"credential_result"`
}

func metadataBatch(content inventoryBatchContent) inventoryBatch {
	return inventoryBatch{
		inventoryBatchContent: content,
		Scope:                 machineMetadataScope,
		CredentialResult:      inventoryCredentialResult{Status: "not_imported", Saved: 0},
	}
}

func decodeInventoryReceipt(receipt, batchID string, attemptID int64) (inventoryBatch, error) {
	var stored struct {
		inventoryBatchContent
		Scope            json.RawMessage `json:"scope"`
		CredentialResult json.RawMessage `json:"credential_result"`
	}
	if err := json.Unmarshal([]byte(receipt), &stored); err != nil {
		return inventoryBatch{}, err
	}
	if stored.BatchID != batchID || stored.AttemptID != attemptID || len(stored.Rows) == 0 {
		return inventoryBatch{}, errors.New("invalid stored inventory receipt")
	}
	batch := metadataBatch(stored.inventoryBatchContent)
	if stored.Scope == nil && stored.CredentialResult == nil && !hasInventoryCredentialRows(stored.Rows) {
		return batch, nil // Older receipts predate both fields. Their writer only inserted machines.
	}
	var scope string
	result := inventoryCredentialResult{Saved: -1}
	if json.Unmarshal(stored.Scope, &scope) == nil && json.Unmarshal(stored.CredentialResult, &result) == nil {
		switch scope {
		case machineLoginScope:
			if validMachineLoginReceipt(result, stored.Rows) {
				batch.Scope, batch.CredentialResult = scope, result
				return batch, nil
			}
		case machineMetadataScope:
			if result == batch.CredentialResult && !hasInventoryCredentialRows(stored.Rows) {
				return batch, nil
			}
		}
	}
	return inventoryBatch{}, errors.New("invalid stored machine import scope or credential result")
}

func hasInventoryCredentialRows(rows []inventoryRowResult) bool {
	for _, row := range rows {
		if row.CredentialStatus != "" {
			return true
		}
	}
	return false
}

func validMachineLoginReceipt(result inventoryCredentialResult, rows []inventoryRowResult) bool {
	if result.Status != "saved" || result.Expected == nil || result.Existing == nil {
		return false
	}
	var saved, existing int
	for _, row := range rows {
		if row.Status != "imported" && row.Status != "duplicate" {
			return false
		}
		switch row.CredentialStatus {
		case "saved":
			saved++
		case "existing":
			existing++
		case "duplicate":
		default:
			return false
		}
	}
	return saved+existing > 0 && saved == result.Saved && saved == *result.Expected && existing == *result.Existing
}

func parseInventoryCSV(text string) ([]inventoryCSVRow, error) {
	if len(text) > inventoryCSVBytes {
		return nil, machineInventoryProblem{http.StatusRequestEntityTooLarge, "csv_too_large", "csv exceeds 1 MiB"}
	}
	reader := csv.NewReader(strings.NewReader(strings.TrimPrefix(text, "\uFEFF")))
	header, err := reader.Read()
	if err != nil {
		return nil, machineBadRequest("invalid_csv_header", "csv requires a valid header")
	}
	for _, col := range header {
		if inventoryLoginHeader.MatchString(strings.TrimSpace(col)) {
			return nil, errMachineLoginCredentials
		}
	}
	seen := map[string]bool{}
	for _, col := range header {
		if !slices.Contains(inventoryCSVColumns, col) || seen[col] {
			return nil, machineBadRequest("invalid_csv_header", "csv header contains an unknown or repeated column")
		}
		seen[col] = true
	}
	for _, col := range inventoryCSVColumns[:3] {
		if !seen[col] {
			return nil, machineBadRequest("invalid_csv_header", "csv header requires column "+col)
		}
	}
	var rows []inventoryCSVRow
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			var parse *csv.ParseError
			if errors.As(err, &parse) {
				return nil, machineBadRequest("invalid_csv", fmt.Sprintf("invalid csv at line %d; check quoting and column count", parse.Line))
			}
			return nil, err
		}
		if len(rows) == inventoryCSVRows {
			return nil, machineInventoryProblem{http.StatusRequestEntityTooLarge, "too_many_csv_rows", "csv exceeds 2000 data rows"}
		}
		line, _ := reader.FieldPos(0)
		row := inventoryCSVFields(header, record)
		row.result.Line = line
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, machineBadRequest("invalid_csv", "csv requires at least one data row")
	}
	return rows, nil
}

func inventoryCSVFields(header, record []string) inventoryCSVRow {
	var row inventoryCSVRow
	m := &row.machine
	var issue *machineInventoryProblem
	for i, col := range header {
		v := record[i]
		switch col {
		case "asset_id":
			m.AssetID = v
		case "name":
			m.Name = v
		case "kind":
			m.Kind = v
		case "address":
			m.Address = v
		case "host_asset_id":
			m.HostAssetID = v
		case "created_at":
			if strings.TrimSpace(v) != "" {
				normalized, problem := normalizeMachineCreatedAt(v)
				if problem != nil {
					issue = problem
				} else {
					m.CreatedAt = normalized
				}
			}
		case "cpu_count":
			if v != "" {
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil {
					issue = &machineInventoryProblem{400, "invalid_cpu_count", "cpu_count must be a positive integer"}
				}
				m.CPUCount = &n
			}
		case "memory_gib", "disk_gib":
			if v != "" {
				n, err := strconv.ParseFloat(v, 64)
				if err != nil {
					issue = &machineInventoryProblem{400, "invalid_" + col, col + " must be a finite positive number"}
				}
				if col == "memory_gib" {
					m.MemoryGiB = &n
				} else {
					m.DiskGiB = &n
				}
			}
		}
	}
	if safeMachineID(m.AssetID) {
		row.result.AssetID = m.AssetID
	}
	if issue == nil {
		issue = m.validate()
	}
	if issue != nil {
		row.result.Status, row.result.Code, row.result.Message = "error", issue.code, issue.message
	}
	return row
}

func inventoryEqualNumber[T int64 | float64](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// Compare only columns in the CSV vocabulary. Reimporting an asset never
// changes the binding established separately by its administrator, and
// omitting created_at on a reimport keeps the stored timestamp as a duplicate.
func inventoryDifference(a, b machineInventoryInput, ignoreEmptyCreatedAt bool) string {
	switch {
	case a.Name != b.Name:
		return "name"
	case a.Kind != b.Kind:
		return "kind"
	case a.Address != b.Address:
		return "address"
	case !inventoryEqualNumber(a.CPUCount, b.CPUCount):
		return "cpu_count"
	case !inventoryEqualNumber(a.MemoryGiB, b.MemoryGiB):
		return "memory_gib"
	case !inventoryEqualNumber(a.DiskGiB, b.DiskGiB):
		return "disk_gib"
	case a.HostAssetID != b.HostAssetID:
		return "host_asset_id"
	case (!ignoreEmptyCreatedAt || b.CreatedAt != "") && a.CreatedAt != b.CreatedAt:
		return "created_at"
	}
	return ""
}

// A valid physical host in this CSV can satisfy a VM on any earlier line.

// All inputs here are fixed-format identifiers or server-generated classifications.
// Exclude presentation text so rewording a message does not change a preview.
func inventoryPreviewToken(batchID string, rows []inventoryCSVRow) string {
	digest := sha256.New()
	fmt.Fprintln(digest, "machine-inventory-preview-v1", batchID)
	for _, row := range rows {
		r := row.result
		fmt.Fprintf(digest, "%d\t%s\t%s\t%s\t%s\n", r.Line, r.AssetID, r.Status, r.Code, r.Field)
	}
	return fmt.Sprintf("%x", digest.Sum(nil))
}

// A constraint can reject one machine; roll back that row's side effects.
