package diff

import "github.com/user/doops/dosqlir"

type ChangeKind = dosqlir.ChangeKind
type Change = dosqlir.Change
type DiffOptions = dosqlir.DiffOptions
type SchemaDiff = dosqlir.SchemaDiff

const (
	ChangeAddTable       = dosqlir.ChangeAddTable
	ChangeDropTable      = dosqlir.ChangeDropTable
	ChangeAlterTableOpt  = dosqlir.ChangeAlterTableOpt
	ChangeAddColumn      = dosqlir.ChangeAddColumn
	ChangeDropColumn     = dosqlir.ChangeDropColumn
	ChangeModifyColumn   = dosqlir.ChangeModifyColumn
	ChangeModifyPrimary  = dosqlir.ChangeModifyPrimary
	ChangeAddIndex       = dosqlir.ChangeAddIndex
	ChangeDropIndex      = dosqlir.ChangeDropIndex
	ChangeAddForeignKey  = dosqlir.ChangeAddForeignKey
	ChangeDropForeignKey = dosqlir.ChangeDropForeignKey
	ChangeAddView        = dosqlir.ChangeAddView
	ChangeModifyView     = dosqlir.ChangeModifyView
	ChangeDropView       = dosqlir.ChangeDropView
	ChangeAddTrigger     = dosqlir.ChangeAddTrigger
	ChangeModifyTrigger  = dosqlir.ChangeModifyTrigger
	ChangeDropTrigger    = dosqlir.ChangeDropTrigger
)

func CompareSchemas(current, desired *dosqlir.SchemaIR, tablesFilter []string) SchemaDiff {
	return dosqlir.CompareSchemas(current, desired, tablesFilter)
}

func CompareSchemasWithOptions(current, desired *dosqlir.SchemaIR, opts DiffOptions) SchemaDiff {
	return dosqlir.CompareSchemasWithOptions(current, desired, opts)
}

func CompareTables(engine string, current, desired dosqlir.TableIR) ([]Change, []string) {
	return dosqlir.CompareTables(engine, current, desired)
}
