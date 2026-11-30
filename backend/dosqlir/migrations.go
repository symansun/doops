package dosqlir

import (
	"sort"
	"strconv"
	"strings"
)

type MigrationMismatch struct {
	Version         string `json:"version"`
	Description     string `json:"description,omitempty"`
	TargetChecksum  string `json:"target_checksum,omitempty"`
	SourceChecksum  string `json:"source_checksum,omitempty"`
	TargetSuccess   bool   `json:"target_success"`
	SourceSuccess   bool   `json:"source_success"`
	MismatchDetails string `json:"mismatch_details,omitempty"`
}

// MigrationDiff compares the target/current database's migration ledger against the
// source/reference database's migration ledger.
type MigrationDiff struct {
	Available          bool                `json:"available"`
	TargetLedgerKind   string              `json:"target_ledger_kind,omitempty"`
	SourceLedgerKind   string              `json:"source_ledger_kind,omitempty"`
	TargetTable        string              `json:"target_table,omitempty"`
	SourceTable        string              `json:"source_table,omitempty"`
	Status             string              `json:"status"` // identical | behind | ahead | diverged | unavailable
	MissingInTarget    []MigrationEntryIR  `json:"missing_in_target,omitempty"`
	ExtraInTarget      []MigrationEntryIR  `json:"extra_in_target,omitempty"`
	ChecksumMismatches []MigrationMismatch `json:"checksum_mismatches,omitempty"`
	FailedInTarget     []MigrationEntryIR  `json:"failed_in_target,omitempty"`
	FailedInSource     []MigrationEntryIR  `json:"failed_in_source,omitempty"`
}

// CompareMigrations diffs targetLedger (the environment being audited) against
// sourceLedger (the reference/desired environment).
func CompareMigrations(targetLedger, sourceLedger *MigrationLedgerIR) MigrationDiff {
	out := MigrationDiff{Status: "unavailable"}
	if targetLedger != nil {
		out.TargetLedgerKind = targetLedger.LedgerKind
		out.TargetTable = targetLedger.Table
	}
	if sourceLedger != nil {
		out.SourceLedgerKind = sourceLedger.LedgerKind
		out.SourceTable = sourceLedger.Table
	}
	targetHas := targetLedger != nil && targetLedger.LedgerKind != "" && targetLedger.LedgerKind != "none"
	sourceHas := sourceLedger != nil && sourceLedger.LedgerKind != "" && sourceLedger.LedgerKind != "none"
	if !targetHas && !sourceHas {
		return out
	}
	out.Available = true

	targetMap := map[string]MigrationEntryIR{}
	sourceMap := map[string]MigrationEntryIR{}
	if targetLedger != nil {
		for _, e := range targetLedger.Applied {
			v := strings.TrimSpace(e.Version)
			if v == "" {
				continue
			}
			targetMap[v] = e
			if !e.Success {
				out.FailedInTarget = append(out.FailedInTarget, e)
			}
		}
	}
	if sourceLedger != nil {
		for _, e := range sourceLedger.Applied {
			v := strings.TrimSpace(e.Version)
			if v == "" {
				continue
			}
			sourceMap[v] = e
			if !e.Success {
				out.FailedInSource = append(out.FailedInSource, e)
			}
		}
	}

	for v, src := range sourceMap {
		tgt, ok := targetMap[v]
		if !ok {
			out.MissingInTarget = append(out.MissingInTarget, src)
			continue
		}
		srcSum := strings.TrimSpace(src.Checksum)
		tgtSum := strings.TrimSpace(tgt.Checksum)
		if (srcSum != "" && tgtSum != "" && srcSum != tgtSum) || src.Success != tgt.Success {
			detail := "checksum mismatch"
			if src.Success != tgt.Success {
				detail = "applied success state mismatch"
			}
			out.ChecksumMismatches = append(out.ChecksumMismatches, MigrationMismatch{
				Version:         v,
				Description:     firstNonEmpty(src.Description, tgt.Description),
				TargetChecksum:  tgtSum,
				SourceChecksum:  srcSum,
				TargetSuccess:   tgt.Success,
				SourceSuccess:   src.Success,
				MismatchDetails: detail,
			})
		}
	}
	for v, tgt := range targetMap {
		if _, ok := sourceMap[v]; !ok {
			out.ExtraInTarget = append(out.ExtraInTarget, tgt)
		}
	}

	sortMigrationEntries(out.MissingInTarget)
	sortMigrationEntries(out.ExtraInTarget)
	sortMigrationEntries(out.FailedInTarget)
	sortMigrationEntries(out.FailedInSource)
	sort.Slice(out.ChecksumMismatches, func(i, j int) bool {
		return compareVersionStrings(out.ChecksumMismatches[i].Version, out.ChecksumMismatches[j].Version) < 0
	})

	switch {
	case len(out.ChecksumMismatches) > 0 || len(out.FailedInTarget) > 0 || len(out.FailedInSource) > 0 ||
		(len(out.MissingInTarget) > 0 && len(out.ExtraInTarget) > 0):
		out.Status = "diverged"
	case len(out.MissingInTarget) > 0:
		out.Status = "behind"
	case len(out.ExtraInTarget) > 0:
		out.Status = "ahead"
	default:
		out.Status = "identical"
	}
	return out
}

func sortMigrationEntries(items []MigrationEntryIR) {
	sort.Slice(items, func(i, j int) bool {
		return compareVersionStrings(items[i].Version, items[j].Version) < 0
	})
}

func compareVersionStrings(a, b string) int {
	pa := strings.Split(strings.TrimLeft(strings.TrimSpace(a), "vV"), ".")
	pb := strings.Split(strings.TrimLeft(strings.TrimSpace(b), "vV"), ".")
	maxLen := len(pa)
	if len(pb) > maxLen {
		maxLen = len(pb)
	}
	for i := 0; i < maxLen; i++ {
		var sa, sb string
		if i < len(pa) {
			sa = pa[i]
		}
		if i < len(pb) {
			sb = pb[i]
		}
		na, errA := strconv.ParseInt(sa, 10, 64)
		nb, errB := strconv.ParseInt(sb, 10, 64)
		if errA == nil && errB == nil {
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
			continue
		}
		if sa != sb {
			if sa < sb {
				return -1
			}
			return 1
		}
	}
	return strings.Compare(a, b)
}
