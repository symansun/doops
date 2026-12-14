package server

import (
	"context"

	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	auditExportPageSize    = 2000
	platformEventBatchSize = 2000
)

// GatewayAuditExportOptions controls `doops-gateway audit export`.
type GatewayAuditExportOptions struct {
	DBPath                 string
	ConfirmDatabase        string
	OutputDir              string
	OutputPath             string
	Before                 *time.Time
	OlderThan              time.Duration
	All                    bool
	IncludeUnresolved      bool
	IncludePlatformEvents  bool
	COSPrefix              string
	Purge                  bool
	Reclaim                bool
	KeepLocal              int  // 0 keeps all; >0 keeps newest N bundles
	DeleteLocalAfterUpload bool // requires COSPrefix; deletes local bundle after verified COS upload
	KeepCOSDays            int  // 0 keeps all; >0 prunes COS objects under COSPrefix older than N days
	KeepDocDays            int  // 0 keeps all; >0 prunes local File-First audit docs/records older than N days
}

type auditExportManifest struct {
	Version               int                         `json:"version"`
	ExportedAt            string                      `json:"exported_at"`
	Backend               string                      `json:"backend"`
	CutoffBefore          string                      `json:"cutoff_before"`
	IncludeUnresolved     bool                        `json:"include_unresolved"`
	IncludePlatformEvents bool                        `json:"include_platform_events"`
	Audit                 auditExportSectionSummary   `json:"audit_events"`
	PlatformEvents        *platformEventExportSummary `json:"platform_events,omitempty"`
}

type auditExportSectionSummary struct {
	File        string `json:"file"`
	Rows        int64  `json:"rows"`
	MinID       int64  `json:"min_id"`
	MaxID       int64  `json:"max_id"`
	Bytes       int64  `json:"bytes"`
	SHA256      string `json:"sha256"`
	ResourceMap int64  `json:"resource_audit_rows"`
	COSKey      string `json:"cos_key,omitempty"`
}

type platformEventExportSummary struct {
	File          string `json:"file"`
	Rows          int64  `json:"rows"`
	MaxOccurredMs int64  `json:"max_occurred_at_ms"`
	MaxID         string `json:"max_id"`
	Bytes         int64  `json:"bytes"`
	SHA256        string `json:"sha256"`
	COSKey        string `json:"cos_key,omitempty"`
}

type auditExportPurgeReceiptTail struct {
	Before            string `json:"before"`
	Deleted           int64  `json:"deleted"`
	Batches           int    `json:"batches"`
	ArchiveSHA256     string `json:"archive_sha256,omitempty"`
	COSKey            string `json:"cos_key,omitempty"`
	IncludeUnresolved bool   `json:"include_unresolved,omitempty"`
}

// RunGatewayAuditExport exports eligible audit_events (and optionally terminal
// platform_events) into compressed JSONL archives, verifies integrity, uploads
// to COS when configured, and only then purges exported rows and reclaims space.
func RunGatewayAuditExport(ctx context.Context, opts GatewayAuditExportOptions, out io.Writer) (int, error) {
	if out == nil {
		out = io.Discard
	}
	nowUTC := time.Now().UTC()
	outputDir := strings.TrimSpace(opts.OutputDir)
	outputPath := strings.TrimSpace(opts.OutputPath)
	if outputDir != "" && outputPath != "" {
		return GatewayStoreExitUsage, errors.New("audit_export_output_conflict: specify either -output-dir or -output, not both")
	}
	if outputDir == "" && outputPath == "" {
		return GatewayStoreExitUsage, errors.New("audit_export_output_required: -output-dir or -output is required")
	}
	if opts.IncludePlatformEvents && outputPath != "" {
		return GatewayStoreExitUsage, errors.New("audit_export_platform_requires_dir: -include-platform-events requires -output-dir")
	}
	if opts.OlderThan < 0 {
		return GatewayStoreExitUsage, errors.New("audit_export_older_than_invalid: -older-than must be positive")
	}
	if opts.KeepCOSDays < 0 {
		return GatewayStoreExitUsage, errors.New("audit_export_keep_cos_invalid: -keep-cos-days must be >= 0")
	}
	if opts.KeepDocDays < 0 {
		return GatewayStoreExitUsage, errors.New("audit_export_keep_doc_invalid: -keep-doc-days must be >= 0")
	}
	cosPrefix, err := cleanCOSBackupPrefix(opts.COSPrefix)
	if err != nil {
		return GatewayStoreExitUsage, err
	}
	if opts.KeepLocal < 0 {
		return GatewayStoreExitUsage, errors.New("audit_export_keep_local_invalid: KeepLocal must be >= 0")
	}
	if opts.DeleteLocalAfterUpload && cosPrefix == "" {
		return GatewayStoreExitUsage, errors.New("audit_export_keep_local_unsafe: -keep-local=0 requires -cos-prefix so the archive is not discarded without remote storage")
	}
	if opts.KeepCOSDays > 0 && cosPrefix == "" {
		return GatewayStoreExitUsage, errors.New("audit_export_keep_cos_requires_prefix: -keep-cos-days requires -cos-prefix")
	}

	cutoff, hasExplicitCutoff := resolveAuditExportCutoff(nowUTC, opts)
	if opts.Purge && !hasExplicitCutoff {
		return GatewayStoreExitUsage, errors.New("audit_export_cutoff_required: -purge requires one of -before, -older-than, or -all")
	}
	if opts.Reclaim && !opts.Purge && !hasExplicitCutoff {
		cutoff = nowUTC
	}

	rtStore, err := OpenGatewayRuntimeStore(ctx, opts.DBPath)
	if err != nil {
		return GatewayStoreExitRuntime, err
	}
	defer rtStore.CloseStore()
	mongoStore, ok := asMongoGatewayStore(rtStore)
	if !ok {
		return GatewayStoreExitRuntime, fmt.Errorf("audit_export_backend_unsupported: %s", rtStore.StoreBackend())
	}

	stamp := nowUTC.Format("20060102T150405Z")
	dateDir := nowUTC.Format("2006-01-02")
	var bundleDir string
	var auditArchivePath string
	var platformArchivePath string
	var manifestPath string
	if outputDir != "" {
		if err := os.MkdirAll(outputDir, 0700); err != nil {
			return GatewayStoreExitRuntime, fmt.Errorf("audit_export_mkdir_failed: %w", err)
		}
		bundleDir = filepath.Join(outputDir, "audit-export-"+stamp)
		if err := os.MkdirAll(bundleDir, 0700); err != nil {
			return GatewayStoreExitRuntime, fmt.Errorf("audit_export_bundle_mkdir_failed: %w", err)
		}
		auditArchivePath = filepath.Join(bundleDir, "audit-events-"+stamp+".jsonl.gz")
		platformArchivePath = filepath.Join(bundleDir, "platform-events-"+stamp+".jsonl.gz")
		manifestPath = filepath.Join(bundleDir, "manifest.json")
	} else {
		if err := os.MkdirAll(filepath.Dir(outputPath), 0700); err != nil {
			return GatewayStoreExitRuntime, fmt.Errorf("audit_export_mkdir_failed: %w", err)
		}
		auditArchivePath = outputPath
	}

	auditSummary, err := exportMongoAuditEventsGzip(ctx, mongoStore, auditArchivePath, cutoff, opts.IncludeUnresolved)
	if err != nil {
		return GatewayStoreExitRuntime, err
	}
	fmt.Fprintf(out, "audit_export: rows=%d min_id=%d max_id=%d resource_audit=%d bytes=%d sha256=%s file=%s\n",
		auditSummary.Rows, auditSummary.MinID, auditSummary.MaxID, auditSummary.ResourceMap, auditSummary.Bytes, auditSummary.SHA256, auditArchivePath)

	var platformSummary *platformEventExportSummary
	if opts.IncludePlatformEvents {
		ps, err := exportMongoPlatformEventsGzip(ctx, mongoStore, platformArchivePath, cutoff)
		if err != nil {
			return GatewayStoreExitRuntime, err
		}
		platformSummary = &ps
		fmt.Fprintf(out, "platform_events_export: rows=%d bytes=%d sha256=%s file=%s\n",
			ps.Rows, ps.Bytes, ps.SHA256, platformArchivePath)
	}

	manifest := auditExportManifest{
		Version:               1,
		ExportedAt:            formatTime(nowUTC),
		Backend:               rtStore.StoreBackend(),
		CutoffBefore:          formatTime(cutoff),
		IncludeUnresolved:     opts.IncludeUnresolved,
		IncludePlatformEvents: opts.IncludePlatformEvents,
		Audit:                 auditSummary,
		PlatformEvents:        platformSummary,
	}

	var cosStore cosBackupStore
	uploadedKeys := make(map[string]bool)
	if cosPrefix != "" {
		cosStore, err = openCOSBackupStoreFunc(ctx)
		if err != nil {
			return GatewayStoreExitRuntime, fmt.Errorf("audit_export_cos_open_failed: %w", err)
		}
		remoteBase := cosPrefix + "/" + dateDir + "/" + stamp
		auditKey := remoteBase + "/" + filepath.Base(auditArchivePath)
		if _, err := cosStore.UploadFile(ctx, auditKey, "application/gzip", auditArchivePath); err != nil {
			return GatewayStoreExitRuntime, err
		}
		uploadedKeys[auditKey] = true
		manifest.Audit.COSKey = auditKey

		auditSHAKey := auditKey + ".sha256"
		if _, err := cosStore.UploadFile(ctx, auditSHAKey, "text/plain; charset=utf-8", auditArchivePath+".sha256"); err != nil {
			return GatewayStoreExitRuntime, err
		}
		uploadedKeys[auditSHAKey] = true
		fmt.Fprintf(out, "cos_uploaded: bucket=%s key=%s bytes=%d verified=yes\n", cosStore.BucketName(), auditKey, auditSummary.Bytes)

		if platformSummary != nil {
			peKey := remoteBase + "/" + filepath.Base(platformArchivePath)
			if _, err := cosStore.UploadFile(ctx, peKey, "application/gzip", platformArchivePath); err != nil {
				return GatewayStoreExitRuntime, err
			}
			uploadedKeys[peKey] = true
			manifest.PlatformEvents.COSKey = peKey

			peSHAKey := peKey + ".sha256"
			if _, err := cosStore.UploadFile(ctx, peSHAKey, "text/plain; charset=utf-8", platformArchivePath+".sha256"); err != nil {
				return GatewayStoreExitRuntime, err
			}
			uploadedKeys[peSHAKey] = true
			fmt.Fprintf(out, "cos_uploaded: bucket=%s key=%s bytes=%d verified=yes\n", cosStore.BucketName(), peKey, platformSummary.Bytes)
		}
	}

	if manifestPath != "" {
		if err := writeJSONFileAtomic0600(manifestPath, manifest); err != nil {
			return GatewayStoreExitRuntime, fmt.Errorf("audit_export_manifest_failed: %w", err)
		}
		if cosStore != nil {
			manifestKey := cosPrefix + "/" + dateDir + "/" + stamp + "/manifest.json"
			if _, err := cosStore.UploadFile(ctx, manifestKey, "application/json", manifestPath); err != nil {
				return GatewayStoreExitRuntime, err
			}
			uploadedKeys[manifestKey] = true
		}
	}

	// Fail-closed purge: only runs after archive + sha256 + verified COS upload succeeded.
	var auditDeleted int64
	var auditBatches int
	var platformDeleted int64
	var deliveriesDeleted int64
	if opts.Purge {
		if auditSummary.MaxID > 0 {
			del, batches, receiptID, err := purgeExportedMongoAuditRows(ctx, mongoStore, cutoff, auditSummary.MaxID, opts.IncludeUnresolved, manifest.Audit.SHA256, manifest.Audit.COSKey)
			if err != nil {
				return GatewayStoreExitRuntime, err
			}
			auditDeleted = del
			auditBatches = batches
			fmt.Fprintf(out, "audit_purged: deleted=%d batches=%d receipt_id=%d max_id=%d before=%s\n",
				auditDeleted, auditBatches, receiptID, auditSummary.MaxID, cutoff.UTC().Format(time.RFC3339))
		} else {
			fmt.Fprintf(out, "audit_purged: deleted=0 batches=0 before=%s\n", cutoff.UTC().Format(time.RFC3339))
		}
		if platformSummary != nil && platformSummary.Rows > 0 {
			peDel, wdDel, err := purgeExportedMongoPlatformEvents(ctx, mongoStore, platformSummary.MaxOccurredMs, platformSummary.MaxID)
			if err != nil {
				return GatewayStoreExitRuntime, err
			}
			platformDeleted = peDel
			deliveriesDeleted = wdDel
			fmt.Fprintf(out, "platform_events_purged: events=%d deliveries=%d before=%s\n",
				platformDeleted, deliveriesDeleted, cutoff.UTC().Format(time.RFC3339))
		}
	}

	if opts.Reclaim {
		tables := []string{"audit_events", "agent_resource_audit"}
		if opts.IncludePlatformEvents {
			tables = append(tables, "platform_events", "webhook_deliveries")
		}
		if err := ReclaimStoreTables(ctx, rtStore, tables...); err != nil {
			return GatewayStoreExitRuntime, err
		}
		fmt.Fprintf(out, "storage_reclaimed: backend=%s tables=%s\n", rtStore.StoreBackend(), strings.Join(tables, ","))
	}

	// Post-verification retention pruning (local and COS).
	if outputDir != "" && (opts.DeleteLocalAfterUpload || opts.KeepLocal > 0) {
		keep := opts.KeepLocal
		if opts.DeleteLocalAfterUpload {
			keep = 0
		}
		removed, err := pruneLocalBackupEntries(outputDir, "audit-export-", keep)
		if err != nil {
			return GatewayStoreExitRuntime, fmt.Errorf("audit_export_prune_local_failed: %w", err)
		}
		if removed > 0 {
			fmt.Fprintf(out, "local_pruned: removed=%d keep=%d\n", removed, keep)
		}
	}
	if cosStore != nil && opts.KeepCOSDays > 0 {
		pruneCutoff := nowUTC.Add(-time.Duration(opts.KeepCOSDays) * 24 * time.Hour)
		removed, err := pruneCOSBackupObjects(ctx, cosStore, cosPrefix, pruneCutoff, uploadedKeys)
		if err != nil {
			return GatewayStoreExitRuntime, fmt.Errorf("audit_export_prune_cos_failed: %w", err)
		}
		if removed > 0 {
			fmt.Fprintf(out, "cos_pruned: removed=%d keep_days=%d\n", removed, opts.KeepCOSDays)
		}
	}
	return GatewayStoreExitOK, nil
}

func resolveAuditExportCutoff(nowUTC time.Time, opts GatewayAuditExportOptions) (time.Time, bool) {
	if opts.Before != nil {
		return opts.Before.UTC(), true
	}
	if opts.OlderThan > 0 {
		return nowUTC.Add(-opts.OlderThan), true
	}
	if opts.All {
		return nowUTC, true
	}
	return nowUTC, false
}

// ensureExportedRowInAuditDocLog backfills any DB audit row that bypassed
// FinishAudit (such as tx-committed credential/inventory rows or rows written
// before DOOPS_AUDIT_STORAGE=file was enabled) into <dataDir>/audit/records/
// before DB purge removes it.

func exportString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// purgeExportedAuditRows deletes only rows that were guaranteed to be covered by
// the just-verified export (id <= maxExportedID and started_at_ms < cutoffMs),
// in bounded AuditPurgeBatchSize transactions with a persistent audit:purge
// receipt recording the archive SHA-256 and COS key.

// Standard retention rules, strictly bounded by id <= maxExportedID.

// deleteAuditIDBatchTx selects up to limit matching audit_events ids and
// deletes them in 400-id chunks within the same transaction, avoiding
// dialect-specific DELETE ... WHERE id IN (SELECT ... LIMIT ?) incompatibilities.

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// tableColumnNames returns non-generated column names in ordinal order.

func normalizeExportCell(v any) any {
	switch val := v.(type) {
	case nil:
		return nil
	case []byte:
		return string(val)
	case time.Time:
		return formatTime(val.UTC())
	default:
		return val
	}
}

func exportInt64(v any) int64 {
	switch val := v.(type) {
	case int64:
		return val
	case int:
		return int64(val)
	case uint64:
		return int64(val)
	case []byte:
		var n int64
		_, _ = fmt.Sscan(string(val), &n)
		return n
	default:
		return 0
	}
}

func writeSHA256Sidecar(archivePath, digest string) error {
	content := fmt.Sprintf("%s  %s\n", digest, filepath.Base(archivePath))
	tmp := archivePath + ".sha256.tmp"
	if err := os.WriteFile(tmp, []byte(content), 0600); err != nil {
		return fmt.Errorf("backup_sha256_write_failed: %w", err)
	}
	if err := os.Rename(tmp, archivePath+".sha256"); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("backup_sha256_rename_failed: %w", err)
	}
	return nil
}

func writeJSONFileAtomic0600(path string, value any) error {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(encoded); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// pruneLocalBackupEntries deletes oldest directories/files matching prefix under
// rootDir so at most keep newest entries remain. Entries are sorted by name
// (timestamp suffix gives lexicographical chronological order).
func pruneLocalBackupEntries(rootDir, prefix string, keep int) (int, error) {
	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return 0, err
	}
	var matching []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			matching = append(matching, entry.Name())
		}
	}
	sort.Strings(matching)
	if len(matching) <= keep {
		return 0, nil
	}
	removeCount := len(matching) - keep
	removed := 0
	for _, name := range matching[:removeCount] {
		if err := os.RemoveAll(filepath.Join(rootDir, name)); err != nil {
			return removed, err
		}
		removed++
	}
	return removed, nil
}
