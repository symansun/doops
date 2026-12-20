package dosqlir

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type ChangeKind string

const (
	ChangeAddTable       ChangeKind = "add_table"
	ChangeDropTable      ChangeKind = "drop_table"
	ChangeAlterTableOpt  ChangeKind = "alter_table_options"
	ChangeAddColumn      ChangeKind = "add_column"
	ChangeDropColumn     ChangeKind = "drop_column"
	ChangeModifyColumn   ChangeKind = "modify_column"
	ChangeModifyPrimary  ChangeKind = "modify_primary_key"
	ChangeAddIndex       ChangeKind = "add_index"
	ChangeDropIndex      ChangeKind = "drop_index"
	ChangeAddForeignKey  ChangeKind = "add_foreign_key"
	ChangeDropForeignKey ChangeKind = "drop_foreign_key"
	ChangeAddView        ChangeKind = "add_view"
	ChangeModifyView     ChangeKind = "modify_view"
	ChangeDropView       ChangeKind = "drop_view"
	ChangeAddTrigger     ChangeKind = "add_trigger"
	ChangeModifyTrigger  ChangeKind = "modify_trigger"
	ChangeDropTrigger    ChangeKind = "drop_trigger"
)

type Change struct {
	Kind        ChangeKind `json:"kind"`
	Table       string     `json:"table"`
	Object      string     `json:"object,omitempty"`
	Before      string     `json:"before,omitempty"`
	After       string     `json:"after,omitempty"`
	Destructive bool       `json:"destructive,omitempty"`
	Warning     string     `json:"warning,omitempty"`
	DDL         string     `json:"ddl,omitempty"`
}

type DiffOptions struct {
	Tables             []string `json:"tables,omitempty"`
	ExcludeTables      []string `json:"exclude_tables,omitempty"`
	IgnoreComments     bool     `json:"ignore_comments,omitempty"`
	IgnoreCollation    bool     `json:"ignore_collation,omitempty"`
	IgnoreViews        bool     `json:"ignore_views,omitempty"`
	IgnoreTriggers     bool     `json:"ignore_triggers,omitempty"`
	CommentDestructive bool     `json:"comment_destructive,omitempty"`
}

type SchemaDiff struct {
	Engine             string   `json:"engine"`
	FromDatabase       string   `json:"from_database"`
	ToDatabase         string   `json:"to_database"`
	FromHash           string   `json:"from_hash"`
	ToHash             string   `json:"to_hash"`
	FromStructuralHash string   `json:"from_structural_hash,omitempty"`
	ToStructuralHash   string   `json:"to_structural_hash,omitempty"`
	Identical          bool     `json:"identical"`
	HasDestructive     bool     `json:"has_destructive,omitempty"`
	SafeCount          int      `json:"safe_count,omitempty"`
	DestructiveCount   int      `json:"destructive_count,omitempty"`
	Changes            []Change `json:"changes"`
	SuggestedDDL       []string `json:"suggested_ddl,omitempty"`
	PossibleRenames    []string `json:"possible_renames,omitempty"`
}

// CompareSchemas computes a structural diff to transition from `current` to `desired`.
func CompareSchemas(current, desired *SchemaIR, tablesFilter []string) SchemaDiff {
	return CompareSchemasWithOptions(current, desired, DiffOptions{Tables: tablesFilter})
}

// CompareSchemasWithOptions computes a noise-normalized structural diff from `current`
// to `desired`, emitting DDL in a safe 5-phase execution order:
//  1. Drop affected Foreign Keys on modified/dropped tables
//  2. Create newly added Tables (Kahn FK topological order: parents before children)
//  3. Alter modified Tables (drop old indexes -> alter/add columns -> add indexes -> table opts)
//  4. Add new/modified Foreign Keys
//  5. Drop removed Tables (reverse topological order) and sync Views & Triggers
func CompareSchemasWithOptions(current, desired *SchemaIR, opts DiffOptions) SchemaDiff {
	if current == nil {
		current = &SchemaIR{}
	}
	if desired == nil {
		desired = &SchemaIR{}
	}
	engine := strings.ToLower(strings.TrimSpace(desired.Engine))
	if engine == "" {
		engine = strings.ToLower(strings.TrimSpace(current.Engine))
	}
	ensureSchemaHashes(current)
	ensureSchemaHashes(desired)

	res := SchemaDiff{
		Engine:             engine,
		FromDatabase:       current.Database,
		ToDatabase:         desired.Database,
		FromHash:           current.SchemaHash,
		ToHash:             desired.SchemaHash,
		FromStructuralHash: current.StructuralHash,
		ToStructuralHash:   desired.StructuralHash,
	}

	matcher := newTableMatcher(opts.Tables, opts.ExcludeTables)

	curTables := map[string]TableIR{}
	for _, t := range current.Tables {
		if strings.EqualFold(t.Kind, "VIEW") {
			continue
		}
		if matcher.allow(t.Name) {
			curTables[t.Name] = t
		}
	}
	desTables := map[string]TableIR{}
	for _, t := range desired.Tables {
		if strings.EqualFold(t.Kind, "VIEW") {
			continue
		}
		if matcher.allow(t.Name) {
			desTables[t.Name] = t
		}
	}

	var (
		phase1DropFK    []Change
		phase2AddTable  []Change
		phase3AlterTbl  []Change
		phase4AddFK     []Change
		phase5DropAndVT []Change
	)

	// 1. Identify added tables (FK topo order)
	var added []TableIR
	for name, dt := range desTables {
		if _, ok := curTables[name]; !ok {
			added = append(added, dt)
		}
	}
	for _, dt := range topoSortTables(added) {
		ddls := renderCreateTableStatements(engine, dt)
		phase2AddTable = append(phase2AddTable, Change{
			Kind:  ChangeAddTable,
			Table: dt.Name,
			DDL:   strings.Join(ddls, "\n"),
		})
	}

	// 2. Compare common tables
	var commonNames []string
	for name := range desTables {
		if _, ok := curTables[name]; ok {
			commonNames = append(commonNames, name)
		}
	}
	sort.Strings(commonNames)
	for _, name := range commonNames {
		tblChanges, renames := CompareTablesWithOptions(engine, curTables[name], desTables[name], opts)
		res.PossibleRenames = append(res.PossibleRenames, renames...)
		for _, c := range tblChanges {
			switch c.Kind {
			case ChangeDropForeignKey:
				phase1DropFK = append(phase1DropFK, c)
			case ChangeAddForeignKey:
				phase4AddFK = append(phase4AddFK, c)
			default:
				phase3AlterTbl = append(phase3AlterTbl, c)
			}
		}
	}

	// 3. Identify dropped tables (reverse FK topo order: children before parents)
	var dropped []TableIR
	for name, ct := range curTables {
		if _, ok := desTables[name]; !ok {
			dropped = append(dropped, ct)
		}
	}
	sortedDropped := topoSortTables(dropped)
	for i := len(sortedDropped) - 1; i >= 0; i-- {
		ct := sortedDropped[i]
		ddl := fmt.Sprintf("DROP TABLE %s;", quoteIdent(engine, ct.Name))
		phase5DropAndVT = append(phase5DropAndVT, Change{
			Kind:        ChangeDropTable,
			Table:       ct.Name,
			Destructive: true,
			DDL:         ddl,
		})
	}

	// 4. Views (explicit ViewIR list; falls back to VIEW entries in Tables when ViewIR absent)
	if !opts.IgnoreViews {
		curViews := collectViews(current, matcher)
		desViews := collectViews(desired, matcher)
		for _, name := range sortedKeys(desViews) {
			dv := desViews[name]
			cv, exists := curViews[name]
			if !exists {
				ddl := renderCreateView(engine, dv)
				phase5DropAndVT = append(phase5DropAndVT, Change{
					Kind:  ChangeAddView,
					Table: dv.Name,
					After: normalizeViewDef(dv.Definition),
					DDL:   ddl,
				})
				continue
			}
			if normalizeViewDef(cv.Definition) != normalizeViewDef(dv.Definition) {
				ddl := renderCreateView(engine, dv)
				phase5DropAndVT = append(phase5DropAndVT, Change{
					Kind:   ChangeModifyView,
					Table:  dv.Name,
					Before: normalizeViewDef(cv.Definition),
					After:  normalizeViewDef(dv.Definition),
					DDL:    ddl,
				})
			}
		}
		for _, name := range sortedKeys(curViews) {
			if _, exists := desViews[name]; !exists {
				phase5DropAndVT = append(phase5DropAndVT, Change{
					Kind:        ChangeDropView,
					Table:       name,
					Destructive: true,
					DDL:         fmt.Sprintf("DROP VIEW IF EXISTS %s;", quoteIdent(engine, name)),
				})
			}
		}
	}

	// 5. Triggers
	if !opts.IgnoreTriggers {
		curTrigs := indexTriggers(current.Triggers, matcher)
		desTrigs := indexTriggers(desired.Triggers, matcher)
		for _, name := range sortedKeys(desTrigs) {
			dt := desTrigs[name]
			ct, exists := curTrigs[name]
			if !exists {
				phase5DropAndVT = append(phase5DropAndVT, Change{
					Kind:   ChangeAddTrigger,
					Table:  dt.Table,
					Object: dt.Name,
					After:  formatTriggerSummary(dt),
					DDL:    renderCreateTrigger(engine, dt),
				})
				continue
			}
			if !triggerEqual(ct, dt) {
				phase5DropAndVT = append(phase5DropAndVT, Change{
					Kind:   ChangeModifyTrigger,
					Table:  dt.Table,
					Object: dt.Name,
					Before: formatTriggerSummary(ct),
					After:  formatTriggerSummary(dt),
					DDL:    renderDropTrigger(engine, ct) + "\n" + renderCreateTrigger(engine, dt),
				})
			}
		}
		for _, name := range sortedKeys(curTrigs) {
			if _, exists := desTrigs[name]; !exists {
				ct := curTrigs[name]
				phase5DropAndVT = append(phase5DropAndVT, Change{
					Kind:        ChangeDropTrigger,
					Table:       ct.Table,
					Object:      ct.Name,
					Before:      formatTriggerSummary(ct),
					Destructive: true,
					DDL:         renderDropTrigger(engine, ct),
				})
			}
		}
	}

	// Assemble all 5 ordered phases into res.Changes and res.SuggestedDDL.
	allPhases := [][]Change{phase1DropFK, phase2AddTable, phase3AlterTbl, phase4AddFK, phase5DropAndVT}
	for _, phase := range allPhases {
		for _, c := range phase {
			res.Changes = append(res.Changes, c)
			if c.Destructive {
				res.HasDestructive = true
				res.DestructiveCount++
			} else {
				res.SafeCount++
			}
			if strings.TrimSpace(c.DDL) != "" {
				for _, stmt := range splitRenderedStatements(c.DDL) {
					res.SuggestedDDL = append(res.SuggestedDDL, stmt)
				}
			}
		}
	}

	res.Identical = len(res.Changes) == 0
	return res
}

// CompareTables compares columns, indexes, primary keys, and foreign keys between two TableIRs.
func CompareTables(engine string, current, desired TableIR) ([]Change, []string) {
	return CompareTablesWithOptions(engine, current, desired, DiffOptions{})
}

func CompareTablesWithOptions(engine string, current, desired TableIR, opts DiffOptions) ([]Change, []string) {
	var changes []Change
	var renames []string

	// Foreign keys dropped first so column/index alters succeed.
	curFKs := indexFKs(current.ForeignKeys)
	desFKs := indexFKs(desired.ForeignKeys)
	for _, name := range sortedKeys(curFKs) {
		if dfk, ok := desFKs[name]; !ok || !fkEqual(curFKs[name], dfk) {
			changes = append(changes, Change{
				Kind:        ChangeDropForeignKey,
				Table:       current.Name,
				Object:      name,
				Before:      formatFK(curFKs[name]),
				Destructive: !ok,
				DDL:         renderDropFK(engine, current.Name, name),
			})
		}
	}

	// Primary key changes (previously skipped silently; always flagged destructive).
	curPK := findPrimaryIndex(current.Indexes)
	desPK := findPrimaryIndex(desired.Indexes)
	if !primaryKeyEqual(curPK, desPK) {
		changes = append(changes, Change{
			Kind:        ChangeModifyPrimary,
			Table:       current.Name,
			Object:      "PRIMARY",
			Before:      formatPrimaryKey(curPK),
			After:       formatPrimaryKey(desPK),
			Destructive: true,
			DDL:         renderModifyPrimaryKey(engine, current.Name, curPK, desPK),
		})
	}

	// Non-primary indexes dropped before column drops/modifies.
	curIdxs := indexIndexes(current.Indexes)
	desIdxs := indexIndexes(desired.Indexes)
	for _, name := range sortedKeys(curIdxs) {
		if name == "PRIMARY" || curIdxs[name].Primary {
			continue
		}
		if didx, ok := desIdxs[name]; !ok || !indexEqual(curIdxs[name], didx) {
			changes = append(changes, Change{
				Kind:        ChangeDropIndex,
				Table:       current.Name,
				Object:      name,
				Before:      formatIndex(curIdxs[name]),
				Destructive: !ok,
				DDL:         renderDropIndex(engine, current.Name, name),
			})
		}
	}

	// Columns
	curCols := indexCols(current.Columns)
	desCols := indexCols(desired.Columns)
	var addedCols, droppedCols []ColumnIR

	for _, dc := range desired.Columns {
		cc, exists := curCols[dc.Name]
		if !exists {
			addedCols = append(addedCols, dc)
			colDef, colErr := formatColumnChecked(engine, dc)
			if colErr != nil {
				changes = append(changes, Change{
					Kind:        ChangeAddColumn,
					Table:       current.Name,
					Object:      dc.Name,
					After:       formatColumn(engine, dc),
					Destructive: true,
					Warning:     colErr.Error(),
				})
				continue
			}
			ddl := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s;", quoteIdent(engine, current.Name), colDef)
			if engine == "postgres" && strings.TrimSpace(dc.Comment) != "" {
				ddl += "\n" + renderPGColumnComment(current.Name, dc.Name, dc.Comment)
			}
			changes = append(changes, Change{
				Kind:   ChangeAddColumn,
				Table:  current.Name,
				Object: dc.Name,
				After:  colDef,
				DDL:    ddl,
			})
			continue
		}
		if !columnEqualWithOptions(engine, cc, dc, opts) {
			narrowing, narrowWarn := checkTypeNarrowing(engine, cc.Type, dc.Type)
			modDDL, modErr := renderModifyColumnChecked(engine, current.Name, cc, dc)
			destructive := narrowing || (cc.Nullable && !dc.Nullable)
			warn := narrowWarn
			if modErr != nil {
				destructive = true
				warn = modErr.Error()
				modDDL = ""
			}
			changes = append(changes, Change{
				Kind:        ChangeModifyColumn,
				Table:       current.Name,
				Object:      dc.Name,
				Before:      formatColumn(engine, cc),
				After:       formatColumn(engine, dc),
				Destructive: destructive,
				Warning:     warn,
				DDL:         modDDL,
			})
		}
	}

	for _, cc := range current.Columns {
		if _, exists := desCols[cc.Name]; !exists {
			droppedCols = append(droppedCols, cc)
			changes = append(changes, Change{
				Kind:        ChangeDropColumn,
				Table:       current.Name,
				Object:      cc.Name,
				Before:      formatColumn(engine, cc),
				Destructive: true,
				DDL:         fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s;", quoteIdent(engine, current.Name), quoteIdent(engine, cc.Name)),
			})
		}
	}

	// Detect possible column renames (same normalized type dropped & added).
	for _, dc := range droppedCols {
		for _, ac := range addedCols {
			if normalizeColType(engine, dc.Type) == normalizeColType(engine, ac.Type) {
				renames = append(renames, fmt.Sprintf("%s: possible rename %s -> %s (%s)", current.Name, dc.Name, ac.Name, normalizeColType(engine, dc.Type)))
			}
		}
	}

	// Added or modified secondary indexes
	for _, name := range sortedKeys(desIdxs) {
		if name == "PRIMARY" || desIdxs[name].Primary {
			continue
		}
		if cidx, ok := curIdxs[name]; !ok || !indexEqual(cidx, desIdxs[name]) {
			changes = append(changes, Change{
				Kind:   ChangeAddIndex,
				Table:  current.Name,
				Object: name,
				After:  formatIndex(desIdxs[name]),
				DDL:    renderAddIndex(engine, current.Name, desIdxs[name]),
			})
		}
	}

	// Table options (MySQL engine/charset/collation)
	if engine == "mysql" && !opts.IgnoreCollation {
		curColl := normalizeCharsetName(current.Collation)
		desColl := normalizeCharsetName(desired.Collation)
		curCs := normalizeCharsetName(current.Charset)
		desCs := normalizeCharsetName(desired.Charset)
		if (desColl != "" && curColl != "" && !strings.EqualFold(curColl, desColl)) ||
			(desColl == "" && desCs != "" && curCs != "" && !strings.EqualFold(curCs, desCs)) {
			cs := desired.Charset
			if cs == "" {
				cs = "utf8mb4"
			}
			var ddl string
			if desired.Collation != "" {
				ddl = fmt.Sprintf("ALTER TABLE %s CONVERT TO CHARACTER SET %s COLLATE %s;", quoteIdent(engine, current.Name), cs, desired.Collation)
			} else {
				ddl = fmt.Sprintf("ALTER TABLE %s CONVERT TO CHARACTER SET %s;", quoteIdent(engine, current.Name), cs)
			}
			changes = append(changes, Change{
				Kind:   ChangeAlterTableOpt,
				Table:  current.Name,
				Object: "collation",
				Before: firstNonEmpty(current.Collation, current.Charset),
				After:  firstNonEmpty(desired.Collation, desired.Charset),
				DDL:    ddl,
			})
		}
	}

	// Added or modified foreign keys
	for _, name := range sortedKeys(desFKs) {
		if cfk, ok := curFKs[name]; !ok || !fkEqual(cfk, desFKs[name]) {
			changes = append(changes, Change{
				Kind:   ChangeAddForeignKey,
				Table:  current.Name,
				Object: name,
				After:  formatFK(desFKs[name]),
				DDL:    renderAddFK(engine, current.Name, desFKs[name]),
			})
		}
	}

	return changes, renames
}

// RenderSyncScript builds a reviewable, annotated SQL script combining schema DDL
// and optional data synchronization statements. Destructive statements are wrapped
// in SQL comments when commentDestructive is true so operators consciously opt in.
func RenderSyncScript(header string, schemaDiff *SchemaDiff, dataDiffs []TableDataDiff, commentDestructive bool) string {
	var b strings.Builder
	b.WriteString("-- =====================================================================\n")
	b.WriteString("-- DoSql Cross-Environment Sync Plan (Read-Only Generated, Review First)\n")
	if strings.TrimSpace(header) != "" {
		for _, line := range strings.Split(strings.TrimSpace(header), "\n") {
			b.WriteString("-- " + line + "\n")
		}
	}
	b.WriteString("-- =====================================================================\n\n")

	if schemaDiff != nil && len(schemaDiff.PossibleRenames) > 0 {
		b.WriteString("-- [WARNING] Possible column renames detected (verify before DROP + ADD):\n")
		for _, r := range schemaDiff.PossibleRenames {
			b.WriteString("--   * " + r + "\n")
		}
		b.WriteString("\n")
	}

	if schemaDiff != nil && len(schemaDiff.Changes) > 0 {
		b.WriteString("-- ----- Schema Changes -----\n")
		for _, c := range schemaDiff.Changes {
			if strings.TrimSpace(c.Warning) != "" {
				b.WriteString(fmt.Sprintf("-- [WARNING] %s %s.%s: %s\n", c.Kind, c.Table, c.Object, c.Warning))
			}
			if strings.TrimSpace(c.DDL) == "" {
				continue
			}
			if c.Destructive {
				b.WriteString(fmt.Sprintf("-- [DESTRUCTIVE] %s %s.%s\n", c.Kind, c.Table, c.Object))
				if commentDestructive {
					for _, line := range strings.Split(strings.TrimSpace(c.DDL), "\n") {
						b.WriteString("-- " + line + "\n")
					}
					continue
				}
			}
			b.WriteString(strings.TrimSpace(c.DDL) + "\n")
		}
		b.WriteString("\n")
	}

	hasDataSQL := false
	truncatedTables := 0
	for _, dd := range dataDiffs {
		if dd.Truncated {
			truncatedTables++
		}
		for _, d := range dd.Diffs {
			if strings.TrimSpace(d.FixSQL) != "" {
				hasDataSQL = true
				break
			}
		}
	}
	if hasDataSQL {
		b.WriteString("-- ----- Reference / Config Data Changes -----\n")
		if truncatedTables > 0 {
			b.WriteString("-- [WARNING: PARTIAL_SYNC_TRUNCATED] One or more data tables exceeded the diff cap. This script is PARTIAL — do NOT treat it as a complete full-table sync.\n")
		}
		for _, dd := range dataDiffs {
			var tableStmts []RowDiff
			for _, d := range dd.Diffs {
				if strings.TrimSpace(d.FixSQL) != "" {
					tableStmts = append(tableStmts, d)
				}
			}
			if len(tableStmts) == 0 {
				continue
			}
			if dd.Truncated {
				omitted := dd.OmittedCount
				if omitted == 0 && dd.DiffCount > len(dd.Diffs) {
					omitted = dd.DiffCount - len(dd.Diffs)
				}
				b.WriteString(fmt.Sprintf("-- [PARTIAL RESULT] Table: %s (key=%s, emitted=%d, total_diffs=%d, omitted=%d) — incomplete sync script\n",
					dd.Table, strings.Join(dd.KeyColumns, ","), len(tableStmts), dd.DiffCount, omitted))
			} else {
				b.WriteString(fmt.Sprintf("-- Table: %s (key=%s, diffs=%d)\n", dd.Table, strings.Join(dd.KeyColumns, ","), len(tableStmts)))
			}
			for _, d := range tableStmts {
				if d.Destructive && commentDestructive {
					b.WriteString("-- [DESTRUCTIVE] " + strings.TrimSpace(d.FixSQL) + "\n")
				} else {
					b.WriteString(strings.TrimSpace(d.FixSQL) + "\n")
				}
			}
			b.WriteString("\n")
		}
	}

	return strings.TrimSpace(b.String()) + "\n"
}

// ---------- Helpers & Dialect Normalization ----------

type tableMatcher struct {
	include map[string]bool
	exclude []string
}

func newTableMatcher(include, exclude []string) tableMatcher {
	m := tableMatcher{}
	if len(include) > 0 {
		m.include = map[string]bool{}
		for _, t := range include {
			if s := strings.TrimSpace(t); s != "" {
				m.include[s] = true
			}
		}
	}
	for _, e := range exclude {
		if s := strings.TrimSpace(e); s != "" {
			m.exclude = append(m.exclude, s)
		}
	}
	return m
}

func (m tableMatcher) allow(name string) bool {
	if len(m.include) > 0 && !m.include[name] {
		return false
	}
	for _, pat := range m.exclude {
		if pat == name {
			return false
		}
		if strings.HasSuffix(pat, "*") && strings.HasPrefix(name, strings.TrimSuffix(pat, "*")) {
			return false
		}
		if strings.HasPrefix(pat, "^") {
			if re, err := regexp.Compile(pat); err == nil && re.MatchString(name) {
				return false
			}
		}
	}
	return true
}

func collectViews(ir *SchemaIR, matcher tableMatcher) map[string]ViewIR {
	out := map[string]ViewIR{}
	if ir == nil {
		return out
	}
	for _, v := range ir.Views {
		if matcher.allow(v.Name) {
			out[v.Name] = v
		}
	}
	return out
}

func indexTriggers(triggers []TriggerIR, matcher tableMatcher) map[string]TriggerIR {
	out := map[string]TriggerIR{}
	for _, t := range triggers {
		if t.Table == "" || matcher.allow(t.Table) {
			out[t.Name] = t
		}
	}
	return out
}

func normalizeViewDef(def string) string {
	s := strings.TrimSpace(def)
	s = strings.TrimSuffix(s, ";")
	return strings.Join(strings.Fields(s), " ")
}

func renderCreateView(engine string, v ViewIR) string {
	def := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(v.Definition), ";"))
	if def == "" {
		return fmt.Sprintf("-- VIEW %s definition unavailable", quoteIdent(engine, v.Name))
	}
	return fmt.Sprintf("CREATE OR REPLACE VIEW %s AS %s;", quoteIdent(engine, v.Name), def)
}

func formatTriggerSummary(t TriggerIR) string {
	return strings.TrimSpace(fmt.Sprintf("%s %s ON %s: %s", strings.ToUpper(t.Timing), strings.ToUpper(t.Event), t.Table, normalizeViewDef(t.Statement)))
}

func triggerEqual(a, b TriggerIR) bool {
	return strings.EqualFold(a.Table, b.Table) &&
		strings.EqualFold(a.Timing, b.Timing) &&
		strings.EqualFold(a.Event, b.Event) &&
		normalizeViewDef(a.Statement) == normalizeViewDef(b.Statement)
}

func renderDropTrigger(engine string, t TriggerIR) string {
	if engine == "postgres" {
		return fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON %s;", quoteIdent(engine, t.Name), quoteIdent(engine, t.Table))
	}
	return fmt.Sprintf("DROP TRIGGER IF EXISTS %s;", quoteIdent(engine, t.Name))
}

func renderCreateTrigger(engine string, t TriggerIR) string {
	stmt := strings.TrimSpace(t.Statement)
	if engine == "postgres" && strings.HasPrefix(strings.ToUpper(stmt), "CREATE ") {
		if !strings.HasSuffix(stmt, ";") {
			stmt += ";"
		}
		return stmt
	}
	return fmt.Sprintf("CREATE TRIGGER %s %s %s ON %s FOR EACH ROW %s;",
		quoteIdent(engine, t.Name), strings.ToUpper(t.Timing), strings.ToUpper(t.Event), quoteIdent(engine, t.Table), strings.TrimSuffix(stmt, ";"))
}

var (
	mysqlIntWidthRe = regexp.MustCompile(`^(tinyint|smallint|mediumint|int|integer|bigint)\(\d+\)(\s+unsigned)?(\s+zerofill)?$`)
	varcharLenRe    = regexp.MustCompile(`^(?:character varying|varchar|nvarchar)\((\d+)\)$`)
	decimalPrecRe   = regexp.MustCompile(`^(?:decimal|numeric)\((\d+)(?:,\s*(\d+))?\)$`)
	datetimePrecRe  = regexp.MustCompile(`^(?:datetime|timestamp)(?:\((\d+)\))?$`)
)

// LowercaseOutsideSingleQuotes lowercases SQL type keywords while preserving
// exact casing and characters inside single-quoted string literals (such as
// MySQL ENUM('READY','DONE') / SET('A','B')).
func LowercaseOutsideSingleQuotes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSingle := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inSingle {
			b.WriteByte(ch)
			if ch == '\\' && i+1 < len(s) {
				i++
				b.WriteByte(s[i])
				continue
			}
			if ch == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					b.WriteByte(s[i])
					continue
				}
				inSingle = false
			}
			continue
		}
		if ch == '\'' {
			inSingle = true
			b.WriteByte(ch)
			continue
		}
		if ch >= 'A' && ch <= 'Z' {
			b.WriteByte(ch + ('a' - 'A'))
		} else {
			b.WriteByte(ch)
		}
	}
	return b.String()
}

func collapseWhitespaceOutsideSingleQuotes(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	b.Grow(len(s))
	inSingle := false
	prevSpace := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inSingle {
			b.WriteByte(ch)
			if ch == '\\' && i+1 < len(s) {
				i++
				b.WriteByte(s[i])
				continue
			}
			if ch == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
					b.WriteByte(s[i])
					continue
				}
				inSingle = false
			}
			continue
		}
		if ch == '\'' {
			inSingle = true
			prevSpace = false
			b.WriteByte(ch)
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = false
		b.WriteByte(ch)
	}
	return b.String()
}

func normalizeColType(engine, typ string) string {
	t := collapseWhitespaceOutsideSingleQuotes(LowercaseOutsideSingleQuotes(typ))
	if engine == "mysql" {
		switch t {
		case "bool", "boolean":
			return "tinyint(1)"
		case "integer":
			return "int"
		case "integer unsigned":
			return "int unsigned"
		}
		// Keep tinyint(1) distinct (MySQL boolean idiom), strip display width on all other integer types
		// so MySQL 5.7 int(11) / bigint(20) / int(10) unsigned matches MySQL 8.0 int / bigint / int unsigned.
		if t != "tinyint(1)" {
			if m := mysqlIntWidthRe.FindStringSubmatch(t); len(m) == 4 {
				base := m[1]
				if base == "integer" {
					base = "int"
				}
				return base + m[2] + m[3]
			}
		}
	}
	return t
}

func normalizeCharsetName(s string) string {
	v := strings.ToLower(strings.TrimSpace(s))
	if v == "utf8" {
		return "utf8mb3"
	}
	if strings.HasPrefix(v, "utf8_") {
		return "utf8mb3_" + strings.TrimPrefix(v, "utf8_")
	}
	return v
}

func normalizeDefaultValue(engine, def string) string {
	v := strings.TrimSpace(def)
	if v == "" {
		return ""
	}
	if engine == "mysql" {
		upper := strings.ToUpper(strings.Join(strings.Fields(v), " "))
		switch upper {
		case "CURRENT_TIMESTAMP()", "CURRENT_TIMESTAMP":
			return "CURRENT_TIMESTAMP"
		case "NULL":
			return ""
		}
	}
	return v
}

func normalizeExtra(engine, extra string) string {
	parts := strings.Fields(strings.ToLower(strings.TrimSpace(extra)))
	if len(parts) == 0 {
		return ""
	}
	var kept []string
	for _, p := range parts {
		if engine == "mysql" && p == "default_generated" {
			continue
		}
		if p == "current_timestamp()" {
			p = "current_timestamp"
		}
		kept = append(kept, p)
	}
	return strings.Join(kept, " ")
}

func columnEqualWithOptions(engine string, a, b ColumnIR, opts DiffOptions) bool {
	if normalizeColType(engine, a.Type) != normalizeColType(engine, b.Type) {
		return false
	}
	if a.Nullable != b.Nullable {
		return false
	}
	if normalizeDefaultValue(engine, a.Default) != normalizeDefaultValue(engine, b.Default) {
		return false
	}
	if normalizeExtra(engine, a.Extra) != normalizeExtra(engine, b.Extra) {
		return false
	}
	if strings.TrimSpace(a.GenerationExpr) != strings.TrimSpace(b.GenerationExpr) {
		return false
	}
	if !opts.IgnoreCollation && a.Collation != "" && b.Collation != "" &&
		normalizeCharsetName(a.Collation) != normalizeCharsetName(b.Collation) {
		return false
	}
	if !opts.IgnoreComments && strings.TrimSpace(a.Comment) != strings.TrimSpace(b.Comment) {
		return false
	}
	return true
}

func findPrimaryIndex(idxs []IndexIR) *IndexIR {
	for i := range idxs {
		if idxs[i].Primary || idxs[i].Name == "PRIMARY" {
			cp := idxs[i]
			return &cp
		}
	}
	return nil
}

func primaryKeyEqual(a, b *IndexIR) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if len(a.Columns) != len(b.Columns) {
		return false
	}
	for i := range a.Columns {
		if a.Columns[i] != b.Columns[i] {
			return false
		}
	}
	return true
}

func formatPrimaryKey(pk *IndexIR) string {
	if pk == nil || len(pk.Columns) == 0 {
		return "(none)"
	}
	return fmt.Sprintf("PRIMARY KEY (%s)", strings.Join(pk.Columns, ", "))
}

func renderModifyPrimaryKey(engine, table string, before, after *IndexIR) string {
	t := quoteIdent(engine, table)
	if engine == "mysql" {
		switch {
		case before == nil && after != nil:
			return fmt.Sprintf("ALTER TABLE %s ADD PRIMARY KEY (%s);", t, quoteJoin(engine, after.Columns))
		case before != nil && after == nil:
			return fmt.Sprintf("ALTER TABLE %s DROP PRIMARY KEY;", t)
		default:
			return fmt.Sprintf("ALTER TABLE %s DROP PRIMARY KEY, ADD PRIMARY KEY (%s);", t, quoteJoin(engine, after.Columns))
		}
	}
	var stmts []string
	if before != nil && before.Name != "" {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s;", t, quoteIdent(engine, before.Name)))
	}
	if after != nil {
		stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD PRIMARY KEY (%s);", t, quoteJoin(engine, after.Columns)))
	}
	return strings.Join(stmts, "\n")
}

func indexEqual(a, b IndexIR) bool {
	if a.Unique != b.Unique || a.Primary != b.Primary || len(a.Columns) != len(b.Columns) {
		return false
	}
	if a.Type != "" && b.Type != "" && !strings.EqualFold(a.Type, b.Type) {
		return false
	}
	if strings.TrimSpace(a.Where) != strings.TrimSpace(b.Where) ||
		strings.TrimSpace(a.Expression) != strings.TrimSpace(b.Expression) {
		return false
	}
	for i := range a.Columns {
		if a.Columns[i] != b.Columns[i] {
			return false
		}
	}
	if len(a.SubParts) > 0 || len(b.SubParts) > 0 {
		for i := 0; i < len(a.Columns); i++ {
			var sa, sb int
			if i < len(a.SubParts) {
				sa = a.SubParts[i]
			}
			if i < len(b.SubParts) {
				sb = b.SubParts[i]
			}
			if sa != sb {
				return false
			}
		}
	}
	return true
}

func fkEqual(a, b ForeignKeyIR) bool {
	if a.ReferencedTable != b.ReferencedTable || len(a.Columns) != len(b.Columns) || len(a.ReferencedColumns) != len(b.ReferencedColumns) {
		return false
	}
	for i := range a.Columns {
		if a.Columns[i] != b.Columns[i] {
			return false
		}
	}
	for i := range a.ReferencedColumns {
		if a.ReferencedColumns[i] != b.ReferencedColumns[i] {
			return false
		}
	}
	return strings.EqualFold(a.OnUpdate, b.OnUpdate) && strings.EqualFold(a.OnDelete, b.OnDelete)
}

func intRank(t string) int {
	switch {
	case strings.HasPrefix(t, "tinyint"):
		return 1
	case strings.HasPrefix(t, "smallint"):
		return 2
	case strings.HasPrefix(t, "mediumint"):
		return 3
	case strings.HasPrefix(t, "int"):
		return 4
	case strings.HasPrefix(t, "bigint"):
		return 5
	default:
		return 0
	}
}

func textRank(t string) int {
	switch {
	case strings.HasPrefix(t, "varchar") || strings.HasPrefix(t, "character varying"):
		return 1
	case t == "tinytext":
		return 1
	case t == "text":
		return 2
	case t == "mediumtext":
		return 3
	case t == "longtext":
		return 4
	default:
		return 0
	}
}

func isTypeNarrowing(engine, before, after string) bool {
	narrowing, _ := checkTypeNarrowing(engine, before, after)
	return narrowing
}

func checkTypeNarrowing(engine, before, after string) (bool, string) {
	b := normalizeColType(engine, before)
	a := normalizeColType(engine, after)
	if b == a {
		return false, ""
	}
	if br, ar := intRank(b), intRank(a); br > 0 && ar > 0 {
		if ar < br {
			return true, fmt.Sprintf("integer type narrowing (%s -> %s); verify existing values fit in target range", before, after)
		}
		if strings.Contains(b, "unsigned") && !strings.Contains(a, "unsigned") {
			return true, fmt.Sprintf("unsigned to signed narrowing (%s -> %s); verify existing values fit in signed range", before, after)
		}
	}
	if bm, am := varcharLenRe.FindStringSubmatch(b), varcharLenRe.FindStringSubmatch(a); len(bm) == 2 && len(am) == 2 {
		bn, _ := strconv.Atoi(bm[1])
		an, _ := strconv.Atoi(am[1])
		if an < bn {
			return true, fmt.Sprintf("character length narrowing (%s -> %s); verify max existing length <= %d", before, after, an)
		}
	}
	if bt, at := textRank(b), textRank(a); bt > 0 && at > 0 && at < bt {
		return true, fmt.Sprintf("text capacity narrowing (%s -> %s); verify existing values do not truncate", before, after)
	}
	if strings.HasPrefix(b, "double") && strings.HasPrefix(a, "float") {
		return true, fmt.Sprintf("floating-point precision narrowing (%s -> %s); verify precision loss is acceptable", before, after)
	}
	if bm, am := decimalPrecRe.FindStringSubmatch(b), decimalPrecRe.FindStringSubmatch(a); len(bm) == 3 && len(am) == 3 {
		bp, _ := strconv.Atoi(bm[1])
		bs, _ := strconv.Atoi(bm[2])
		ap, _ := strconv.Atoi(am[1])
		as, _ := strconv.Atoi(am[2])
		bInt := bp - bs
		aInt := ap - as
		if aInt < bInt {
			return true, fmt.Sprintf("DECIMAL/NUMERIC integer digit capacity reduced from %d to %d (%s -> %s); verify existing values will not overflow", bInt, aInt, before, after)
		}
		if as < bs {
			return true, fmt.Sprintf("DECIMAL/NUMERIC fractional scale reduced from %d to %d (%s -> %s); verify existing values will not round/truncate", bs, as, before, after)
		}
		if ap < bp {
			return true, fmt.Sprintf("DECIMAL/NUMERIC precision narrowed (%s -> %s); verify existing values", before, after)
		}
	}
	if bm, am := datetimePrecRe.FindStringSubmatch(b), datetimePrecRe.FindStringSubmatch(a); len(bm) == 2 && len(am) == 2 {
		bp, _ := strconv.Atoi(bm[1])
		ap, _ := strconv.Atoi(am[1])
		if ap < bp {
			return true, fmt.Sprintf("datetime fractional precision narrowed (%s -> %s)", before, after)
		}
	}
	return false, ""
}

// topoSortTables uses Kahn's algorithm so referenced parent tables come before child tables.
func topoSortTables(tables []TableIR) []TableIR {
	if len(tables) <= 1 {
		return tables
	}
	byName := map[string]TableIR{}
	inDegree := map[string]int{}
	dependents := map[string][]string{}
	for _, t := range tables {
		byName[t.Name] = t
		inDegree[t.Name] = 0
	}
	for _, t := range tables {
		seen := map[string]bool{}
		for _, fk := range t.ForeignKeys {
			if fk.ReferencedTable == t.Name || seen[fk.ReferencedTable] {
				continue
			}
			if _, inSet := byName[fk.ReferencedTable]; inSet {
				seen[fk.ReferencedTable] = true
				inDegree[t.Name]++
				dependents[fk.ReferencedTable] = append(dependents[fk.ReferencedTable], t.Name)
			}
		}
	}
	var queue []string
	for name, deg := range inDegree {
		if deg == 0 {
			queue = append(queue, name)
		}
	}
	sort.Strings(queue)
	var out []TableIR
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		out = append(out, byName[curr])
		next := dependents[curr]
		sort.Strings(next)
		for _, child := range next {
			inDegree[child]--
			if inDegree[child] == 0 {
				queue = append(queue, child)
			}
		}
		sort.Strings(queue)
	}
	if len(out) < len(tables) {
		emitted := map[string]bool{}
		for _, t := range out {
			emitted[t.Name] = true
		}
		var rem []string
		for name := range byName {
			if !emitted[name] {
				rem = append(rem, name)
			}
		}
		sort.Strings(rem)
		for _, name := range rem {
			out = append(out, byName[name])
		}
	}
	return out
}

func quoteIdent(engine, name string) string {
	if engine == "mysql" {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func isGeneratedColumn(c ColumnIR) bool {
	if strings.TrimSpace(c.GenerationExpr) != "" {
		return true
	}
	upper := strings.ToUpper(strings.TrimSpace(c.Extra))
	if upper == "" {
		return false
	}
	// DEFAULT_GENERATED is MySQL 8 expression default, not a generated column.
	cleaned := strings.ReplaceAll(upper, "DEFAULT_GENERATED", "")
	return strings.Contains(cleaned, "GENERATED")
}

func generatedColumnStorage(engine string, c ColumnIR) string {
	upper := strings.ToUpper(strings.TrimSpace(c.Extra))
	if strings.Contains(upper, "STORED") {
		return "STORED"
	}
	if strings.Contains(upper, "VIRTUAL") {
		return "VIRTUAL"
	}
	if engine == "postgres" {
		return "STORED"
	}
	return "VIRTUAL"
}

func formatColumnChecked(engine string, c ColumnIR) (string, error) {
	if isGeneratedColumn(c) {
		expr := strings.TrimSpace(c.GenerationExpr)
		if expr == "" {
			return "", fmt.Errorf("generated column %q (%s) is missing generation_expr; refusing to emit invalid DDL", c.Name, strings.TrimSpace(c.Extra))
		}
		var parts []string
		parts = append(parts, quoteIdent(engine, c.Name), c.Type)
		if engine == "mysql" && strings.TrimSpace(c.Collation) != "" {
			if strings.TrimSpace(c.Charset) != "" {
				parts = append(parts, "CHARACTER SET "+strings.TrimSpace(c.Charset))
			}
			parts = append(parts, "COLLATE "+strings.TrimSpace(c.Collation))
		}
		parts = append(parts, fmt.Sprintf("GENERATED ALWAYS AS (%s) %s", expr, generatedColumnStorage(engine, c)))
		if !c.Nullable {
			parts = append(parts, "NOT NULL")
		}
		if engine == "mysql" && strings.TrimSpace(c.Comment) != "" {
			parts = append(parts, "COMMENT "+quoteSQLString(c.Comment))
		}
		return strings.Join(parts, " "), nil
	}
	return formatColumn(engine, c), nil
}

func formatColumn(engine string, c ColumnIR) string {
	if isGeneratedColumn(c) && strings.TrimSpace(c.GenerationExpr) != "" {
		if rendered, err := formatColumnChecked(engine, c); err == nil {
			return rendered
		}
	}
	var parts []string
	parts = append(parts, quoteIdent(engine, c.Name), c.Type)
	if engine == "mysql" && strings.TrimSpace(c.Collation) != "" {
		if strings.TrimSpace(c.Charset) != "" {
			parts = append(parts, "CHARACTER SET "+strings.TrimSpace(c.Charset))
		}
		parts = append(parts, "COLLATE "+strings.TrimSpace(c.Collation))
	}
	if !c.Nullable {
		parts = append(parts, "NOT NULL")
	}
	if def := formatDefaultExpr(engine, c); def != "" {
		parts = append(parts, "DEFAULT "+def)
	}
	if c.Extra != "" && !strings.EqualFold(strings.TrimSpace(c.Extra), "DEFAULT_GENERATED") {
		parts = append(parts, c.Extra)
	}
	if engine == "mysql" && strings.TrimSpace(c.Comment) != "" {
		parts = append(parts, "COMMENT "+quoteSQLString(c.Comment))
	}
	return strings.Join(parts, " ")
}

func quoteSQLString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func renderPGColumnComment(table, col, comment string) string {
	target := quoteIdent("postgres", table) + "." + quoteIdent("postgres", col)
	if strings.TrimSpace(comment) == "" {
		return fmt.Sprintf("COMMENT ON COLUMN %s IS NULL;", target)
	}
	return fmt.Sprintf("COMMENT ON COLUMN %s IS %s;", target, quoteSQLString(comment))
}

func formatDefaultExpr(engine string, c ColumnIR) string {
	def := strings.TrimSpace(c.Default)
	if def == "" {
		return ""
	}
	if engine != "mysql" {
		return def
	}
	if strings.EqualFold(def, "NULL") || strings.EqualFold(def, "CURRENT_TIMESTAMP") ||
		strings.HasPrefix(strings.ToUpper(def), "CURRENT_TIMESTAMP(") ||
		strings.EqualFold(def, "TRUE") || strings.EqualFold(def, "FALSE") {
		return def
	}
	if (strings.HasPrefix(def, "'") && strings.HasSuffix(def, "'")) ||
		(strings.HasPrefix(def, "(") && strings.HasSuffix(def, ")")) ||
		strings.HasPrefix(strings.ToLower(def), "b'") {
		return def
	}
	if isMySQLNumericType(c.Type) && isSimpleNumber(def) {
		return def
	}
	return "'" + strings.ReplaceAll(def, "'", "''") + "'"
}

func isMySQLNumericType(colType string) bool {
	t := strings.ToLower(strings.TrimSpace(colType))
	for _, prefix := range []string{"tinyint", "smallint", "mediumint", "int", "integer", "bigint", "decimal", "numeric", "float", "double", "real", "bit"} {
		if strings.HasPrefix(t, prefix) {
			return true
		}
	}
	return false
}

func isSimpleNumber(s string) bool {
	if s == "" {
		return false
	}
	dot := false
	for i, r := range s {
		if i == 0 && (r == '-' || r == '+') {
			continue
		}
		if r == '.' && !dot {
			dot = true
			continue
		}
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func formatIndexColumns(engine string, idx IndexIR) string {
	if strings.TrimSpace(idx.Expression) != "" && len(idx.Columns) == 0 {
		return idx.Expression
	}
	parts := make([]string, len(idx.Columns))
	for i, col := range idx.Columns {
		q := quoteIdent(engine, col)
		if engine == "mysql" && i < len(idx.SubParts) && idx.SubParts[i] > 0 {
			q = fmt.Sprintf("%s(%d)", q, idx.SubParts[i])
		}
		parts[i] = q
	}
	return strings.Join(parts, ", ")
}

func formatIndex(idx IndexIR) string {
	prefix := "INDEX"
	if idx.Unique {
		prefix = "UNIQUE INDEX"
	}
	cols := strings.Join(idx.Columns, ", ")
	if cols == "" && idx.Expression != "" {
		cols = idx.Expression
	}
	out := fmt.Sprintf("%s %s (%s)", prefix, idx.Name, cols)
	if idx.Where != "" {
		out += " WHERE " + idx.Where
	}
	return out
}

func formatFK(fk ForeignKeyIR) string {
	return fmt.Sprintf("FOREIGN KEY %s (%s) REFERENCES %s (%s)", fk.Name, strings.Join(fk.Columns, ", "), fk.ReferencedTable, strings.Join(fk.ReferencedColumns, ", "))
}

func formatFKActions(fk ForeignKeyIR) string {
	var parts []string
	if upd := strings.TrimSpace(fk.OnUpdate); upd != "" {
		parts = append(parts, "ON UPDATE "+upd)
	}
	if del := strings.TrimSpace(fk.OnDelete); del != "" {
		parts = append(parts, "ON DELETE "+del)
	}
	if len(parts) == 0 {
		return ""
	}
	return " " + strings.Join(parts, " ")
}

func renderCreateTableStatements(engine string, t TableIR) []string {
	var defs []string
	var postStmts []string
	for _, c := range t.Columns {
		defs = append(defs, "  "+formatColumn(engine, c))
	}
	for _, idx := range t.Indexes {
		cols := formatIndexColumns(engine, idx)
		if idx.Primary {
			defs = append(defs, fmt.Sprintf("  PRIMARY KEY (%s)", cols))
		} else if idx.Unique && idx.Where == "" && idx.Expression == "" {
			if engine == "mysql" {
				defs = append(defs, fmt.Sprintf("  UNIQUE KEY %s (%s)", quoteIdent(engine, idx.Name), cols))
			} else {
				defs = append(defs, fmt.Sprintf("  CONSTRAINT %s UNIQUE (%s)", quoteIdent(engine, idx.Name), cols))
			}
		} else {
			if engine == "mysql" && !idx.Unique && idx.Where == "" && idx.Expression == "" {
				keyPrefix := "KEY"
				if strings.EqualFold(idx.Type, "FULLTEXT") {
					keyPrefix = "FULLTEXT KEY"
				} else if strings.EqualFold(idx.Type, "SPATIAL") {
					keyPrefix = "SPATIAL KEY"
				}
				defs = append(defs, fmt.Sprintf("  %s %s (%s)", keyPrefix, quoteIdent(engine, idx.Name), cols))
			} else {
				postStmts = append(postStmts, renderCreateIndex(engine, t.Name, idx, false))
			}
		}
	}
	for _, fk := range t.ForeignKeys {
		defs = append(defs, fmt.Sprintf("  CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)%s",
			quoteIdent(engine, fk.Name), quoteJoin(engine, fk.Columns), quoteIdent(engine, fk.ReferencedTable), quoteJoin(engine, fk.ReferencedColumns), formatFKActions(fk)))
	}
	suffix := ""
	if engine == "mysql" {
		tblEng := firstNonEmpty(t.Engine, "InnoDB")
		cs := firstNonEmpty(t.Charset, "utf8mb4")
		suffix = fmt.Sprintf(" ENGINE=%s DEFAULT CHARSET=%s", tblEng, cs)
		if strings.TrimSpace(t.Collation) != "" {
			suffix += " COLLATE=" + strings.TrimSpace(t.Collation)
		}
	}
	createStmt := fmt.Sprintf("CREATE TABLE %s (\n%s\n)%s;", quoteIdent(engine, t.Name), strings.Join(defs, ",\n"), suffix)
	return append([]string{createStmt}, postStmts...)
}

func renderModifyColumn(engine, table string, before, after ColumnIR) string {
	ddl, _ := renderModifyColumnChecked(engine, table, before, after)
	return ddl
}

func renderModifyColumnChecked(engine, table string, before, after ColumnIR) (string, error) {
	if engine == "postgres" {
		if isGeneratedColumn(after) && strings.TrimSpace(after.GenerationExpr) == "" {
			return "", fmt.Errorf("generated column %q is missing generation_expr; refusing to emit invalid DDL", after.Name)
		}
		var stmts []string
		t := quoteIdent(engine, table)
		c := quoteIdent(engine, after.Name)
		typeChanged := normalizeColType(engine, before.Type) != normalizeColType(engine, after.Type)
		collChanged := strings.TrimSpace(after.Collation) != "" &&
			normalizeCharsetName(before.Collation) != normalizeCharsetName(after.Collation)
		if typeChanged || collChanged {
			stmt := fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s TYPE %s", t, c, after.Type)
			if collChanged {
				stmt += " COLLATE " + quoteIdent(engine, after.Collation)
			}
			stmts = append(stmts, stmt+";")
		}
		if normalizeDefaultValue(engine, before.Default) != normalizeDefaultValue(engine, after.Default) {
			if strings.TrimSpace(after.Default) == "" {
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP DEFAULT;", t, c))
			} else {
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET DEFAULT %s;", t, c, formatDefaultExpr(engine, after)))
			}
		}
		if before.Nullable != after.Nullable {
			if !after.Nullable {
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s SET NOT NULL;", t, c))
			} else {
				stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ALTER COLUMN %s DROP NOT NULL;", t, c))
			}
		}
		if strings.TrimSpace(before.Comment) != strings.TrimSpace(after.Comment) {
			stmts = append(stmts, renderPGColumnComment(table, after.Name, after.Comment))
		}
		if len(stmts) == 0 {
			return "", fmt.Errorf("column %q metadata diff (%s -> %s) cannot be expressed safely as PostgreSQL ALTER COLUMN DDL", after.Name, before.Extra, after.Extra)
		}
		return strings.Join(stmts, "\n"), nil
	}
	colDef, err := formatColumnChecked(engine, after)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("ALTER TABLE %s MODIFY COLUMN %s;", quoteIdent(engine, table), colDef), nil
}

func renderAddIndex(engine, table string, idx IndexIR) string {
	return renderCreateIndex(engine, table, idx, true)
}

func renderCreateIndex(engine, table string, idx IndexIR, concurrent bool) string {
	unique := ""
	if idx.Unique {
		unique = "UNIQUE "
	}
	cols := formatIndexColumns(engine, idx)
	if engine == "postgres" {
		where := ""
		if strings.TrimSpace(idx.Where) != "" {
			where = " WHERE " + strings.TrimSpace(idx.Where)
		}
		conc := ""
		if concurrent {
			conc = "CONCURRENTLY "
		}
		return fmt.Sprintf("CREATE %sINDEX %s%s ON %s (%s)%s;", unique, conc, quoteIdent(engine, idx.Name), quoteIdent(engine, table), cols, where)
	}
	if strings.EqualFold(idx.Type, "FULLTEXT") {
		return fmt.Sprintf("CREATE FULLTEXT INDEX %s ON %s (%s);", quoteIdent(engine, idx.Name), quoteIdent(engine, table), cols)
	}
	return fmt.Sprintf("CREATE %sINDEX %s ON %s (%s);", unique, quoteIdent(engine, idx.Name), quoteIdent(engine, table), cols)
}

func renderDropIndex(engine, table, name string) string {
	if engine == "postgres" {
		return fmt.Sprintf("DROP INDEX CONCURRENTLY %s;", quoteIdent(engine, name))
	}
	return fmt.Sprintf("DROP INDEX %s ON %s;", quoteIdent(engine, name), quoteIdent(engine, table))
}

func renderAddFK(engine, table string, fk ForeignKeyIR) string {
	return fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)%s;",
		quoteIdent(engine, table), quoteIdent(engine, fk.Name), quoteJoin(engine, fk.Columns), quoteIdent(engine, fk.ReferencedTable), quoteJoin(engine, fk.ReferencedColumns), formatFKActions(fk))
}

func renderDropFK(engine, table, name string) string {
	if engine == "mysql" {
		return fmt.Sprintf("ALTER TABLE %s DROP FOREIGN KEY %s;", quoteIdent(engine, table), quoteIdent(engine, name))
	}
	return fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s;", quoteIdent(engine, table), quoteIdent(engine, name))
}

func quoteJoin(engine string, cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = quoteIdent(engine, c)
	}
	return strings.Join(out, ", ")
}

func splitRenderedStatements(ddl string) []string {
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(ddl), "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	// Preserve multi-line CREATE TABLE as one entry in SuggestedDDL.
	if strings.HasPrefix(strings.TrimSpace(ddl), "CREATE TABLE ") {
		parts := strings.Split(strings.TrimSpace(ddl), ";\n")
		out = make([]string, 0, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if !strings.HasSuffix(p, ";") {
				p += ";"
			}
			out = append(out, p)
		}
	}
	return out
}

func indexCols(cols []ColumnIR) map[string]ColumnIR {
	m := make(map[string]ColumnIR, len(cols))
	for _, c := range cols {
		m[c.Name] = c
	}
	return m
}

func indexIndexes(idxs []IndexIR) map[string]IndexIR {
	m := make(map[string]IndexIR, len(idxs))
	for _, idx := range idxs {
		m[idx.Name] = idx
	}
	return m
}

func indexFKs(fks []ForeignKeyIR) map[string]ForeignKeyIR {
	m := make(map[string]ForeignKeyIR, len(fks))
	for _, fk := range fks {
		m[fk.Name] = fk
	}
	return m
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
