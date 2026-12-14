package server

import (
	"archive/tar"

	"compress/gzip"
	"context"
	"crypto/sha256"

	"encoding/hex"

	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// GatewayStoreBackupOptions controls `doops-gateway store backup`.
type GatewayStoreBackupOptions struct {
	DBPath                 string
	OutputDir              string
	COSPrefix              string
	ExcludeTables          []string
	SkipDataDir            bool
	KeepLocal              int  // 0 keeps all; >0 keeps newest N local bundles
	DeleteLocalAfterUpload bool // requires COSPrefix; deletes local bundle after verified COS upload
	KeepCOSDays            int  // 0 keeps all; >0 prunes COS objects under COSPrefix older than N days
}

type storeBackupManifest struct {
	Version    int                        `json:"version"`
	BackedUpAt string                     `json:"backed_up_at"`
	Backend    string                     `json:"backend"`
	DBArchive  storeBackupArchiveInfo     `json:"db_archive"`
	DataDir    *storeBackupDataDirSummary `json:"data_dir,omitempty"`
	Tables     []storeBackupTableSummary  `json:"tables"`
	Excluded   []string                   `json:"excluded_tables,omitempty"`
}

type storeBackupArchiveInfo struct {
	File   string `json:"file"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	COSKey string `json:"cos_key,omitempty"`
}

type storeBackupDataDirSummary struct {
	File   string `json:"file"`
	Files  int64  `json:"files"`
	Bytes  int64  `json:"archive_bytes"`
	SHA256 string `json:"sha256"`
	COSKey string `json:"cos_key,omitempty"`
}

type storeBackupTableSummary struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns"`
	Rows    int64    `json:"rows"`
	SHA256  string   `json:"sha256"`
}

// RunGatewayStoreBackup creates a point-in-time consistent database snapshot
// paired with the Gateway data directory (skills/ and artifacts/), writes a
// checksummed bundle at mode 0600, optionally uploads it to COS with HeadObject
// verification, and applies local and COS retention pruning.
func RunGatewayStoreBackup(ctx context.Context, opts GatewayStoreBackupOptions, out io.Writer) (int, error) {
	if out == nil {
		out = io.Discard
	}
	outputDir := strings.TrimSpace(opts.OutputDir)
	if outputDir == "" {
		return GatewayStoreExitUsage, errors.New("store_backup_output_required: -output-dir is required")
	}
	if opts.KeepCOSDays < 0 {
		return GatewayStoreExitUsage, errors.New("store_backup_keep_cos_invalid: -keep-cos-days must be >= 0")
	}
	cosPrefix, err := cleanCOSBackupPrefix(opts.COSPrefix)
	if err != nil {
		return GatewayStoreExitUsage, err
	}
	if opts.KeepLocal < 0 {
		return GatewayStoreExitUsage, errors.New("store_backup_keep_local_invalid: KeepLocal must be >= 0")
	}
	if opts.DeleteLocalAfterUpload && cosPrefix == "" {
		return GatewayStoreExitUsage, errors.New("store_backup_keep_local_unsafe: -keep-local=0 requires -cos-prefix so the backup is not discarded without remote storage")
	}
	if opts.KeepCOSDays > 0 && cosPrefix == "" {
		return GatewayStoreExitUsage, errors.New("store_backup_keep_cos_requires_prefix: -keep-cos-days requires -cos-prefix")
	}

	excluded := make(map[string]bool, len(opts.ExcludeTables))
	var excludedList []string
	for _, raw := range opts.ExcludeTables {
		name := strings.TrimSpace(raw)
		if name == "" || excluded[name] {
			continue
		}
		excluded[name] = true
		excludedList = append(excludedList, name)
	}
	sort.Strings(excludedList)

	rtStore, err := OpenGatewayRuntimeStore(ctx, opts.DBPath)
	if err != nil {
		return GatewayStoreExitRuntime, err
	}
	defer rtStore.CloseStore()

	nowUTC := time.Now().UTC()
	stamp := nowUTC.Format("20060102T150405Z")
	dateDir := nowUTC.Format("2006-01-02")

	if err := os.MkdirAll(outputDir, 0700); err != nil {
		return GatewayStoreExitRuntime, fmt.Errorf("store_backup_mkdir_failed: %w", err)
	}
	bundleDir := filepath.Join(outputDir, "gateway-backup-"+stamp)
	if err := os.MkdirAll(bundleDir, 0700); err != nil {
		return GatewayStoreExitRuntime, fmt.Errorf("store_backup_bundle_mkdir_failed: %w", err)
	}

	dbArchivePath := filepath.Join(bundleDir, "db-tables-"+stamp+".tar.gz")
	mongoStore, ok := asMongoGatewayStore(rtStore)
	if !ok {
		return GatewayStoreExitRuntime, fmt.Errorf("store_backup_backend_unsupported: %s", rtStore.StoreBackend())
	}
	dbArchiveInfo, tables, totalRows, err := backupMongoCollectionsTarGz(ctx, mongoStore, dbArchivePath, excluded)
	if err != nil {
		return GatewayStoreExitRuntime, err
	}
	fmt.Fprintf(out, "db_backup: backend=%s tables=%d rows=%d bytes=%d sha256=%s file=%s\n",
		rtStore.StoreBackend(), len(tables), totalRows, dbArchiveInfo.Bytes, dbArchiveInfo.SHA256, dbArchivePath)

	var dataDirSummary *storeBackupDataDirSummary
	var dataArchivePath string
	if !opts.SkipDataDir && strings.TrimSpace(rtStore.StoreDataDir()) != "" {
		dataArchivePath = filepath.Join(bundleDir, "data-dir-"+stamp+".tar.gz")
		summary, err := archiveGatewayDataDir(rtStore.StoreDataDir(), dataArchivePath)
		if err != nil {
			return GatewayStoreExitRuntime, err
		}
		dataDirSummary = &summary
		fmt.Fprintf(out, "data_dir_backup: files=%d bytes=%d sha256=%s file=%s\n",
			summary.Files, summary.Bytes, summary.SHA256, dataArchivePath)
	}

	manifest := storeBackupManifest{
		Version:    1,
		BackedUpAt: formatTime(nowUTC),
		Backend:    rtStore.StoreBackend(),
		DBArchive:  dbArchiveInfo,
		DataDir:    dataDirSummary,
		Tables:     tables,
		Excluded:   excludedList,
	}

	var cosStore cosBackupStore
	uploadedKeys := make(map[string]bool)
	if cosPrefix != "" {
		cosStore, err = openCOSBackupStoreFunc(ctx)
		if err != nil {
			return GatewayStoreExitRuntime, fmt.Errorf("store_backup_cos_open_failed: %w", err)
		}
		remoteBase := cosPrefix + "/" + dateDir + "/" + stamp
		dbKey := remoteBase + "/" + filepath.Base(dbArchivePath)
		if _, err := cosStore.UploadFile(ctx, dbKey, "application/gzip", dbArchivePath); err != nil {
			return GatewayStoreExitRuntime, err
		}
		uploadedKeys[dbKey] = true
		manifest.DBArchive.COSKey = dbKey

		dbSHAKey := dbKey + ".sha256"
		if _, err := cosStore.UploadFile(ctx, dbSHAKey, "text/plain; charset=utf-8", dbArchivePath+".sha256"); err != nil {
			return GatewayStoreExitRuntime, err
		}
		uploadedKeys[dbSHAKey] = true
		fmt.Fprintf(out, "cos_uploaded: bucket=%s key=%s bytes=%d verified=yes\n", cosStore.BucketName(), dbKey, dbArchiveInfo.Bytes)

		if dataDirSummary != nil {
			ddKey := remoteBase + "/" + filepath.Base(dataArchivePath)
			if _, err := cosStore.UploadFile(ctx, ddKey, "application/gzip", dataArchivePath); err != nil {
				return GatewayStoreExitRuntime, err
			}
			uploadedKeys[ddKey] = true
			manifest.DataDir.COSKey = ddKey

			ddSHAKey := ddKey + ".sha256"
			if _, err := cosStore.UploadFile(ctx, ddSHAKey, "text/plain; charset=utf-8", dataArchivePath+".sha256"); err != nil {
				return GatewayStoreExitRuntime, err
			}
			uploadedKeys[ddSHAKey] = true
			fmt.Fprintf(out, "cos_uploaded: bucket=%s key=%s bytes=%d verified=yes\n", cosStore.BucketName(), ddKey, dataDirSummary.Bytes)
		}
	}

	manifestPath := filepath.Join(bundleDir, "manifest.json")
	if err := writeJSONFileAtomic0600(manifestPath, manifest); err != nil {
		return GatewayStoreExitRuntime, fmt.Errorf("store_backup_manifest_failed: %w", err)
	}
	if cosStore != nil {
		manifestKey := cosPrefix + "/" + dateDir + "/" + stamp + "/manifest.json"
		if _, err := cosStore.UploadFile(ctx, manifestKey, "application/json", manifestPath); err != nil {
			return GatewayStoreExitRuntime, err
		}
		uploadedKeys[manifestKey] = true
	}

	if opts.DeleteLocalAfterUpload || opts.KeepLocal > 0 {
		keep := opts.KeepLocal
		if opts.DeleteLocalAfterUpload {
			keep = 0
		}
		removed, err := pruneLocalBackupEntries(outputDir, "gateway-backup-", keep)
		if err != nil {
			return GatewayStoreExitRuntime, fmt.Errorf("store_backup_prune_local_failed: %w", err)
		}
		if removed > 0 {
			fmt.Fprintf(out, "local_pruned: removed=%d keep=%d\n", removed, keep)
		}
	}
	if cosStore != nil && opts.KeepCOSDays > 0 {
		pruneCutoff := nowUTC.Add(-time.Duration(opts.KeepCOSDays) * 24 * time.Hour)
		removed, err := pruneCOSBackupObjects(ctx, cosStore, cosPrefix, pruneCutoff, uploadedKeys)
		if err != nil {
			return GatewayStoreExitRuntime, fmt.Errorf("store_backup_prune_cos_failed: %w", err)
		}
		if removed > 0 {
			fmt.Fprintf(out, "cos_pruned: removed=%d keep_days=%d\n", removed, opts.KeepCOSDays)
		}
	}

	return GatewayStoreExitOK, nil
}

// Stream the table to a temporary file first so tar header gets exact size
// without holding large tables in RAM.

func archiveGatewayDataDir(dataDir, destPath string) (storeBackupDataDirSummary, error) {
	tmpPath := destPath + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return storeBackupDataDirSummary{}, fmt.Errorf("data_dir_backup_open_failed: %w", err)
	}
	cleanupTmp := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}
	hasher := sha256.New()
	cw := &countingWriter{w: io.MultiWriter(f, hasher)}
	gz := gzip.NewWriter(cw)
	tw := tar.NewWriter(gz)

	var fileCount int64
	for _, sub := range []string{"skills", "artifacts"} {
		root := filepath.Join(dataDir, sub)
		if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			cleanupTmp()
			return storeBackupDataDirSummary{}, fmt.Errorf("data_dir_backup_stat_failed: %s: %w", root, err)
		}
		err := filepath.Walk(root, func(p string, info os.FileInfo, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(dataDir, p)
			if err != nil {
				return err
			}
			srcFile, err := os.Open(p)
			if err != nil {
				return err
			}
			defer srcFile.Close()
			hdr := &tar.Header{
				Name:    filepath.ToSlash(rel),
				Mode:    int64(info.Mode().Perm()),
				Size:    info.Size(),
				ModTime: info.ModTime().UTC(),
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if _, err := io.CopyN(tw, srcFile, info.Size()); err != nil {
				return err
			}
			fileCount++
			return nil
		})
		if err != nil {
			cleanupTmp()
			return storeBackupDataDirSummary{}, fmt.Errorf("data_dir_backup_walk_failed: %s: %w", root, err)
		}
	}

	if err := tw.Close(); err != nil {
		cleanupTmp()
		return storeBackupDataDirSummary{}, fmt.Errorf("data_dir_backup_tar_close_failed: %w", err)
	}
	if err := gz.Close(); err != nil {
		cleanupTmp()
		return storeBackupDataDirSummary{}, fmt.Errorf("data_dir_backup_gzip_close_failed: %w", err)
	}
	if err := f.Sync(); err != nil {
		cleanupTmp()
		return storeBackupDataDirSummary{}, fmt.Errorf("data_dir_backup_fsync_failed: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return storeBackupDataDirSummary{}, fmt.Errorf("data_dir_backup_close_failed: %w", err)
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		_ = os.Remove(tmpPath)
		return storeBackupDataDirSummary{}, fmt.Errorf("data_dir_backup_rename_failed: %w", err)
	}
	digest := hex.EncodeToString(hasher.Sum(nil))
	if err := writeSHA256Sidecar(destPath, digest); err != nil {
		return storeBackupDataDirSummary{}, err
	}
	return storeBackupDataDirSummary{
		File:   filepath.Base(destPath),
		Files:  fileCount,
		Bytes:  cw.n,
		SHA256: digest,
	}, nil
}
