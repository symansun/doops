package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const gatewayMongoMigrationBatchSize = 500

type GatewayMongoMigrationReport struct {
	SourceDatabase     string                           `json:"source_database"`
	Destination        string                           `json:"destination_database"`
	StartedAt          time.Time                        `json:"started_at"`
	FinishedAt         time.Time                        `json:"finished_at"`
	TableRows          map[string]int64                 `json:"table_rows"`
	CollectionRows     map[string]int64                 `json:"collection_rows"`
	TableDigests       map[string]string                `json:"table_digests"`
	SourceSnapshotSHA  string                           `json:"source_snapshot_sha256"`
	SourceColumns      map[string][]string              `json:"source_columns"`
	PrimaryKeys        map[string][]string              `json:"primary_keys"`
	RetiredEmptyTables []string                         `json:"retired_empty_tables,omitempty"`
	RuntimeDocuments   map[string]int64                 `json:"runtime_documents,omitempty"`
	Files              *GatewayMongoFileMigrationReport `json:"files,omitempty"`
}

type GatewayMongoDataDirs struct {
	Source string
	Target string
}

type GatewayMongoFileMigrationReport struct {
	Files  int64  `json:"files"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type gatewayMongoSourceTable struct {
	name       string
	collection string
	columns    []string
	primaryKey []string
}

type gatewayMongoDigestMismatchError struct {
	table       string
	source      string
	destination string
}

func (e *gatewayMongoDigestMismatchError) Error() string {
	return fmt.Sprintf("gateway_mongodb_verify_digest_mismatch: %s: source %s destination %s", e.table, e.source, e.destination)
}

// MigrateGatewayMySQLToMongoDB copies one consistent MySQL snapshot into the
// eleven aggregate collections. Source rows remain traceable through
// source.table and source.pk, while data keeps the source column names.
func MigrateGatewayMySQLToMongoDB(ctx context.Context, source *sql.DB, target *MongoGatewayStore) (*GatewayMongoMigrationReport, error) {
	return MigrateGatewayMySQLToMongoDBWithDataDirs(ctx, source, target, nil)
}

func MigrateGatewayMySQLToMongoDBWithDataDirs(ctx context.Context, source *sql.DB, target *MongoGatewayStore, dirs *GatewayMongoDataDirs) (report *GatewayMongoMigrationReport, retErr error) {
	if source == nil {
		return nil, errors.New("gateway_mongodb_source_missing")
	}
	if target == nil || target.client == nil {
		return nil, errors.New("gateway_mongodb_target_missing")
	}
	if err := requireEmptyGatewayMongoDestination(ctx, target); err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		if err := target.database.Drop(context.Background()); err != nil {
			if retErr == nil {
				retErr = fmt.Errorf("gateway_mongodb_cleanup_failed: %w", err)
			} else {
				retErr = fmt.Errorf("%w; gateway_mongodb_cleanup_failed: %v", retErr, err)
			}
		}
	}()
	report = &GatewayMongoMigrationReport{
		Destination:    target.DatabaseName(),
		StartedAt:      time.Now().UTC(),
		TableRows:      map[string]int64{},
		CollectionRows: map[string]int64{},
		TableDigests:   map[string]string{},
		SourceColumns:  map[string][]string{},
		PrimaryKeys:    map[string][]string{},
	}
	tx, err := source.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, fmt.Errorf("gateway_mongodb_source_snapshot_failed: %w", err)
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&report.SourceDatabase); err != nil {
		return nil, fmt.Errorf("gateway_mongodb_source_database_failed: %w", err)
	}

	tables, retiredEmpty, err := gatewayMongoSourceTables(ctx, tx)
	if err != nil {
		return nil, err
	}
	report.RetiredEmptyTables = retiredEmpty
	snapshot := sha256.New()
	for _, table := range tables {
		digest, rows, err := migrateGatewayMongoTable(ctx, tx, target, table, snapshot)
		if err != nil {
			return nil, err
		}
		report.TableRows[table.name] = rows
		report.TableDigests[table.name] = digest
		report.SourceColumns[table.name] = append([]string(nil), table.columns...)
		report.PrimaryKeys[table.name] = append([]string(nil), table.primaryKey...)
		report.CollectionRows[table.collection] += rows
	}
	runtimeDocs, err := hydrateGatewayMongoRuntimeDocuments(ctx, tx, target, dirs)
	if err != nil {
		return nil, err
	}
	report.RuntimeDocuments = runtimeDocs
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("gateway_mongodb_source_snapshot_commit_failed: %w", err)
	}
	if dirs != nil {
		files, err := migrateGatewayMongoDataDirs(dirs)
		if err != nil {
			return nil, err
		}
		report.Files = files
	}
	committed = true
	report.SourceSnapshotSHA = hex.EncodeToString(snapshot.Sum(nil))
	report.FinishedAt = time.Now().UTC()
	return report, nil
}

func requireEmptyGatewayMongoDestination(ctx context.Context, target *MongoGatewayStore) error {
	names, err := target.database.ListCollectionNames(ctx, bson.D{})
	if err != nil {
		return fmt.Errorf("gateway_mongodb_destination_collections_failed: %w", err)
	}
	if err := validateGatewayMongoRuntimeCollections(names); err != nil {
		return err
	}
	collections := make([]string, 0, len(gatewayMongoAggregateCollections))
	for name := range gatewayMongoAggregateCollections {
		collections = append(collections, name)
	}
	sort.Strings(collections)
	for _, name := range collections {
		filter := bson.D{}
		if name == gatewayMongoSchemaCollection {
			filter = bson.D{{Key: "_id", Value: bson.D{{Key: "$ne", Value: gatewayMongoSchemaDocumentID}}}}
		}
		count, err := target.Collection(name).CountDocuments(ctx, filter)
		if err != nil {
			return fmt.Errorf("gateway_mongodb_destination_check_failed: %s: %w", name, err)
		}
		if count != 0 {
			return fmt.Errorf("gateway_mongodb_destination_not_empty: collection=%s documents=%d", name, count)
		}
	}
	return nil
}

func migrateGatewayMongoDataDirs(dirs *GatewayMongoDataDirs) (report *GatewayMongoFileMigrationReport, retErr error) {
	if dirs == nil {
		return nil, nil
	}
	sourceRaw := strings.TrimSpace(dirs.Source)
	targetRaw := strings.TrimSpace(dirs.Target)
	if sourceRaw == "" || targetRaw == "" {
		return nil, errors.New("gateway_mongodb_data_dirs_pair_required")
	}
	source, err := filepath.Abs(sourceRaw)
	if err != nil || source == "" {
		return nil, errors.New("gateway_mongodb_source_data_dir_invalid")
	}
	target, err := filepath.Abs(targetRaw)
	if err != nil || target == "" || source == target {
		return nil, errors.New("gateway_mongodb_target_data_dir_invalid")
	}
	if relative, err := filepath.Rel(source, target); err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return nil, errors.New("gateway_mongodb_target_data_dir_nested")
	}
	if info, err := os.Stat(source); err != nil || !info.IsDir() {
		return nil, errors.New("gateway_mongodb_source_data_dir_unavailable")
	}
	if info, err := os.Stat(target); err == nil {
		if !info.IsDir() {
			return nil, errors.New("gateway_mongodb_target_data_dir_invalid")
		}
		entries, readErr := os.ReadDir(target)
		if readErr != nil {
			return nil, errors.New("gateway_mongodb_target_data_dir_unreadable")
		}
		if len(entries) != 0 {
			return nil, errors.New("gateway_mongodb_target_data_dir_not_empty")
		}
	} else if !os.IsNotExist(err) {
		return nil, errors.New("gateway_mongodb_target_data_dir_unreadable")
	}
	if err := os.MkdirAll(target, 0700); err != nil {
		return nil, errors.New("gateway_mongodb_target_data_dir_unwritable")
	}
	complete := false
	defer func() {
		if complete {
			return
		}
		for _, root := range []string{"artifacts", "skills", "audit"} {
			if err := os.RemoveAll(filepath.Join(target, root)); err != nil {
				if retErr == nil {
					retErr = fmt.Errorf("gateway_mongodb_file_cleanup_failed: %s: %w", root, err)
				} else {
					retErr = fmt.Errorf("%w; gateway_mongodb_file_cleanup_failed: %s: %v", retErr, root, err)
				}
			}
		}
	}()
	report = &GatewayMongoFileMigrationReport{}
	hasher := sha256.New()
	for _, root := range []string{"artifacts", "skills", "audit"} {
		sourceRoot := filepath.Join(source, root)
		if _, err := os.Stat(sourceRoot); os.IsNotExist(err) {
			continue
		}
		if err := filepath.WalkDir(sourceRoot, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			relative, err := filepath.Rel(source, path)
			if err != nil {
				return err
			}
			destination := filepath.Join(target, relative)
			if entry.IsDir() {
				return os.MkdirAll(destination, 0700)
			}
			if err := copyGatewayMongoFile(path, destination); err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			report.Files++
			report.Bytes += info.Size()
			_, _ = io.WriteString(hasher, relative)
			_, _ = io.WriteString(hasher, "\x00")
			body, err := os.ReadFile(destination)
			if err != nil {
				return err
			}
			_, _ = hasher.Write(body)
			_, _ = io.WriteString(hasher, "\n")
			return nil
		}); err != nil {
			return nil, fmt.Errorf("gateway_mongodb_file_migration_failed: %s: %w", root, err)
		}
	}
	report.SHA256 = hex.EncodeToString(hasher.Sum(nil))
	complete = true
	return report, nil
}

func copyGatewayMongoFile(source, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	output, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return err
	}
	return output.Close()
}

// gatewayMongoRetiredEmptyTables lists retired legacy SQL tables that may
// still exist in upgraded MySQL databases after their features were removed.
// They are optional in the source schema, but must be empty if present; any
// non-empty row fails closed so unmigrated legacy state cannot be silently
// dropped.
var gatewayMongoRetiredEmptyTables = map[string]struct{}{
	"git_repos":              {},
	"inspection_items":       {},
	"inspection_plans":       {},
	"inspection_receipts":    {},
	"inspection_runs":        {},
	"inspection_scope":       {},
	"personal_asset_records": {},
	"release_events":         {},
	"release_tickets":        {},
	"scheduler_issues":       {},
	"scheduler_job_leases":   {},
	"scheduler_jobs":         {},
}

// gatewayMongoRetiredArchivedTables maps retired append-only historical tables
// that may still carry legacy rows in upgraded MySQL databases to a MongoDB
// aggregate collection so every historical row is archived as a source_row
// document and verified by VerifyGatewayMongoMigration.
var gatewayMongoRetiredArchivedTables = map[string]string{
	"upgrade_operations": "audit_events",
}

func gatewayMongoCollectionForTable(table string) (string, bool) {
	if collection, ok := gatewayMongoSourceMapping[table]; ok {
		return collection, true
	}
	collection, ok := gatewayMongoRetiredArchivedTables[table]
	return collection, ok
}

func gatewayMongoSourceTables(ctx context.Context, tx *sql.Tx) ([]gatewayMongoSourceTable, []string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT table_name
		FROM information_schema.tables
		WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE'
		ORDER BY table_name`)
	if err != nil {
		return nil, nil, fmt.Errorf("gateway_mongodb_source_tables_failed: %w", err)
	}
	defer rows.Close()
	var names []string
	present := make(map[string]struct{})
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, nil, fmt.Errorf("gateway_mongodb_source_table_scan_failed: %w", err)
		}
		names = append(names, name)
		present[name] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("gateway_mongodb_source_table_rows_failed: %w", err)
	}
	mappedNames := make([]string, 0, len(gatewayMongoSourceMapping))
	for mapped := range gatewayMongoSourceMapping {
		mappedNames = append(mappedNames, mapped)
	}
	sort.Strings(mappedNames)
	for _, mapped := range mappedNames {
		if _, ok := present[mapped]; !ok {
			return nil, nil, fmt.Errorf("gateway_mongodb_source_table_count_mismatch: have %d want %d (missing %s)", len(present), len(gatewayMongoSourceMapping), mapped)
		}
	}
	tables := make([]gatewayMongoSourceTable, 0, len(gatewayMongoSourceMapping))
	var retiredEmpty []string
	for _, name := range names {
		collection, ok := gatewayMongoCollectionForTable(name)
		if !ok {
			if _, retired := gatewayMongoRetiredEmptyTables[name]; retired {
				var count int64
				if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+quoteGatewayMongoIdentifier(name)).Scan(&count); err != nil {
					return nil, nil, fmt.Errorf("gateway_mongodb_retired_table_check_failed: %s: %w", name, err)
				}
				if count > 0 {
					return nil, nil, fmt.Errorf("gateway_mongodb_retired_table_non_empty: %s rows=%d", name, count)
				}
				retiredEmpty = append(retiredEmpty, name)
				continue
			}
			return nil, nil, fmt.Errorf("gateway_mongodb_source_table_unmapped: %s", name)
		}
		columns, primaryKey, err := gatewayMongoSourceColumns(ctx, tx, name)
		if err != nil {
			return nil, nil, err
		}
		tables = append(tables, gatewayMongoSourceTable{name: name, collection: collection, columns: columns, primaryKey: primaryKey})
	}
	return tables, retiredEmpty, nil
}

func gatewayMongoSourceColumns(ctx context.Context, tx *sql.Tx, table string) ([]string, []string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT column_name, ordinal_position
		FROM information_schema.columns
		WHERE table_schema = DATABASE() AND table_name = ?
		ORDER BY ordinal_position`, table)
	if err != nil {
		return nil, nil, fmt.Errorf("gateway_mongodb_source_columns_failed: %s: %w", table, err)
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var name string
		var position int
		if err := rows.Scan(&name, &position); err != nil {
			return nil, nil, fmt.Errorf("gateway_mongodb_source_column_scan_failed: %s: %w", table, err)
		}
		columns = append(columns, name)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("gateway_mongodb_source_column_rows_failed: %s: %w", table, err)
	}
	if len(columns) == 0 {
		return nil, nil, fmt.Errorf("gateway_mongodb_source_columns_empty: %s", table)
	}
	keyRows, err := tx.QueryContext(ctx, `SELECT column_name
		FROM information_schema.key_column_usage
		WHERE table_schema = DATABASE() AND table_name = ? AND constraint_name = 'PRIMARY'
		ORDER BY ordinal_position`, table)
	if err != nil {
		return nil, nil, fmt.Errorf("gateway_mongodb_source_primary_key_failed: %s: %w", table, err)
	}
	defer keyRows.Close()
	var primaryKey []string
	for keyRows.Next() {
		var name string
		if err := keyRows.Scan(&name); err != nil {
			return nil, nil, fmt.Errorf("gateway_mongodb_source_primary_key_scan_failed: %s: %w", table, err)
		}
		primaryKey = append(primaryKey, name)
	}
	if err := keyRows.Err(); err != nil {
		return nil, nil, fmt.Errorf("gateway_mongodb_source_primary_key_rows_failed: %s: %w", table, err)
	}
	if len(primaryKey) == 0 {
		return nil, nil, fmt.Errorf("gateway_mongodb_source_primary_key_empty: %s", table)
	}
	return columns, primaryKey, nil
}

func migrateGatewayMongoTable(ctx context.Context, tx *sql.Tx, target *MongoGatewayStore, table gatewayMongoSourceTable, snapshot interface{ Write([]byte) (int, error) }) (string, int64, error) {
	query := "SELECT " + quoteGatewayMongoColumns(table.columns) + " FROM " + quoteGatewayMongoIdentifier(table.name) + " ORDER BY " + quoteGatewayMongoColumns(table.primaryKey)
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return "", 0, fmt.Errorf("gateway_mongodb_source_query_failed: %s: %w", table.name, err)
	}
	defer rows.Close()
	columnTypes, err := rows.ColumnTypes()
	if err != nil {
		return "", 0, fmt.Errorf("gateway_mongodb_source_types_failed: %s: %w", table.name, err)
	}
	values := make([]any, len(table.columns))
	destinations := make([]any, len(table.columns))
	for index := range values {
		destinations[index] = &values[index]
	}
	digest := sha256.New()
	models := make([]mongo.WriteModel, 0, gatewayMongoMigrationBatchSize)
	var count int64
	for rows.Next() {
		if err := rows.Scan(destinations...); err != nil {
			return "", 0, fmt.Errorf("gateway_mongodb_source_row_scan_failed: %s: %w", table.name, err)
		}
		primaryKey, err := gatewayMongoPrimaryKey(table, columnTypes, values)
		if err != nil {
			return "", 0, err
		}
		document := bson.D{{Key: "kind", Value: "source_row"}, {Key: "source", Value: bson.D{{Key: "table", Value: table.name}, {Key: "pk", Value: primaryKey}, {Key: "ordinal", Value: count}}}, {Key: "data", Value: gatewayMongoRowData(table, columnTypes, values)}}
		canonical, err := bson.Marshal(document)
		if err != nil {
			return "", 0, fmt.Errorf("gateway_mongodb_source_row_encode_failed: %s: %w", table.name, err)
		}
		_, _ = digest.Write(canonical)
		_, _ = digest.Write([]byte{'\n'})
		_, _ = snapshot.Write([]byte(table.name + "\x00"))
		_, _ = snapshot.Write(canonical)
		_, _ = snapshot.Write([]byte{'\n'})
		models = append(models, mongo.NewInsertOneModel().SetDocument(document))
		count++
		if len(models) == gatewayMongoMigrationBatchSize {
			if err := writeGatewayMongoBatch(ctx, target, table, models); err != nil {
				return "", 0, err
			}
			models = models[:0]
		}
	}
	if err := rows.Err(); err != nil {
		return "", 0, fmt.Errorf("gateway_mongodb_source_rows_failed: %s: %w", table.name, err)
	}
	if len(models) > 0 {
		if err := writeGatewayMongoBatch(ctx, target, table, models); err != nil {
			return "", 0, err
		}
	}
	return hex.EncodeToString(digest.Sum(nil)), count, nil
}

func writeGatewayMongoBatch(ctx context.Context, target *MongoGatewayStore, table gatewayMongoSourceTable, models []mongo.WriteModel) error {
	if _, err := target.Collection(table.collection).BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false)); err != nil {
		return fmt.Errorf("gateway_mongodb_target_write_failed: %s -> %s: %w", table.name, table.collection, err)
	}
	return nil
}

func gatewayMongoPrimaryKey(table gatewayMongoSourceTable, columnTypes []*sql.ColumnType, values []any) (bson.D, error) {
	key := make(bson.D, 0, len(table.primaryKey))
	for _, column := range table.primaryKey {
		index := -1
		for candidate, name := range table.columns {
			if name == column {
				index = candidate
				break
			}
		}
		if index < 0 {
			return nil, fmt.Errorf("gateway_mongodb_source_primary_key_column_missing: %s.%s", table.name, column)
		}
		key = append(key, bson.E{Key: column, Value: gatewayMongoValue(values[index], strings.ToUpper(columnTypes[index].DatabaseTypeName()))})
	}
	return key, nil
}

func gatewayMongoRowData(table gatewayMongoSourceTable, columnTypes []*sql.ColumnType, values []any) bson.D {
	data := make(bson.D, 0, len(table.columns))
	for index, column := range table.columns {
		data = append(data, bson.E{Key: column, Value: gatewayMongoValue(values[index], strings.ToUpper(columnTypes[index].DatabaseTypeName()))})
	}
	return data
}

func gatewayMongoValue(value any, databaseType string) any {
	switch typed := value.(type) {
	case nil:
		return nil
	case []byte:
		switch {
		case strings.Contains(databaseType, "BLOB") || strings.Contains(databaseType, "BINARY"):
			return bson.Binary{Subtype: 0x00, Data: append([]byte(nil), typed...)}
		case strings.Contains(databaseType, "DECIMAL"):
			decimal, err := bson.ParseDecimal128(string(typed))
			if err == nil {
				return decimal
			}
		}
		return string(typed)
	case time.Time:
		return typed.UTC()
	default:
		return typed
	}
}

func quoteGatewayMongoIdentifier(name string) string {
	return "`" + strings.ReplaceAll(name, "`", "``") + "`"
}

func quoteGatewayMongoColumns(names []string) string {
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, quoteGatewayMongoIdentifier(name))
	}
	return strings.Join(quoted, ", ")
}

// VerifyGatewayMongoMigration reads the destination back and compares every
// source table's row count and stable row digest. It never reads or writes the
// source database.
func VerifyGatewayMongoMigration(ctx context.Context, report *GatewayMongoMigrationReport, target *MongoGatewayStore) error {
	if report == nil || target == nil {
		return errors.New("gateway_mongodb_verify_input_missing")
	}
	for table, sourceRows := range report.TableRows {
		collection, ok := gatewayMongoCollectionForTable(table)
		if !ok {
			return fmt.Errorf("gateway_mongodb_verify_unmapped_table: %s", table)
		}
		filter := bson.D{{Key: "kind", Value: "source_row"}, {Key: "source.table", Value: table}}
		count, err := target.Collection(collection).CountDocuments(ctx, filter)
		if err != nil {
			return fmt.Errorf("gateway_mongodb_verify_count_failed: %s: %w", table, err)
		}
		if count != sourceRows {
			return fmt.Errorf("gateway_mongodb_verify_count_mismatch: %s: source %d destination %d", table, sourceRows, count)
		}
		cursor, err := target.Collection(collection).Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "source.ordinal", Value: 1}}))
		if err != nil {
			return fmt.Errorf("gateway_mongodb_verify_read_failed: %s: %w", table, err)
		}
		digest := sha256.New()
		for cursor.Next(ctx) {
			var document bson.D
			if err := cursor.Decode(&document); err != nil {
				cursor.Close(ctx)
				return fmt.Errorf("gateway_mongodb_verify_decode_failed: %s: %w", table, err)
			}
			canonical, err := bson.Marshal(gatewayMongoWithoutObjectID(document))
			if err != nil {
				cursor.Close(ctx)
				return fmt.Errorf("gateway_mongodb_verify_encode_failed: %s: %w", table, err)
			}
			_, _ = digest.Write(canonical)
			_, _ = digest.Write([]byte{'\n'})
		}
		if err := cursor.Close(ctx); err != nil {
			return fmt.Errorf("gateway_mongodb_verify_cursor_close_failed: %s: %w", table, err)
		}
		if got := hex.EncodeToString(digest.Sum(nil)); got != report.TableDigests[table] {
			return &gatewayMongoDigestMismatchError{table: table, source: report.TableDigests[table], destination: got}
		}
	}
	return nil
}

func gatewayMongoWithoutObjectID(document bson.D) bson.D {
	filtered := make(bson.D, 0, len(document))
	for _, element := range document {
		if element.Key == "_id" {
			continue
		}
		filtered = append(filtered, element)
	}
	return filtered
}

func (r *GatewayMongoMigrationReport) JSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}
