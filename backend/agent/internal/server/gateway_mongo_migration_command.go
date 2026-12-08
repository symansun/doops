package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

const (
	GatewayMongoMigrationExitOK      = 0
	GatewayMongoMigrationExitRuntime = 1
	GatewayMongoMigrationExitUsage   = 2
)

type GatewayMongoMigrationOptions struct {
	ConfirmSourceDatabase      string
	ConfirmDestinationDatabase string
	SourceDataDir              string
	TargetDataDir              string
	Timeout                    time.Duration
}

// RunGatewayMongoMigration copies the current MySQL Gateway database into an
// empty MongoDB database and verifies the destination before reporting
// success. Connection strings are read only from the environment.
func RunGatewayMongoMigration(ctx context.Context, opts GatewayMongoMigrationOptions, out io.Writer) (int, error) {
	source, err := openGatewayMongoMigrationSource(ctx, opts.ConfirmSourceDatabase)
	if err != nil {
		return GatewayMongoMigrationExitUsage, err
	}
	defer source.Close()
	target, err := OpenGatewayMongoStore(ctx, GatewayMongoOpenOptions{
		URI:      os.Getenv(GatewayMongoURIEnv),
		Database: os.Getenv(GatewayMongoDatabaseEnv),
		Timeout:  opts.Timeout,
	})
	if err != nil {
		return GatewayMongoMigrationExitUsage, err
	}
	defer target.Close(context.Background())
	if target.DatabaseName() != strings.TrimSpace(opts.ConfirmDestinationDatabase) {
		return GatewayMongoMigrationExitUsage, fmt.Errorf("gateway_mongodb_destination_confirm_mismatch: confirmation=%q destination=%q", opts.ConfirmDestinationDatabase, target.DatabaseName())
	}
	var dirs *GatewayMongoDataDirs
	if strings.TrimSpace(opts.SourceDataDir) != "" || strings.TrimSpace(opts.TargetDataDir) != "" {
		dirs = &GatewayMongoDataDirs{Source: opts.SourceDataDir, Target: opts.TargetDataDir}
	}
	report, err := MigrateGatewayMySQLToMongoDBWithDataDirs(ctx, source, target, dirs)
	if err != nil {
		return GatewayMongoMigrationExitRuntime, err
	}
	if err := VerifyGatewayMongoMigration(ctx, report, target); err != nil {
		return GatewayMongoMigrationExitRuntime, err
	}
	if err := VerifyGatewayMongoRuntimeParity(ctx, report, target); err != nil {
		return GatewayMongoMigrationExitRuntime, err
	}
	encoded, err := report.JSON()
	if err != nil {
		return GatewayMongoMigrationExitRuntime, errors.New("gateway_mongodb_report_failed")
	}
	if _, err := fmt.Fprintln(out, string(encoded)); err != nil {
		return GatewayMongoMigrationExitRuntime, errors.New("gateway_mongodb_output_failed")
	}
	return GatewayMongoMigrationExitOK, nil
}

func openGatewayMongoMigrationSource(ctx context.Context, confirm string) (*sql.DB, error) {
	dsn := strings.TrimSpace(os.Getenv(gatewayMySQLCopyDSNEnv))
	if dsn == "" {
		return nil, errors.New("gateway_mysql_dsn_missing: DOOPS_GATEWAY_MYSQL_DSN is required and is never accepted as an argument")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, errors.New("gateway_mysql_dsn_invalid: DOOPS_GATEWAY_MYSQL_DSN is invalid and is never echoed")
	}
	if cfg.Net != "tcp" || cfg.Addr == "" || cfg.DBName == "" {
		return nil, errors.New("gateway_mysql_dsn_invalid: DOOPS_GATEWAY_MYSQL_DSN must use tcp(host:port) and name a database")
	}
	if cfg.DBName != strings.TrimSpace(confirm) {
		return nil, fmt.Errorf("gateway_mongodb_source_confirm_mismatch: confirmation=%q source=%q", confirm, cfg.DBName)
	}
	if cfg.Collation == "" {
		cfg.Collation = "utf8mb4_0900_ai_ci"
	}
	cfg.ParseTime = true
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, errors.New("gateway_mysql_connector_failed")
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		db.Close()
		return nil, errors.New("gateway_mysql_source_unavailable")
	}
	return db, nil
}
