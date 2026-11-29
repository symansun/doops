package dosqlir

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strings"
)

const BundleVersionV1 = "dosql.bundle/v1"

// SchemaBundle is the canonical, credential-free cross-environment database snapshot
// used for both online Gateway-orchestrated comparisons and offline/air-gapped file diffs.
type SchemaBundle struct {
	BundleVersion string             `json:"bundle_version"`
	CapturedAt    string             `json:"captured_at,omitempty"`
	Source        BundleSource       `json:"source"`
	Capabilities  BundleCapabilities `json:"capabilities"`
	Migrations    *MigrationLedgerIR `json:"migrations,omitempty"`
	Schema        *SchemaIR          `json:"schema"`
}

type BundleSource struct {
	Cluster       string `json:"cluster,omitempty"`
	Instance      string `json:"instance,omitempty"`
	Engine        string `json:"engine"`
	ServerVersion string `json:"server_version,omitempty"`
	Database      string `json:"database"`
	Credential    string `json:"credential,omitempty"`
}

// BundleCapabilities records which optional metadata layers the source Agent collected
// so Gateway/CLI degrade transparently when comparing against older Agents.
type BundleCapabilities struct {
	Tables     bool `json:"tables"`
	Views      bool `json:"views"`
	Triggers   bool `json:"triggers"`
	Migrations bool `json:"migrations"`
}

// MigrationLedgerIR captures the applied migration history discovered from standard
// migration tables (DoSql, Flyway, Liquibase, golang-migrate, Alembic).
type MigrationLedgerIR struct {
	LedgerKind string             `json:"ledger_kind"` // dosql | flyway | liquibase | golang_migrate | alembic | none
	Table      string             `json:"table,omitempty"`
	Applied    []MigrationEntryIR `json:"applied,omitempty"`
}

type MigrationEntryIR struct {
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
	Checksum    string `json:"checksum,omitempty"`
	Success     bool   `json:"success"`
	InstalledOn string `json:"installed_on,omitempty"`
}

// SchemaIR is the canonical, noise-stripped structural representation of a database.
// Runtime noise (AUTO_INCREMENT counters, EstimatedRows) is excluded from hashes.
type SchemaIR struct {
	Engine         string      `json:"engine"`
	Database       string      `json:"database"`
	ServerVersion  string      `json:"server_version,omitempty"`
	SchemaHash     string      `json:"schema_hash"`
	StructuralHash string      `json:"structural_hash,omitempty"`
	TableCount     int         `json:"table_count"`
	Tables         []TableIR   `json:"tables"`
	Views          []ViewIR    `json:"views,omitempty"`
	Triggers       []TriggerIR `json:"triggers,omitempty"`
}

type TableIR struct {
	Name             string              `json:"name"`
	Kind             string              `json:"kind"` // TABLE | VIEW | COLLECTION
	Engine           string              `json:"engine,omitempty"`
	Charset          string              `json:"charset,omitempty"`
	Collation        string              `json:"collation,omitempty"`
	EstimatedRows    int64               `json:"estimated_rows,omitempty"`
	Comment          string              `json:"comment,omitempty"`
	Columns          []ColumnIR          `json:"columns,omitempty"`
	Indexes          []IndexIR           `json:"indexes,omitempty"`
	ForeignKeys      []ForeignKeyIR      `json:"foreign_keys,omitempty"`
	CheckConstraints []CheckConstraintIR `json:"check_constraints,omitempty"`
}

type ColumnIR struct {
	Name           string `json:"name"`
	Type           string `json:"type"`
	Nullable       bool   `json:"nullable"`
	Default        string `json:"default,omitempty"`
	Extra          string `json:"extra,omitempty"`
	Charset        string `json:"charset,omitempty"`
	Collation      string `json:"collation,omitempty"`
	GenerationExpr string `json:"generation_expr,omitempty"`
	Comment        string `json:"comment,omitempty"`
}

type IndexIR struct {
	Name       string   `json:"name"`
	Unique     bool     `json:"unique"`
	Primary    bool     `json:"primary,omitempty"`
	Columns    []string `json:"columns"`
	SubParts   []int    `json:"sub_parts,omitempty"`
	Type       string   `json:"type,omitempty"`
	Where      string   `json:"where,omitempty"`
	Expression string   `json:"expression,omitempty"`
}

type ForeignKeyIR struct {
	Name              string   `json:"name"`
	Columns           []string `json:"columns"`
	ReferencedTable   string   `json:"referenced_table"`
	ReferencedColumns []string `json:"referenced_columns"`
	OnUpdate          string   `json:"on_update,omitempty"`
	OnDelete          string   `json:"on_delete,omitempty"`
}

type CheckConstraintIR struct {
	Name       string `json:"name"`
	Expression string `json:"expression"`
}

type ViewIR struct {
	Name       string `json:"name"`
	Definition string `json:"definition"`
}

type TriggerIR struct {
	Name      string `json:"name"`
	Table     string `json:"table"`
	Timing    string `json:"timing,omitempty"` // BEFORE | AFTER | INSTEAD OF
	Event     string `json:"event,omitempty"`  // INSERT | UPDATE | DELETE
	Statement string `json:"statement"`
}

// ComputeHash produces a deterministic database-scoped structural hash ignoring
// runtime noise (EstimatedRows). Preserved for backwards compatibility with single-DB snapshots.
func (s *SchemaIR) ComputeHash() string {
	clone := s.canonicalClone(true)
	raw, _ := json.Marshal(clone)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ComputeStructuralHash produces a database-name-independent canonical structural
// hash so identical schemas under different DB names (e.g. zhiyong_prod vs zhiyong_oilan)
// produce the exact same fingerprint.
func (s *SchemaIR) ComputeStructuralHash() string {
	clone := s.canonicalClone(false)
	raw, _ := json.Marshal(clone)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (s *SchemaIR) canonicalClone(includeDatabase bool) SchemaIR {
	if s == nil {
		return SchemaIR{}
	}
	clone := SchemaIR{
		Engine: strings.ToLower(strings.TrimSpace(s.Engine)),
		Tables: make([]TableIR, len(s.Tables)),
	}
	if includeDatabase {
		clone.Database = s.Database
	}
	for i, t := range s.Tables {
		t.EstimatedRows = 0
		if len(t.Indexes) > 1 {
			idxs := make([]IndexIR, len(t.Indexes))
			copy(idxs, t.Indexes)
			sort.Slice(idxs, func(a, b int) bool { return idxs[a].Name < idxs[b].Name })
			t.Indexes = idxs
		}
		if len(t.ForeignKeys) > 1 {
			fks := make([]ForeignKeyIR, len(t.ForeignKeys))
			copy(fks, t.ForeignKeys)
			sort.Slice(fks, func(a, b int) bool { return fks[a].Name < fks[b].Name })
			t.ForeignKeys = fks
		}
		if len(t.CheckConstraints) > 1 {
			c := make([]CheckConstraintIR, len(t.CheckConstraints))
			copy(c, t.CheckConstraints)
			sort.Slice(c, func(a, b int) bool { return c[a].Name < c[b].Name })
			t.CheckConstraints = c
		}
		clone.Tables[i] = t
	}
	sort.Slice(clone.Tables, func(i, j int) bool { return clone.Tables[i].Name < clone.Tables[j].Name })
	if len(s.Views) > 0 {
		clone.Views = make([]ViewIR, len(s.Views))
		copy(clone.Views, s.Views)
		sort.Slice(clone.Views, func(i, j int) bool { return clone.Views[i].Name < clone.Views[j].Name })
	}
	if len(s.Triggers) > 0 {
		clone.Triggers = make([]TriggerIR, len(s.Triggers))
		copy(clone.Triggers, s.Triggers)
		sort.Slice(clone.Triggers, func(i, j int) bool { return clone.Triggers[i].Name < clone.Triggers[j].Name })
	}
	return clone
}

// ParseSchemaBundle decodes either a full SchemaBundle v1 JSON, an inspect action envelope
// (`{"mode":"inspect","schema":{...},"migrations":{...}}`), or a bare SchemaIR JSON so
// older Agent outputs and offline snapshots interoperate seamlessly.
func ParseSchemaBundle(raw []byte) (*SchemaBundle, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, errInvalidBundle("empty snapshot payload")
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &probe); err != nil {
		return nil, errInvalidBundle("invalid JSON: " + err.Error())
	}
	if _, hasVer := probe["bundle_version"]; hasVer {
		var b SchemaBundle
		if err := json.Unmarshal([]byte(trimmed), &b); err != nil {
			return nil, errInvalidBundle(err.Error())
		}
		if b.Schema == nil {
			return nil, errInvalidBundle("schema_bundle missing schema field")
		}
		ensureSchemaHashes(b.Schema)
		return &b, nil
	}
	if _, hasSchema := probe["schema"]; hasSchema {
		var env struct {
			Mode          string             `json:"mode"`
			Credential    string             `json:"credential"`
			ServerVersion string             `json:"server_version"`
			Capabilities  BundleCapabilities `json:"capabilities"`
			Migrations    *MigrationLedgerIR `json:"migrations"`
			Schema        *SchemaIR          `json:"schema"`
		}
		if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
			return nil, errInvalidBundle(err.Error())
		}
		if env.Schema == nil {
			return nil, errInvalidBundle("inspect payload missing schema")
		}
		ensureSchemaHashes(env.Schema)
		caps := env.Capabilities
		if !caps.Tables && !caps.Views && !caps.Triggers && !caps.Migrations {
			caps.Tables = true
			caps.Views = len(env.Schema.Views) > 0
			caps.Triggers = len(env.Schema.Triggers) > 0
			caps.Migrations = env.Migrations != nil
		}
		return &SchemaBundle{
			BundleVersion: BundleVersionV1,
			Source: BundleSource{
				Engine:        env.Schema.Engine,
				ServerVersion: firstNonEmpty(env.ServerVersion, env.Schema.ServerVersion),
				Database:      env.Schema.Database,
				Credential:    env.Credential,
			},
			Capabilities: caps,
			Migrations:   env.Migrations,
			Schema:       env.Schema,
		}, nil
	}
	var ir SchemaIR
	if err := json.Unmarshal([]byte(trimmed), &ir); err != nil {
		return nil, errInvalidBundle(err.Error())
	}
	if ir.Engine == "" && ir.Database == "" && len(ir.Tables) == 0 {
		return nil, errInvalidBundle("unrecognized schema snapshot JSON")
	}
	ensureSchemaHashes(&ir)
	return &SchemaBundle{
		BundleVersion: BundleVersionV1,
		Source: BundleSource{
			Engine:        ir.Engine,
			ServerVersion: ir.ServerVersion,
			Database:      ir.Database,
		},
		Capabilities: BundleCapabilities{
			Tables:   true,
			Views:    len(ir.Views) > 0,
			Triggers: len(ir.Triggers) > 0,
		},
		Schema: &ir,
	}, nil
}

func ensureSchemaHashes(ir *SchemaIR) {
	if ir == nil {
		return
	}
	if ir.SchemaHash == "" {
		ir.SchemaHash = ir.ComputeHash()
	}
	if ir.StructuralHash == "" {
		ir.StructuralHash = ir.ComputeStructuralHash()
	}
	if ir.TableCount == 0 && len(ir.Tables) > 0 {
		ir.TableCount = len(ir.Tables)
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

type bundleError string

func (e bundleError) Error() string { return string(e) }

func errInvalidBundle(msg string) error {
	return bundleError("dosql_bundle_invalid: " + msg)
}
