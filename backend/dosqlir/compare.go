package dosqlir

import (
	"fmt"
	"strings"
)

type CompareOptions struct {
	DiffOptions
	IncludeSyncSQL bool `json:"include_sync_sql,omitempty"`
}

// CompareReport is the unified cross-environment comparison result returned by
// Gateway POST /v1/sql/compare and offline CLI diffs.
// Direction convention: `Source` is the reference/desired environment; `Target` is
// the environment being audited for missing updates (SyncSQL updates Target to match Source).
type CompareReport struct {
	Verdict            string            `json:"verdict"` // identical | behind | ahead | drifted | diverged
	Summary            string            `json:"summary"`
	MigrationsVerified bool              `json:"migrations_verified"`
	CorrelationID      string            `json:"correlation_id,omitempty"`
	Source             BundleSource      `json:"source"`
	Target             BundleSource      `json:"target"`
	Capabilities       CompareCapSummary `json:"capabilities"`
	Warnings           []string          `json:"warnings,omitempty"`
	MigrationDiff      *MigrationDiff    `json:"migration_diff,omitempty"`
	SchemaDiff         *SchemaDiff       `json:"schema_diff,omitempty"`
	DataDiffs          []TableDataDiff   `json:"data_diffs,omitempty"`
	SyncSQL            string            `json:"sync_sql,omitempty"`
	SyncSQLTruncated   bool              `json:"sync_sql_truncated,omitempty"`
	SyncSQLOmittedRows int               `json:"sync_sql_omitted_rows,omitempty"`
}

type CompareCapSummary struct {
	Source BundleCapabilities `json:"source"`
	Target BundleCapabilities `json:"target"`
}

// CompareBundles computes the migration + schema diff between `target` (the environment
// being audited) and `source` (the reference/desired environment).
func CompareBundles(target, source *SchemaBundle, opts CompareOptions) (*CompareReport, error) {
	if source == nil || source.Schema == nil {
		return nil, errInvalidBundle("source bundle or schema is missing")
	}
	if target == nil || target.Schema == nil {
		return nil, errInvalidBundle("target bundle or schema is missing")
	}
	srcEngine := strings.ToLower(strings.TrimSpace(firstNonEmpty(source.Source.Engine, source.Schema.Engine)))
	tgtEngine := strings.ToLower(strings.TrimSpace(firstNonEmpty(target.Source.Engine, target.Schema.Engine)))
	if srcEngine != "" && tgtEngine != "" && srcEngine != tgtEngine {
		return nil, fmt.Errorf("dosql_compare_engine_mismatch: source is %s, target is %s", srcEngine, tgtEngine)
	}

	report := &CompareReport{
		Source: source.Source,
		Target: target.Source,
		Capabilities: CompareCapSummary{
			Source: source.Capabilities,
			Target: target.Capabilities,
		},
	}

	// Transparently surface capability gaps when comparing against older Agents.
	diffOpts := opts.DiffOptions
	if !source.Capabilities.Views || !target.Capabilities.Views {
		diffOpts.IgnoreViews = true
		if source.Capabilities.Views != target.Capabilities.Views {
			report.Warnings = append(report.Warnings, "一侧 Agent 暂不支持视图定义采集，本次对比已跳过视图定义检查（升级对应节点 Agent 后自动启用）")
		}
	}
	if !source.Capabilities.Triggers || !target.Capabilities.Triggers {
		diffOpts.IgnoreTriggers = true
		if source.Capabilities.Triggers != target.Capabilities.Triggers {
			report.Warnings = append(report.Warnings, "一侧 Agent 暂不支持触发器采集，本次对比已跳过触发器检查")
		}
	}

	migDiff := CompareMigrations(target.Migrations, source.Migrations)
	report.MigrationDiff = &migDiff
	if !migDiff.Available {
		report.Warnings = append(report.Warnings, "未检测到可用的数据库迁移账本（迁移版本未核验），本次结论仅覆盖已对比的表结构与配置数据")
	}

	// Transition target (current) -> source (desired).
	sd := CompareSchemasWithOptions(target.Schema, source.Schema, diffOpts)
	report.SchemaDiff = &sd

	FinalizeCompareReport(report, opts.IncludeSyncSQL, opts.CommentDestructive)
	return report, nil
}

// FinalizeCompareReport computes the final verdict, plain-Chinese summary, and optional
// annotated SyncSQL after any distributed DataDiffs have been attached.
func FinalizeCompareReport(report *CompareReport, includeSyncSQL, commentDestructive bool) {
	if report == nil {
		return
	}
	migAvailable := report.MigrationDiff != nil && report.MigrationDiff.Available
	report.MigrationsVerified = migAvailable
	migStatus := "unverified"
	missingMigs, extraMigs, badChecksums := 0, 0, 0
	if migAvailable {
		migStatus = report.MigrationDiff.Status
		missingMigs = len(report.MigrationDiff.MissingInTarget)
		extraMigs = len(report.MigrationDiff.ExtraInTarget)
		badChecksums = len(report.MigrationDiff.ChecksumMismatches) + len(report.MigrationDiff.FailedInTarget)
	}

	schemaChanges := 0
	safeChanges := 0
	destructiveChanges := 0
	if report.SchemaDiff != nil {
		schemaChanges = len(report.SchemaDiff.Changes)
		safeChanges = report.SchemaDiff.SafeCount
		destructiveChanges = report.SchemaDiff.DestructiveCount
	}

	dataDiffTables := 0
	dataDiffRows := 0
	truncatedOmitted := 0
	syncTruncated := false
	for _, dd := range report.DataDiffs {
		if !dd.Identical {
			dataDiffTables++
			dataDiffRows += dd.DiffCount
		}
		if dd.Truncated {
			syncTruncated = true
			omitted := dd.OmittedCount
			if omitted == 0 && dd.DiffCount > len(dd.Diffs) {
				omitted = dd.DiffCount - len(dd.Diffs)
			}
			truncatedOmitted += omitted
			warn := fmt.Sprintf("表 %s 数据差异已截断：共 %d 条差异，当前同步脚本仅输出 %d 条（尚有 %d 条未包含），切勿当作全量同步执行", dd.Table, dd.DiffCount, len(dd.Diffs), omitted)
			already := false
			for _, existing := range report.Warnings {
				if existing == warn {
					already = true
					break
				}
			}
			if !already {
				report.Warnings = append(report.Warnings, warn)
			}
		}
	}
	report.SyncSQLTruncated = syncTruncated
	report.SyncSQLOmittedRows = truncatedOmitted

	switch {
	case schemaChanges == 0 && dataDiffRows == 0 && (migStatus == "identical" || migStatus == "unavailable" || migStatus == "unverified"):
		report.Verdict = "identical"
	case badChecksums > 0 || migStatus == "diverged":
		report.Verdict = "diverged"
	case missingMigs > 0 && extraMigs == 0 && destructiveChanges == 0:
		report.Verdict = "behind"
	case extraMigs > 0 && missingMigs == 0 && safeChanges == 0 && dataDiffRows == 0:
		report.Verdict = "ahead"
	case missingMigs > 0 || (safeChanges > 0 && destructiveChanges == 0):
		report.Verdict = "behind"
	default:
		report.Verdict = "drifted"
	}

	report.Summary = buildPlainChineseSummary(report.Verdict, migAvailable, missingMigs, extraMigs, badChecksums, schemaChanges, destructiveChanges, dataDiffTables, dataDiffRows)

	if includeSyncSQL && (schemaChanges > 0 || dataDiffRows > 0) {
		header := fmt.Sprintf("Reference (Source): %s/%s (%s)\nAudited   (Target): %s/%s (%s)\nVerdict: %s — %s",
			firstNonEmpty(report.Source.Cluster, "offline"), firstNonEmpty(report.Source.Instance, "file"), report.Source.Database,
			firstNonEmpty(report.Target.Cluster, "offline"), firstNonEmpty(report.Target.Instance, "file"), report.Target.Database,
			report.Verdict, report.Summary,
		)
		report.SyncSQL = RenderSyncScript(header, report.SchemaDiff, report.DataDiffs, commentDestructive)
	}
}

func buildPlainChineseSummary(verdict string, migAvailable bool, missingMigs, extraMigs, badChecksums, schemaChanges, destructiveChanges, dataTables, dataRows int) string {
	if verdict == "identical" {
		if !migAvailable {
			return "已对比的表结构与配置数据一致（迁移账本不可用，迁移版本未核验）"
		}
		return "两环境数据库迁移版本、表结构与已对比配置数据完全一致"
	}
	var parts []string
	if missingMigs > 0 {
		parts = append(parts, fmt.Sprintf("目标库落后 %d 个迁移版本", missingMigs))
	}
	if extraMigs > 0 {
		parts = append(parts, fmt.Sprintf("目标库多出 %d 个未同步迁移版本", extraMigs))
	}
	if badChecksums > 0 {
		parts = append(parts, fmt.Sprintf("存在 %d 处迁移校验和不一致或执行失败", badChecksums))
	}
	if schemaChanges > 0 {
		if destructiveChanges > 0 {
			parts = append(parts, fmt.Sprintf("表结构存在 %d 项差异（含 %d 项高危破坏性变更）", schemaChanges, destructiveChanges))
		} else {
			parts = append(parts, fmt.Sprintf("表结构存在 %d 项待补齐增量变更", schemaChanges))
		}
	}
	if dataRows > 0 {
		parts = append(parts, fmt.Sprintf("%d 张配置表存在 %d 行数据差异", dataTables, dataRows))
	}
	if len(parts) == 0 {
		return "检测到两环境数据库存在差异，请查看详细变更清单"
	}
	return strings.Join(parts, "；")
}
