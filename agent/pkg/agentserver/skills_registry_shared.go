package agentserver

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

const (
	SkillSyncTool           = "doops_skill_sync"
	MaxSkillMarkdownBytes   = 512 * 1024
	maxSkillFileBytes       = 256 * 1024
	MaxSkillTotalBytes      = 1024 * 1024
	maxSkillAttachmentFiles = 16
)

var (
	SkillSlugPattern        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	skillPathSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

type PlatformSkillFile struct {
	Path    string `json:"path" bson:"path"`
	Content string `json:"content" bson:"content"`
}

func ParseSkillFrontmatter(md string) (name, desc string) {
	trimmed := strings.TrimSpace(md)
	if !strings.HasPrefix(trimmed, "---") {
		return "", ""
	}
	rest := strings.TrimPrefix(trimmed, "---")
	rest = strings.TrimPrefix(rest, "\r\n")
	rest = strings.TrimPrefix(rest, "\n")
	idx := strings.Index(rest, "\n---")
	if idx < 0 {
		return "", ""
	}
	header := rest[:idx]
	for _, line := range strings.Split(header, "\n") {
		line = strings.TrimSpace(line)
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if k == "name" && name == "" {
			name = v
		} else if k == "description" && desc == "" {
			desc = v
		}
	}
	return name, desc
}

func ValidateSkillRelPath(raw string) (string, error) {
	if strings.ContainsAny(raw, "\r\n\x00") {
		return "", fmt.Errorf("invalid_skill_file_path")
	}
	cleaned := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	if cleaned == "" || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("invalid_skill_file_path")
	}
	norm := path.Clean(cleaned)
	if norm == "." || norm == ".." || strings.HasPrefix(norm, "../") || strings.Contains(norm, "/../") || strings.EqualFold(norm, "SKILL.md") {
		return "", fmt.Errorf("invalid_skill_file_path")
	}
	if len(norm) > 180 {
		return "", fmt.Errorf("invalid_skill_file_path")
	}
	for _, seg := range strings.Split(norm, "/") {
		if !skillPathSegmentPattern.MatchString(seg) {
			return "", fmt.Errorf("invalid_skill_file_path")
		}
	}
	return norm, nil
}

func SanitizeSkillFiles(files []PlatformSkillFile) ([]PlatformSkillFile, int, error) {
	if len(files) > maxSkillAttachmentFiles {
		return nil, 0, fmt.Errorf("too_many_skill_files")
	}
	seen := make(map[string]bool, len(files))
	out := make([]PlatformSkillFile, 0, len(files))
	totalBytes := 0
	for _, f := range files {
		p, err := ValidateSkillRelPath(f.Path)
		if err != nil {
			return nil, 0, err
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		if len(f.Content) > maxSkillFileBytes {
			return nil, 0, fmt.Errorf("skill_file_too_large")
		}
		totalBytes += len(f.Content)
		out = append(out, PlatformSkillFile{Path: p, Content: f.Content})
	}
	return out, totalBytes, nil
}
