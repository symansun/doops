package agentserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const (
	kbMaxTitleBytes   = 180
	kbMaxSummaryBytes = 240
	kbMaxSnippetBytes = 300
	kbMCPDefaultLimit = 20
	kbMCPMaxLimit     = 50
)

type fileLibraryDocSummary struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	Title     string `json:"title"`
	Category  string `json:"category"`
	Summary   string `json:"summary,omitempty"`
	Snippet   string `json:"snippet,omitempty"`
	SizeBytes int64  `json:"size_bytes"`
	UpdatedAt string `json:"updated_at,omitempty"`
	Score     int    `json:"score,omitempty"`
}

type kbReadMCPRequest struct {
	Operation string `json:"operation"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Query     string `json:"query,omitempty"`
	Scope     string `json:"scope,omitempty"`
	Category  string `json:"category,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

func inferDocCategoryFromPath(docPath string) string {
	lower := strings.ToLower(strings.TrimSpace(docPath))
	switch {
	case strings.Contains(lower, "postmortem") || strings.Contains(lower, "复盘"):
		return "postmortem"
	case strings.Contains(lower, "runbook") || strings.Contains(lower, "手册") || strings.Contains(lower, "预案"):
		return "runbook"
	case strings.Contains(lower, "baseline") || strings.Contains(lower, "基线") || strings.Contains(lower, "白名单"):
		return "baseline"
	case strings.Contains(lower, "architecture") || strings.Contains(lower, "arch/") || strings.Contains(lower, "架构") || strings.Contains(lower, "拓扑"):
		return "architecture"
	default:
		return "general"
	}
}

func extractDocTitle(docPath, content string) string {
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			if heading != "" {
				return TruncateUTF8Head(heading, kbMaxTitleBytes)
			}
		}
	}
	base := path.Base(docPath)
	stem := strings.TrimSuffix(base, path.Ext(base))
	if stem == "" {
		stem = docPath
	}
	return TruncateUTF8Head(stem, kbMaxTitleBytes)
}

func extractDocSummary(content string) string {
	var parts []string
	totalBytes := 0
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "---") || strings.HasPrefix(trimmed, "===") {
			continue
		}
		trimmed = strings.TrimSpace(strings.TrimLeft(trimmed, "#>-* "))
		if trimmed == "" {
			continue
		}
		parts = append(parts, trimmed)
		totalBytes += len(trimmed) + 1
		if totalBytes >= kbMaxSummaryBytes || len(parts) >= 3 {
			break
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return TruncateUTF8Head(strings.Join(parts, " "), kbMaxSummaryBytes)
}

func scoreFileLibraryDoc(terms []string, title, docPath, category, content string) (int, bool) {
	if len(terms) == 0 {
		return 10, true
	}
	lowTitle := strings.ToLower(title)
	lowPath := strings.ToLower(docPath)
	lowCat := strings.ToLower(category)
	lowContent := strings.ToLower(content)
	score := 0
	for _, term := range terms {
		matched := false
		if strings.Contains(lowTitle, term) {
			score += 90
			matched = true
		}
		if strings.Contains(lowPath, term) {
			score += 75
			matched = true
		}
		if strings.Contains(lowCat, term) {
			score += 60
			matched = true
		}
		if strings.Contains(lowContent, term) {
			score += 30
			matched = true
		}
		if !matched {
			return 0, false
		}
	}
	return score, true
}

func buildDocSnippet(content string, terms []string) string {
	if len(terms) == 0 {
		return extractDocSummary(content)
	}
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		low := strings.ToLower(trimmed)
		for _, term := range terms {
			if strings.Contains(low, term) {
				return TruncateUTF8Head(trimmed, kbMaxSnippetBytes)
			}
		}
	}
	return extractDocSummary(content)
}

// handleKBReadMCPCall serves read-only Markdown/text document listing, search,
// and reading directly from the Agent's unified persistent File Library.
func handleKBReadMCPCall(_ context.Context, boundSessionID string, rawArgs json.RawMessage) (string, error) {
	var req kbReadMCPRequest
	dec := json.NewDecoder(bytes.NewReader(rawArgs))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return "", fmt.Errorf("invalid kb_read arguments: %v", err)
	}
	req.Operation = strings.ToLower(strings.TrimSpace(req.Operation))
	if req.Operation != "list" && req.Operation != "search" && req.Operation != "read" {
		return "", errors.New("kb_read requires operation list, search, or read")
	}

	flRoot, err := fileLibraryRoot()
	if err != nil {
		return "", err
	}
	if _, statErr := os.Stat(flRoot); os.IsNotExist(statErr) {
		_ = os.MkdirAll(flRoot, 0o755)
	}
	mount := inspectFileLibraryMount(flRoot)
	limit := req.Limit
	if limit <= 0 {
		limit = kbMCPDefaultLimit
	}
	if limit > kbMCPMaxLimit {
		limit = kbMCPMaxLimit
	}
	catFilter := strings.ToLower(strings.TrimSpace(req.Category))

	switch req.Operation {
	case "read":
		target := strings.TrimSpace(req.Name)
		if target == "" {
			target = strings.TrimSpace(req.ID)
		}
		if target == "" {
			return "", errors.New("kb_read operation=read requires name or path")
		}
		var absPath string
		if filepath.IsAbs(target) {
			absPath = target
		} else {
			absPath = filepath.Join(flRoot, filepath.FromSlash(target))
			if _, statErr := os.Stat(absPath); statErr != nil {
				alt := filepath.Join(flRoot, "knowledge", filepath.FromSlash(target))
				if _, altErr := os.Stat(alt); altErr == nil {
					absPath = alt
				}
			}
		}
		if !isPathInFileLibrary(absPath) {
			return "", fmt.Errorf("unsafe file library path: %q", target)
		}
		text, rErr := readFileLibraryFile(boundSessionID, absPath)
		if rErr != nil {
			return "", rErr
		}
		return RedactSecretText(text), nil

	case "list":
		docs, lErr := listFileLibraryTextDocuments(flRoot)
		if lErr != nil {
			return "", lErr
		}
		if catFilter != "" {
			filtered := docs[:0]
			for _, d := range docs {
				if strings.EqualFold(inferDocCategoryFromPath(d.Name), catFilter) {
					filtered = append(filtered, d)
				}
			}
			docs = filtered
		}
		total := len(docs)
		if len(docs) > limit {
			docs = docs[:limit]
		}
		encoded, mErr := json.Marshal(map[string]any{
			"storage":      "agent_file_library",
			"root":         flRoot,
			"persistent":   mount.Persistent,
			"file_library": mount,
			"total":        total,
			"documents":    docs,
		})
		return string(encoded), mErr

	case "search":
		terms, tErr := NormalizeSearchTerms(req.Query)
		if tErr != nil || len(terms) == 0 {
			return "", errors.New("kb_read operation=search requires a valid query")
		}
		docs, lErr := listFileLibraryTextDocuments(flRoot)
		if lErr != nil {
			return "", lErr
		}
		matches := make([]fileLibraryDocSummary, 0)
		for _, entry := range docs {
			cat := inferDocCategoryFromPath(entry.Name)
			if catFilter != "" && !strings.EqualFold(cat, catFilter) {
				continue
			}
			absPath := filepath.Join(flRoot, filepath.FromSlash(entry.Name))
			text, rErr := readFileLibraryFile(boundSessionID, absPath)
			if rErr != nil {
				continue
			}
			title := extractDocTitle(entry.Name, text)
			score, ok := scoreFileLibraryDoc(terms, title, entry.Name, cat, text)
			if !ok {
				continue
			}
			matches = append(matches, fileLibraryDocSummary{
				ID:        entry.Name,
				Path:      entry.Name,
				Title:     title,
				Category:  cat,
				Summary:   extractDocSummary(text),
				Snippet:   RedactSecretText(buildDocSnippet(text, terms)),
				SizeBytes: entry.Size,
				UpdatedAt: entry.Modified,
				Score:     score,
			})
		}
		sort.SliceStable(matches, func(i, j int) bool {
			if matches[i].Score != matches[j].Score {
				return matches[i].Score > matches[j].Score
			}
			return matches[i].Path < matches[j].Path
		})
		total := len(matches)
		if len(matches) > limit {
			matches = matches[:limit]
		}
		encoded, mErr := json.Marshal(map[string]any{
			"storage":      "agent_file_library",
			"root":         flRoot,
			"persistent":   mount.Persistent,
			"file_library": mount,
			"total":        total,
			"documents":    matches,
		})
		return string(encoded), mErr
	default:
		return "", fmt.Errorf("unsupported kb_read operation %q", req.Operation)
	}
}
