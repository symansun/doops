package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/user/doops/agent/api"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	kbMongoKind         = "knowledge_document"
	kbStatusActive      = "active"
	kbStatusTrashed     = "trashed"
	kbScopeGlobal       = "global"
	kbScopeCluster      = "cluster"
	kbScopeTarget       = "target"
	gatewayKBReadMethod = "gateway/kb/read"

	kbMaxTags              = 16
	kbMaxTagBytes          = 48
	kbMaxTitleBytes        = 180
	kbMaxSummaryBytes      = 240
	kbMaxSnippetBytes      = 300
	kbDefaultListLimit     = 100
	kbMaxListLimit         = 500
	kbMCPDefaultLimit      = 20
	kbMCPMaxLimit          = 50
	kbMonitorMaxRecallDocs = 3
	kbMonitorMaxBytes      = 2400
)

var kbAllowedCategories = map[string]bool{
	"runbook":      true,
	"postmortem":   true,
	"architecture": true,
	"baseline":     true,
	"general":      true,
}

type kbControlPlaneError struct {
	Status          int
	Code            string
	Message         string
	CurrentRevision int64
}

func (e *kbControlPlaneError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

func kbErr(status int, code, message string) error {
	return &kbControlPlaneError{Status: status, Code: code, Message: message}
}

type mongoKnowledgeDocumentRecord struct {
	ID              string   `bson:"id" json:"id"`
	Scope           string   `bson:"scope" json:"scope"`
	Cluster         string   `bson:"cluster,omitempty" json:"cluster,omitempty"`
	Instance        string   `bson:"instance,omitempty" json:"instance,omitempty"`
	Path            string   `bson:"path" json:"path"`
	PathLower       string   `bson:"path_lower" json:"-"`
	Title           string   `bson:"title" json:"title"`
	Category        string   `bson:"category" json:"category"`
	Tags            []string `bson:"tags" json:"tags"`
	Content         string   `bson:"content,omitempty" json:"content,omitempty"`
	Summary         string   `bson:"summary" json:"summary"`
	SizeBytes       int64    `bson:"size_bytes" json:"size_bytes"`
	Status          string   `bson:"status" json:"status"`
	Revision        int64    `bson:"revision" json:"revision"`
	CreatedBy       string   `bson:"created_by" json:"created_by"`
	CreatedByName   string   `bson:"created_by_name,omitempty" json:"created_by_name,omitempty"`
	UpdatedBy       string   `bson:"updated_by" json:"updated_by"`
	UpdatedByName   string   `bson:"updated_by_name,omitempty" json:"updated_by_name,omitempty"`
	CreatedAt       string   `bson:"created_at" json:"created_at"`
	UpdatedAt       string   `bson:"updated_at" json:"updated_at"`
	TrashedAt       string   `bson:"trashed_at,omitempty" json:"trashed_at,omitempty"`
	TrashedBy       string   `bson:"trashed_by,omitempty" json:"trashed_by,omitempty"`
	SourceSessionID string   `bson:"source_session_id,omitempty" json:"source_session_id,omitempty"`
	Snippet         string   `bson:"-" json:"snippet,omitempty"`
	Score           int      `bson:"-" json:"score,omitempty"`
}

type mongoKnowledgeDocumentEnvelope struct {
	ID        string                       `bson:"_id,omitempty"`
	Kind      string                       `bson:"kind"`
	Status    string                       `bson:"status"`
	UpdatedAt string                       `bson:"updated_at"`
	Target    mongoResourceCatalogTarget   `bson:"target"`
	KB        mongoKnowledgeDocumentRecord `bson:"kb"`
}

type kbUsageSummary struct {
	Documents   int   `json:"documents"`
	Trashed     int   `json:"trashed"`
	Bytes       int64 `json:"bytes"`
	MaxDocument int64 `json:"max_document"`
}

type kbListResponse struct {
	Storage        string                         `json:"storage"`
	Persistent     bool                           `json:"persistent"`
	CanWriteGlobal bool                           `json:"can_write_global"`
	Total          int                            `json:"total"`
	Usage          kbUsageSummary                 `json:"usage"`
	Documents      []mongoKnowledgeDocumentRecord `json:"documents"`
}

type kbListFilter struct {
	Scope    string
	Cluster  string
	Instance string
	Category string
	Tag      string
	Query    string
	Status   string
	Limit    int
}

type kbCreateRequest struct {
	Scope           string   `json:"scope"`
	Cluster         string   `json:"cluster,omitempty"`
	Instance        string   `json:"instance,omitempty"`
	Path            string   `json:"path"`
	Name            string   `json:"name,omitempty"`
	Title           string   `json:"title,omitempty"`
	Category        string   `json:"category,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	Content         string   `json:"content"`
	SourceSessionID string   `json:"source_session_id,omitempty"`
	Upsert          bool     `json:"upsert,omitempty"`
}

type kbUpdateRequest struct {
	Path             *string   `json:"path,omitempty"`
	Title            *string   `json:"title,omitempty"`
	Category         *string   `json:"category,omitempty"`
	Tags             *[]string `json:"tags,omitempty"`
	Content          *string   `json:"content,omitempty"`
	ExpectedRevision int64     `json:"expected_revision,omitempty"`
}

type kbRestoreRequest struct {
	Path string `json:"path,omitempty"`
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

type localKBReadBrokerRequest struct {
	SessionID string `json:"session_id"`
	kbReadMCPRequest
}

type gatewayReverseKBReadParams struct {
	SearchToken string `json:"search_token"`
	kbReadMCPRequest
}

func kbDocMongoID(id string) string {
	return kbMongoKind + ":" + strings.TrimSpace(id)
}

func normalizeKBScopeIdentifier(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 128 {
		return ""
	}
	if strings.ContainsAny(s, `/\`) {
		return ""
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return ""
		}
	}
	return s
}

// normalizeControlPlaneKBPath accepts safe flat ("runbook.md") or 2-segment
// categorized Markdown paths ("postmortems/2026-12-23-redis-oom.md").
func normalizeControlPlaneKBPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", kbErr(http.StatusBadRequest, "kb_path_required", "文档路径不能为空")
	}
	if len(trimmed) > 240 {
		return "", kbErr(http.StatusBadRequest, "kb_path_too_long", "文档路径过长（最多 240 字节）")
	}
	if strings.Contains(trimmed, "\\") || strings.Contains(trimmed, "\x00") {
		return "", kbErr(http.StatusBadRequest, "kb_path_invalid", "文档路径包含非法字符")
	}
	if strings.HasPrefix(trimmed, "/") || strings.HasSuffix(trimmed, "/") {
		return "", kbErr(http.StatusBadRequest, "kb_path_invalid", "文档路径不能以 / 开头或结尾")
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", kbErr(http.StatusBadRequest, "kb_path_invalid", "文档路径包含控制字符")
		}
	}
	segments := strings.Split(trimmed, "/")
	if len(segments) > 2 {
		return "", kbErr(http.StatusBadRequest, "kb_path_depth_exceeded", "文档路径最多支持一层目录（例如 postmortems/2026-12-23.md）")
	}
	for i, seg := range segments {
		if seg == "" || seg == "." || seg == ".." || seg != strings.TrimSpace(seg) || strings.HasPrefix(seg, ".") {
			return "", kbErr(http.StatusBadRequest, "kb_path_invalid", fmt.Sprintf("文档路径分段不合法: %q", seg))
		}
		if i == 0 && len(segments) == 2 && len(seg) > 64 {
			return "", kbErr(http.StatusBadRequest, "kb_path_invalid", "目录名过长（最多 64 字节）")
		}
	}
	fileName := segments[len(segments)-1]
	ext := path.Ext(fileName)
	if !strings.EqualFold(ext, ".md") {
		return "", kbErr(http.StatusBadRequest, "kb_path_must_be_markdown", "文档路径必须以 .md 结尾")
	}
	stem := strings.TrimSuffix(fileName, ext)
	if stem == "" || stem == "." || stem == ".." || stem != strings.TrimSpace(stem) {
		return "", kbErr(http.StatusBadRequest, "kb_path_invalid", "文档文件名不能为空")
	}
	return strings.Join(segments, "/"), nil
}

func inferKBCategoryFromPath(docPath string) string {
	lower := strings.ToLower(strings.TrimSpace(docPath))
	switch {
	case strings.HasPrefix(lower, "postmortems/") || strings.HasPrefix(lower, "postmortem/") || strings.Contains(lower, "复盘"):
		return "postmortem"
	case strings.HasPrefix(lower, "runbooks/") || strings.HasPrefix(lower, "runbook/") || strings.Contains(lower, "手册") || strings.Contains(lower, "预案"):
		return "runbook"
	case strings.HasPrefix(lower, "baselines/") || strings.HasPrefix(lower, "baseline/") || strings.Contains(lower, "基线") || strings.Contains(lower, "白名单"):
		return "baseline"
	case strings.HasPrefix(lower, "architecture/") || strings.HasPrefix(lower, "arch/") || strings.Contains(lower, "架构") || strings.Contains(lower, "拓扑"):
		return "architecture"
	default:
		return "general"
	}
}

func normalizeKBCategory(raw, docPath string) (string, error) {
	c := strings.ToLower(strings.TrimSpace(raw))
	if c == "" {
		return inferKBCategoryFromPath(docPath), nil
	}
	if !kbAllowedCategories[c] {
		return "", kbErr(http.StatusBadRequest, "kb_category_invalid", "文档分类仅支持 runbook、postmortem、architecture、baseline、general")
	}
	return c, nil
}

func normalizeKBTags(raw []string) []string {
	if len(raw) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		tag := strings.TrimSpace(item)
		if tag == "" {
			continue
		}
		var clean strings.Builder
		for _, r := range tag {
			if r >= 0x20 && r != 0x7f {
				clean.WriteRune(r)
			}
		}
		tag = strings.TrimSpace(clean.String())
		if tag == "" {
			continue
		}
		if len(tag) > kbMaxTagBytes {
			tag = truncateUTF8Head(tag, kbMaxTagBytes)
		}
		key := strings.ToLower(tag)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, tag)
		if len(out) >= kbMaxTags {
			break
		}
	}
	return out
}

func extractKBTitle(explicit, docPath, content string) string {
	title := strings.TrimSpace(explicit)
	if title != "" {
		title = strings.Join(strings.Fields(title), " ")
		return truncateUTF8Head(title, kbMaxTitleBytes)
	}
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			if heading != "" {
				return truncateUTF8Head(heading, kbMaxTitleBytes)
			}
		}
	}
	base := path.Base(docPath)
	stem := strings.TrimSuffix(base, path.Ext(base))
	if stem == "" {
		stem = docPath
	}
	return truncateUTF8Head(stem, kbMaxTitleBytes)
}

func extractKBDocumentSummary(content string) string {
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
	return truncateUTF8Head(strings.Join(parts, " "), kbMaxSummaryBytes)
}

func normalizeKBScope(rawScope, rawCluster, rawInstance string) (scope, cluster, instance string, err error) {
	scope = strings.ToLower(strings.TrimSpace(rawScope))
	cluster = strings.TrimSpace(rawCluster)
	instance = strings.TrimSpace(rawInstance)
	if scope == "" {
		switch {
		case cluster != "" && instance != "":
			scope = kbScopeTarget
		case cluster != "":
			scope = kbScopeCluster
		default:
			scope = kbScopeGlobal
		}
	}
	switch scope {
	case kbScopeGlobal:
		return kbScopeGlobal, "", "", nil
	case kbScopeCluster:
		c := normalizeKBScopeIdentifier(cluster)
		if c == "" {
			return "", "", "", kbErr(http.StatusBadRequest, "kb_cluster_required", "集群作用域文档必须提供合法的 cluster")
		}
		return kbScopeCluster, c, "", nil
	case kbScopeTarget:
		c := normalizeKBScopeIdentifier(cluster)
		inst := normalizeKBScopeIdentifier(instance)
		if c == "" || inst == "" {
			return "", "", "", kbErr(http.StatusBadRequest, "kb_target_required", "目标作用域文档必须提供合法的 cluster 与 instance")
		}
		return kbScopeTarget, c, inst, nil
	default:
		return "", "", "", kbErr(http.StatusBadRequest, "kb_scope_invalid", "文档作用域仅支持 global、cluster、target")
	}
}

func kbActorHasClusterGrant(ctx context.Context, s *MongoGatewayStore, userID, cluster string) (bool, error) {
	userID = strings.TrimSpace(userID)
	cluster = strings.TrimSpace(cluster)
	if userID == "" || cluster == "" {
		return false, nil
	}
	count, err := s.Collection("targets").CountDocuments(
		ctx,
		bson.D{
			{Key: "kind", Value: "grant"},
			{Key: "grant.user_id", Value: userID},
			{Key: "grant.cluster", Value: bson.D{{Key: "$in", Value: bson.A{"*", cluster}}}},
		},
		options.Count().SetLimit(1),
	)
	return count > 0, err
}

func kbActorCanReadDoc(ctx context.Context, s *MongoGatewayStore, active, isAdmin bool, userID string, rec mongoKnowledgeDocumentRecord) (bool, error) {
	if !active {
		return false, nil
	}
	if isAdmin {
		return true, nil
	}
	switch rec.Scope {
	case kbScopeGlobal:
		return true, nil
	case kbScopeCluster:
		return kbActorHasClusterGrant(ctx, s, userID, rec.Cluster)
	case kbScopeTarget:
		return s.userHasGrantInContext(ctx, userID, rec.Cluster, rec.Instance)
	default:
		return false, nil
	}
}

func kbActorCanWriteScope(ctx context.Context, s *MongoGatewayStore, active, isAdmin bool, userID, scope, cluster, instance string) (bool, error) {
	if !active {
		return false, nil
	}
	if isAdmin {
		return true, nil
	}
	switch scope {
	case kbScopeGlobal:
		return false, nil
	case kbScopeCluster:
		return kbActorHasClusterGrant(ctx, s, userID, cluster)
	case kbScopeTarget:
		return s.userHasGrantInContext(ctx, userID, cluster, instance)
	default:
		return false, nil
	}
}

func scoreKBDocument(terms []string, rec mongoKnowledgeDocumentRecord) (int, bool) {
	return scoreKBDocumentWithMode(terms, "and", rec)
}

func scoreKBDocumentWithMode(terms []string, mode string, rec mongoKnowledgeDocumentRecord) (int, bool) {
	if len(terms) == 0 {
		return 10, true
	}
	orMode := strings.EqualFold(strings.TrimSpace(mode), "or")
	lowTitle := strings.ToLower(rec.Title)
	lowPath := strings.ToLower(rec.Path)
	lowTags := strings.ToLower(strings.Join(rec.Tags, " "))
	lowCat := strings.ToLower(rec.Category)
	lowContent := strings.ToLower(rec.Content)
	score := 0
	matchedTerms := 0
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
		if strings.Contains(lowTags, term) || strings.Contains(lowCat, term) {
			score += 60
			matched = true
		}
		if strings.Contains(lowContent, term) {
			score += 30
			matched = true
		}
		if !matched {
			if !orMode {
				return 0, false
			}
			continue
		}
		matchedTerms++
	}
	if matchedTerms == 0 {
		return 0, false
	}
	if orMode {
		score += matchedTerms * 120
	}
	return score, true
}

func buildKBSnippet(content string, terms []string) string {
	if len(terms) == 0 {
		return extractKBDocumentSummary(content)
	}
	lines := strings.Split(content, "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		low := strings.ToLower(trimmed)
		for _, term := range terms {
			if strings.Contains(low, term) {
				return truncateUTF8Head(trimmed, kbMaxSnippetBytes)
			}
		}
	}
	return extractKBDocumentSummary(content)
}

func kbListDocumentsMongo(ctx context.Context, s *MongoGatewayStore, auth TokenAuth, filter kbListFilter) (kbListResponse, error) {
	if s == nil || s.database == nil {
		return kbListResponse{}, kbErr(http.StatusServiceUnavailable, "kb_store_unavailable", "控制面存储不可用")
	}
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return kbListResponse{}, err
	}
	if !active {
		return kbListResponse{}, kbErr(http.StatusForbidden, "kb_forbidden", "账号未启用或无权访问知识库")
	}
	terms, err := normalizeSearchTerms(filter.Query)
	if err != nil {
		return kbListResponse{}, kbErr(http.StatusBadRequest, "kb_query_invalid", "搜索关键词不合法")
	}
	statusFilter := strings.ToLower(strings.TrimSpace(filter.Status))
	if statusFilter == "" {
		statusFilter = kbStatusActive
	}
	if statusFilter != kbStatusActive && statusFilter != kbStatusTrashed && statusFilter != "all" {
		return kbListResponse{}, kbErr(http.StatusBadRequest, "kb_status_invalid", "状态过滤仅支持 active、trashed、all")
	}
	scopeFilter := strings.ToLower(strings.TrimSpace(filter.Scope))
	if scopeFilter != "" && scopeFilter != "all" && scopeFilter != kbScopeGlobal && scopeFilter != kbScopeCluster && scopeFilter != kbScopeTarget {
		return kbListResponse{}, kbErr(http.StatusBadRequest, "kb_scope_invalid", "作用域过滤仅支持 all、global、cluster、target")
	}
	catFilter := strings.ToLower(strings.TrimSpace(filter.Category))
	if catFilter != "" && !kbAllowedCategories[catFilter] {
		return kbListResponse{}, kbErr(http.StatusBadRequest, "kb_category_invalid", "文档分类过滤不合法")
	}
	tagFilter := strings.ToLower(strings.TrimSpace(filter.Tag))
	clusterFilter := strings.TrimSpace(filter.Cluster)
	instanceFilter := strings.TrimSpace(filter.Instance)
	limit := filter.Limit
	if limit <= 0 {
		limit = kbDefaultListLimit
	}
	if limit > kbMaxListLimit {
		limit = kbMaxListLimit
	}

	mongoFilter := bson.D{{Key: "kind", Value: kbMongoKind}}
	cursor, err := s.Collection("assets").Find(ctx, mongoFilter, options.Find().SetSort(bson.D{{Key: "updated_at", Value: -1}}))
	if err != nil {
		return kbListResponse{}, err
	}
	defer cursor.Close(ctx)

	usage := kbUsageSummary{MaxDocument: maxKnowledgeBaseDocumentBytes}
	matched := make([]mongoKnowledgeDocumentRecord, 0)
	orFallback := make([]mongoKnowledgeDocumentRecord, 0)
	for cursor.Next(ctx) {
		var env mongoKnowledgeDocumentEnvelope
		if err := cursor.Decode(&env); err != nil {
			return kbListResponse{}, err
		}
		rec := env.KB
		if rec.Tags == nil {
			rec.Tags = []string{}
		}
		readable, err := kbActorCanReadDoc(ctx, s, active, isAdmin, auth.UserID, rec)
		if err != nil {
			return kbListResponse{}, err
		}
		if !readable {
			continue
		}
		// Match target context visibility:
		// - If scopeFilter == "" or "all": when cluster/instance context is supplied,
		//   include global + that cluster + that target.
		// - If scopeFilter == "global": global only.
		// - If scopeFilter == "cluster": cluster scope (matching clusterFilter if set).
		// - If scopeFilter == "target": target scope (matching clusterFilter/instanceFilter if set).
		inContext := true
		switch scopeFilter {
		case kbScopeGlobal:
			inContext = rec.Scope == kbScopeGlobal
		case kbScopeCluster:
			inContext = rec.Scope == kbScopeCluster && (clusterFilter == "" || strings.EqualFold(rec.Cluster, clusterFilter))
		case kbScopeTarget:
			inContext = rec.Scope == kbScopeTarget &&
				(clusterFilter == "" || strings.EqualFold(rec.Cluster, clusterFilter)) &&
				(instanceFilter == "" || strings.EqualFold(rec.Instance, instanceFilter))
		default:
			if clusterFilter != "" {
				switch rec.Scope {
				case kbScopeGlobal:
					inContext = true
				case kbScopeCluster:
					inContext = strings.EqualFold(rec.Cluster, clusterFilter)
				case kbScopeTarget:
					inContext = strings.EqualFold(rec.Cluster, clusterFilter) &&
						(instanceFilter == "" || strings.EqualFold(rec.Instance, instanceFilter))
				default:
					inContext = false
				}
			}
		}
		if !inContext {
			continue
		}
		if rec.Status == kbStatusTrashed {
			usage.Trashed++
		} else {
			usage.Documents++
			usage.Bytes += rec.SizeBytes
		}
		if statusFilter != "all" && rec.Status != statusFilter {
			continue
		}
		if catFilter != "" && !strings.EqualFold(rec.Category, catFilter) {
			continue
		}
		if tagFilter != "" {
			hasTag := false
			for _, t := range rec.Tags {
				if strings.EqualFold(t, tagFilter) {
					hasTag = true
					break
				}
			}
			if !hasTag {
				continue
			}
		}
		score, ok := scoreKBDocument(terms, rec)
		if ok {
			if len(terms) > 0 {
				rec.Score = score
				rec.Snippet = buildKBSnippet(rec.Content, terms)
			}
			rec.Content = ""
			matched = append(matched, rec)
			continue
		}
		if len(terms) > 1 {
			if orScore, orOK := scoreKBDocumentWithMode(terms, "or", rec); orOK {
				rec.Score = orScore
				rec.Snippet = buildKBSnippet(rec.Content, terms)
				rec.Content = ""
				orFallback = append(orFallback, rec)
			}
		}
	}
	if err := cursor.Err(); err != nil {
		return kbListResponse{}, err
	}
	if len(matched) == 0 && len(orFallback) > 0 {
		matched = orFallback
	}

	sort.SliceStable(matched, func(i, j int) bool {
		if len(terms) > 0 && matched[i].Score != matched[j].Score {
			return matched[i].Score > matched[j].Score
		}
		if matched[i].UpdatedAt != matched[j].UpdatedAt {
			return matched[i].UpdatedAt > matched[j].UpdatedAt
		}
		return matched[i].Path < matched[j].Path
	})
	total := len(matched)
	if len(matched) > limit {
		matched = matched[:limit]
	}
	return kbListResponse{
		Storage:        "control_plane_mongodb",
		Persistent:     true,
		CanWriteGlobal: isAdmin,
		Total:          total,
		Usage:          usage,
		Documents:      matched,
	}, nil
}

func kbGetDocumentMongo(ctx context.Context, s *MongoGatewayStore, auth TokenAuth, id string) (mongoKnowledgeDocumentRecord, error) {
	if s == nil || s.database == nil {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusServiceUnavailable, "kb_store_unavailable", "控制面存储不可用")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusBadRequest, "kb_id_required", "缺少文档 ID")
	}
	active, isAdmin, _, err := s.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return mongoKnowledgeDocumentRecord{}, err
	}
	if !active {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusForbidden, "kb_forbidden", "账号未启用或无权访问知识库")
	}
	var env mongoKnowledgeDocumentEnvelope
	err = s.Collection("assets").FindOne(ctx, bson.D{
		{Key: "_id", Value: kbDocMongoID(id)},
		{Key: "kind", Value: kbMongoKind},
	}).Decode(&env)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusNotFound, "kb_not_found", "知识库文档不存在")
	}
	if err != nil {
		return mongoKnowledgeDocumentRecord{}, err
	}
	readable, err := kbActorCanReadDoc(ctx, s, active, isAdmin, auth.UserID, env.KB)
	if err != nil {
		return mongoKnowledgeDocumentRecord{}, err
	}
	if !readable {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusForbidden, "kb_forbidden", "无权查看该作用域的知识库文档")
	}
	if env.KB.Tags == nil {
		env.KB.Tags = []string{}
	}
	return env.KB, nil
}

func kbFindActiveConflict(ctx context.Context, s *MongoGatewayStore, scope, cluster, instance, pathLower, excludeID string) (*mongoKnowledgeDocumentEnvelope, error) {
	filter := bson.D{
		{Key: "kind", Value: kbMongoKind},
		{Key: "status", Value: kbStatusActive},
		{Key: "kb.scope", Value: scope},
		{Key: "kb.cluster", Value: cluster},
		{Key: "kb.instance", Value: instance},
		{Key: "kb.path_lower", Value: pathLower},
	}
	if excludeID != "" {
		filter = append(filter, bson.E{Key: "kb.id", Value: bson.D{{Key: "$ne", Value: excludeID}}})
	}
	var existing mongoKnowledgeDocumentEnvelope
	err := s.Collection("assets").FindOne(ctx, filter).Decode(&existing)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &existing, nil
}

func kbCreateDocumentMongo(ctx context.Context, s *MongoGatewayStore, auth TokenAuth, req kbCreateRequest) (mongoKnowledgeDocumentRecord, bool, error) {
	if s == nil || s.database == nil {
		return mongoKnowledgeDocumentRecord{}, false, kbErr(http.StatusServiceUnavailable, "kb_store_unavailable", "控制面存储不可用")
	}
	rawPath := strings.TrimSpace(req.Path)
	if rawPath == "" {
		rawPath = strings.TrimSpace(req.Name)
	}
	docPath, err := normalizeControlPlaneKBPath(rawPath)
	if err != nil {
		return mongoKnowledgeDocumentRecord{}, false, err
	}
	scope, cluster, instance, err := normalizeKBScope(req.Scope, req.Cluster, req.Instance)
	if err != nil {
		return mongoKnowledgeDocumentRecord{}, false, err
	}
	if int64(len(req.Content)) > maxKnowledgeBaseDocumentBytes {
		return mongoKnowledgeDocumentRecord{}, false, kbErr(http.StatusRequestEntityTooLarge, "kb_document_too_large", fmt.Sprintf("文档内容超出上限（最大 %d 字节）", maxKnowledgeBaseDocumentBytes))
	}
	if !utf8.ValidString(req.Content) {
		return mongoKnowledgeDocumentRecord{}, false, kbErr(http.StatusBadRequest, "kb_content_invalid", "文档内容必须是合法的 UTF-8 文本")
	}
	category, err := normalizeKBCategory(req.Category, docPath)
	if err != nil {
		return mongoKnowledgeDocumentRecord{}, false, err
	}
	tags := normalizeKBTags(req.Tags)
	title := extractKBTitle(req.Title, docPath, req.Content)
	summary := extractKBDocumentSummary(req.Content)
	sourceSession := strings.TrimSpace(req.SourceSessionID)
	if len(sourceSession) > 128 {
		sourceSession = truncateUTF8Head(sourceSession, 128)
	}

	auditID, auditErr := s.StartAudit(AuditEvent{
		Action:         GatewayAction("kb:write"),
		Session:        "kb",
		Cluster:        cluster,
		Instance:       instance,
		CommandSummary: fmt.Sprintf("kb write scope=%s path=%s bytes=%d", scope, docPath, len(req.Content)),
	}.withAuth(auth))
	if auditErr != nil {
		return mongoKnowledgeDocumentRecord{}, false, kbErr(http.StatusServiceUnavailable, "audit_unavailable", "审计服务暂不可用，已拒绝写入")
	}

	var saved mongoKnowledgeDocumentRecord
	var created bool
	txErr := s.WithTransaction(ctx, func(txCtx context.Context) error {
		active, isAdmin, userName, e := s.resolveMongoInventoryActor(txCtx, auth)
		if e != nil {
			return e
		}
		allowed, e := kbActorCanWriteScope(txCtx, s, active, isAdmin, auth.UserID, scope, cluster, instance)
		if e != nil {
			return e
		}
		if !allowed {
			if scope == kbScopeGlobal {
				return kbErr(http.StatusForbidden, "kb_global_admin_required", "仅平台管理员可创建或修改全局知识库文档")
			}
			return kbErr(http.StatusForbidden, "kb_forbidden", "无权在该作用域下写入知识库文档")
		}
		pathLower := strings.ToLower(docPath)
		existing, e := kbFindActiveConflict(txCtx, s, scope, cluster, instance, pathLower, "")
		if e != nil {
			return e
		}
		nowText := formatTime(time.Now().UTC())
		if existing != nil {
			if !req.Upsert {
				return kbErr(http.StatusConflict, "kb_path_conflict", fmt.Sprintf("该作用域下已存在同名文档: %s", docPath))
			}
			rec := existing.KB
			rec.Path = docPath
			rec.PathLower = pathLower
			rec.Title = title
			rec.Category = category
			rec.Tags = tags
			rec.Content = req.Content
			rec.Summary = summary
			rec.SizeBytes = int64(len(req.Content))
			rec.Revision++
			rec.UpdatedBy = auth.UserID
			rec.UpdatedByName = userName
			rec.UpdatedAt = nowText
			if sourceSession != "" {
				rec.SourceSessionID = sourceSession
			}
			_, e = s.Collection("assets").UpdateOne(txCtx, bson.D{{Key: "_id", Value: existing.ID}}, bson.D{
				{Key: "$set", Value: bson.D{
					{Key: "status", Value: kbStatusActive},
					{Key: "updated_at", Value: nowText},
					{Key: "kb", Value: rec},
				}},
			})
			if e != nil {
				return e
			}
			saved = rec
			created = false
			return nil
		}

		docID := "kb_" + randomHex(12)
		rec := mongoKnowledgeDocumentRecord{
			ID:              docID,
			Scope:           scope,
			Cluster:         cluster,
			Instance:        instance,
			Path:            docPath,
			PathLower:       pathLower,
			Title:           title,
			Category:        category,
			Tags:            tags,
			Content:         req.Content,
			Summary:         summary,
			SizeBytes:       int64(len(req.Content)),
			Status:          kbStatusActive,
			Revision:        1,
			CreatedBy:       auth.UserID,
			CreatedByName:   userName,
			UpdatedBy:       auth.UserID,
			UpdatedByName:   userName,
			CreatedAt:       nowText,
			UpdatedAt:       nowText,
			SourceSessionID: sourceSession,
		}
		env := mongoKnowledgeDocumentEnvelope{
			ID:        kbDocMongoID(docID),
			Kind:      kbMongoKind,
			Status:    kbStatusActive,
			UpdatedAt: nowText,
			Target:    mongoResourceCatalogTarget{Cluster: cluster, Instance: instance},
			KB:        rec,
		}
		if _, e = s.Collection("assets").InsertOne(txCtx, env); e != nil {
			return e
		}
		saved = rec
		created = true
		return nil
	})
	if txErr != nil {
		_ = s.FinishAudit(auditID, AuditFinish{Status: "error", Error: txErr.Error(), Cluster: cluster, Instance: instance})
		return mongoKnowledgeDocumentRecord{}, false, txErr
	}
	_ = s.FinishAudit(auditID, AuditFinish{
		Status:         "ok",
		Cluster:        cluster,
		Instance:       instance,
		CommandSummary: fmt.Sprintf("kb write id=%s scope=%s path=%s rev=%d bytes=%d", saved.ID, saved.Scope, saved.Path, saved.Revision, saved.SizeBytes),
	})
	return saved, created, nil
}

func kbUpdateDocumentMongo(ctx context.Context, s *MongoGatewayStore, auth TokenAuth, id string, req kbUpdateRequest) (mongoKnowledgeDocumentRecord, error) {
	if s == nil || s.database == nil {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusServiceUnavailable, "kb_store_unavailable", "控制面存储不可用")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusBadRequest, "kb_id_required", "缺少文档 ID")
	}
	if req.Content != nil {
		if int64(len(*req.Content)) > maxKnowledgeBaseDocumentBytes {
			return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusRequestEntityTooLarge, "kb_document_too_large", fmt.Sprintf("文档内容超出上限（最大 %d 字节）", maxKnowledgeBaseDocumentBytes))
		}
		if !utf8.ValidString(*req.Content) {
			return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusBadRequest, "kb_content_invalid", "文档内容必须是合法的 UTF-8 文本")
		}
	}

	auditID, auditErr := s.StartAudit(AuditEvent{
		Action:         GatewayAction("kb:update"),
		Session:        "kb",
		CommandSummary: fmt.Sprintf("kb update id=%s", id),
	}.withAuth(auth))
	if auditErr != nil {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusServiceUnavailable, "audit_unavailable", "审计服务暂不可用，已拒绝更新")
	}

	var updated mongoKnowledgeDocumentRecord
	txErr := s.WithTransaction(ctx, func(txCtx context.Context) error {
		active, isAdmin, userName, e := s.resolveMongoInventoryActor(txCtx, auth)
		if e != nil {
			return e
		}
		var env mongoKnowledgeDocumentEnvelope
		e = s.Collection("assets").FindOne(txCtx, bson.D{
			{Key: "_id", Value: kbDocMongoID(id)},
			{Key: "kind", Value: kbMongoKind},
		}).Decode(&env)
		if errors.Is(e, mongo.ErrNoDocuments) {
			return kbErr(http.StatusNotFound, "kb_not_found", "知识库文档不存在")
		}
		if e != nil {
			return e
		}
		rec := env.KB
		allowed, e := kbActorCanWriteScope(txCtx, s, active, isAdmin, auth.UserID, rec.Scope, rec.Cluster, rec.Instance)
		if e != nil {
			return e
		}
		if !allowed {
			if rec.Scope == kbScopeGlobal {
				return kbErr(http.StatusForbidden, "kb_global_admin_required", "仅平台管理员可修改全局知识库文档")
			}
			return kbErr(http.StatusForbidden, "kb_forbidden", "无权修改该作用域的知识库文档")
		}
		if rec.Status == kbStatusTrashed {
			return kbErr(http.StatusConflict, "kb_document_trashed", "文档位于回收站，请先恢复后再编辑")
		}
		if req.ExpectedRevision > 0 && rec.Revision != req.ExpectedRevision {
			return &kbControlPlaneError{
				Status:          http.StatusConflict,
				Code:            "kb_revision_conflict",
				Message:         fmt.Sprintf("文档已被其他人更新（当前版本 v%d，提交基线 v%d），请刷新后再保存", rec.Revision, req.ExpectedRevision),
				CurrentRevision: rec.Revision,
			}
		}
		if req.Path != nil {
			newPath, pErr := normalizeControlPlaneKBPath(*req.Path)
			if pErr != nil {
				return pErr
			}
			newLower := strings.ToLower(newPath)
			if newLower != rec.PathLower {
				conflict, cErr := kbFindActiveConflict(txCtx, s, rec.Scope, rec.Cluster, rec.Instance, newLower, rec.ID)
				if cErr != nil {
					return cErr
				}
				if conflict != nil {
					return kbErr(http.StatusConflict, "kb_path_conflict", fmt.Sprintf("该作用域下已存在同名文档: %s", newPath))
				}
			}
			rec.Path = newPath
			rec.PathLower = newLower
		}
		if req.Content != nil {
			rec.Content = *req.Content
			rec.SizeBytes = int64(len(rec.Content))
			rec.Summary = extractKBDocumentSummary(rec.Content)
		}
		if req.Category != nil {
			cat, cErr := normalizeKBCategory(*req.Category, rec.Path)
			if cErr != nil {
				return cErr
			}
			rec.Category = cat
		}
		if req.Tags != nil {
			rec.Tags = normalizeKBTags(*req.Tags)
		}
		if req.Title != nil {
			rec.Title = extractKBTitle(*req.Title, rec.Path, rec.Content)
		} else if strings.TrimSpace(rec.Title) == "" {
			rec.Title = extractKBTitle("", rec.Path, rec.Content)
		}
		nowText := formatTime(time.Now().UTC())
		rec.Revision++
		rec.UpdatedBy = auth.UserID
		rec.UpdatedByName = userName
		rec.UpdatedAt = nowText
		if rec.Tags == nil {
			rec.Tags = []string{}
		}
		_, e = s.Collection("assets").UpdateOne(txCtx, bson.D{{Key: "_id", Value: env.ID}}, bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "updated_at", Value: nowText},
				{Key: "kb", Value: rec},
			}},
		})
		if e != nil {
			return e
		}
		updated = rec
		return nil
	})
	if txErr != nil {
		_ = s.FinishAudit(auditID, AuditFinish{Status: "error", Error: txErr.Error()})
		return mongoKnowledgeDocumentRecord{}, txErr
	}
	_ = s.FinishAudit(auditID, AuditFinish{
		Status:         "ok",
		Cluster:        updated.Cluster,
		Instance:       updated.Instance,
		CommandSummary: fmt.Sprintf("kb update id=%s scope=%s path=%s rev=%d bytes=%d", updated.ID, updated.Scope, updated.Path, updated.Revision, updated.SizeBytes),
	})
	return updated, nil
}

func kbDeleteDocumentMongo(ctx context.Context, s *MongoGatewayStore, auth TokenAuth, id string, permanent bool) (mongoKnowledgeDocumentRecord, error) {
	if s == nil || s.database == nil {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusServiceUnavailable, "kb_store_unavailable", "控制面存储不可用")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusBadRequest, "kb_id_required", "缺少文档 ID")
	}
	action := GatewayAction("kb:delete")
	if permanent {
		action = GatewayAction("kb:purge")
	}
	auditID, auditErr := s.StartAudit(AuditEvent{
		Action:         action,
		Session:        "kb",
		CommandSummary: fmt.Sprintf("kb delete id=%s permanent=%v", id, permanent),
	}.withAuth(auth))
	if auditErr != nil {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusServiceUnavailable, "audit_unavailable", "审计服务暂不可用，已拒绝删除")
	}

	var result mongoKnowledgeDocumentRecord
	txErr := s.WithTransaction(ctx, func(txCtx context.Context) error {
		active, isAdmin, userName, e := s.resolveMongoInventoryActor(txCtx, auth)
		if e != nil {
			return e
		}
		var env mongoKnowledgeDocumentEnvelope
		e = s.Collection("assets").FindOne(txCtx, bson.D{
			{Key: "_id", Value: kbDocMongoID(id)},
			{Key: "kind", Value: kbMongoKind},
		}).Decode(&env)
		if errors.Is(e, mongo.ErrNoDocuments) {
			return kbErr(http.StatusNotFound, "kb_not_found", "知识库文档不存在")
		}
		if e != nil {
			return e
		}
		rec := env.KB
		allowed, e := kbActorCanWriteScope(txCtx, s, active, isAdmin, auth.UserID, rec.Scope, rec.Cluster, rec.Instance)
		if e != nil {
			return e
		}
		if !allowed {
			if rec.Scope == kbScopeGlobal {
				return kbErr(http.StatusForbidden, "kb_global_admin_required", "仅平台管理员可删除全局知识库文档")
			}
			return kbErr(http.StatusForbidden, "kb_forbidden", "无权删除该作用域的知识库文档")
		}
		if permanent {
			if _, e = s.Collection("assets").DeleteOne(txCtx, bson.D{{Key: "_id", Value: env.ID}}); e != nil {
				return e
			}
			rec.Content = ""
			result = rec
			return nil
		}
		nowText := formatTime(time.Now().UTC())
		rec.Status = kbStatusTrashed
		rec.TrashedAt = nowText
		rec.TrashedBy = auth.UserID
		rec.UpdatedAt = nowText
		rec.UpdatedBy = auth.UserID
		rec.UpdatedByName = userName
		rec.Revision++
		_, e = s.Collection("assets").UpdateOne(txCtx, bson.D{{Key: "_id", Value: env.ID}}, bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "status", Value: kbStatusTrashed},
				{Key: "updated_at", Value: nowText},
				{Key: "kb", Value: rec},
			}},
		})
		if e != nil {
			return e
		}
		rec.Content = ""
		result = rec
		return nil
	})
	if txErr != nil {
		_ = s.FinishAudit(auditID, AuditFinish{Status: "error", Error: txErr.Error()})
		return mongoKnowledgeDocumentRecord{}, txErr
	}
	_ = s.FinishAudit(auditID, AuditFinish{
		Status:         "ok",
		Cluster:        result.Cluster,
		Instance:       result.Instance,
		CommandSummary: fmt.Sprintf("kb delete id=%s scope=%s path=%s permanent=%v", result.ID, result.Scope, result.Path, permanent),
	})
	return result, nil
}

func kbRestoreDocumentMongo(ctx context.Context, s *MongoGatewayStore, auth TokenAuth, id string, req kbRestoreRequest) (mongoKnowledgeDocumentRecord, error) {
	if s == nil || s.database == nil {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusServiceUnavailable, "kb_store_unavailable", "控制面存储不可用")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusBadRequest, "kb_id_required", "缺少文档 ID")
	}
	auditID, auditErr := s.StartAudit(AuditEvent{
		Action:         GatewayAction("kb:restore"),
		Session:        "kb",
		CommandSummary: fmt.Sprintf("kb restore id=%s", id),
	}.withAuth(auth))
	if auditErr != nil {
		return mongoKnowledgeDocumentRecord{}, kbErr(http.StatusServiceUnavailable, "audit_unavailable", "审计服务暂不可用，已拒绝恢复")
	}

	var restored mongoKnowledgeDocumentRecord
	txErr := s.WithTransaction(ctx, func(txCtx context.Context) error {
		active, isAdmin, userName, e := s.resolveMongoInventoryActor(txCtx, auth)
		if e != nil {
			return e
		}
		var env mongoKnowledgeDocumentEnvelope
		e = s.Collection("assets").FindOne(txCtx, bson.D{
			{Key: "_id", Value: kbDocMongoID(id)},
			{Key: "kind", Value: kbMongoKind},
		}).Decode(&env)
		if errors.Is(e, mongo.ErrNoDocuments) {
			return kbErr(http.StatusNotFound, "kb_not_found", "知识库文档不存在")
		}
		if e != nil {
			return e
		}
		rec := env.KB
		allowed, e := kbActorCanWriteScope(txCtx, s, active, isAdmin, auth.UserID, rec.Scope, rec.Cluster, rec.Instance)
		if e != nil {
			return e
		}
		if !allowed {
			if rec.Scope == kbScopeGlobal {
				return kbErr(http.StatusForbidden, "kb_global_admin_required", "仅平台管理员可恢复全局知识库文档")
			}
			return kbErr(http.StatusForbidden, "kb_forbidden", "无权恢复该作用域的知识库文档")
		}
		if strings.TrimSpace(req.Path) != "" {
			newPath, pErr := normalizeControlPlaneKBPath(req.Path)
			if pErr != nil {
				return pErr
			}
			rec.Path = newPath
			rec.PathLower = strings.ToLower(newPath)
		}
		conflict, cErr := kbFindActiveConflict(txCtx, s, rec.Scope, rec.Cluster, rec.Instance, rec.PathLower, rec.ID)
		if cErr != nil {
			return cErr
		}
		if conflict != nil {
			return kbErr(http.StatusConflict, "kb_path_conflict", fmt.Sprintf("原路径 %s 已被新建文档占用，请指定新路径或先重命名现有文档", rec.Path))
		}
		nowText := formatTime(time.Now().UTC())
		rec.Status = kbStatusActive
		rec.TrashedAt = ""
		rec.TrashedBy = ""
		rec.UpdatedAt = nowText
		rec.UpdatedBy = auth.UserID
		rec.UpdatedByName = userName
		rec.Revision++
		_, e = s.Collection("assets").UpdateOne(txCtx, bson.D{{Key: "_id", Value: env.ID}}, bson.D{
			{Key: "$set", Value: bson.D{
				{Key: "status", Value: kbStatusActive},
				{Key: "updated_at", Value: nowText},
				{Key: "kb", Value: rec},
			}},
		})
		if e != nil {
			return e
		}
		restored = rec
		return nil
	})
	if txErr != nil {
		_ = s.FinishAudit(auditID, AuditFinish{Status: "error", Error: txErr.Error()})
		return mongoKnowledgeDocumentRecord{}, txErr
	}
	_ = s.FinishAudit(auditID, AuditFinish{
		Status:         "ok",
		Cluster:        restored.Cluster,
		Instance:       restored.Instance,
		CommandSummary: fmt.Sprintf("kb restore id=%s scope=%s path=%s rev=%d", restored.ID, restored.Scope, restored.Path, restored.Revision),
	})
	return restored, nil
}

// ---------- Standalone HTTP Handler (/v1/kb and /v1/kb/) ----------

type knowledgeBaseHTTPHandler struct {
	hub *GatewayHub
}

func newKnowledgeBaseHTTPHandler(h *GatewayHub) *knowledgeBaseHTTPHandler {
	return &knowledgeBaseHTTPHandler{hub: h}
}

func writeKBHTTPError(w http.ResponseWriter, err error) {
	var kErr *kbControlPlaneError
	if errors.As(err, &kErr) {
		payload := map[string]any{
			"error":   kErr.Code,
			"code":    kErr.Code,
			"message": kErr.Message,
		}
		if kErr.CurrentRevision > 0 {
			payload["current_revision"] = kErr.CurrentRevision
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(kErr.Status)
		_ = json.NewEncoder(w).Encode(payload)
		return
	}
	writeDoopsError(w, http.StatusInternalServerError, "", doopsErrorResponse{
		Error:   "kb_internal_error",
		Code:    "kb_internal_error",
		Message: err.Error(),
	})
}

func (k *knowledgeBaseHTTPHandler) Handle(w http.ResponseWriter, r *http.Request) {
	if k == nil || k.hub == nil {
		writeKBHTTPError(w, kbErr(http.StatusServiceUnavailable, "kb_store_unavailable", "控制面未就绪"))
		return
	}
	auth, err := k.hub.authenticateUser(r)
	if err != nil {
		k.hub.writeUserAuthError(w, r, err)
		return
	}
	store, ok := asMongoGatewayStore(k.hub.credentialStore)
	if !ok || store == nil {
		writeKBHTTPError(w, kbErr(http.StatusServiceUnavailable, "kb_store_unavailable", "控制面存储未初始化"))
		return
	}

	rel := strings.TrimPrefix(r.URL.Path, "/v1/kb")
	rel = strings.Trim(rel, "/")
	if rel == "" {
		switch r.Method {
		case http.MethodGet:
			q := r.URL.Query()
			limit := kbDefaultListLimit
			if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
				parsed, pErr := strconv.Atoi(rawLimit)
				if pErr != nil || parsed <= 0 {
					writeKBHTTPError(w, kbErr(http.StatusBadRequest, "kb_limit_invalid", "limit 参数不合法"))
					return
				}
				limit = parsed
			}
			resp, lErr := kbListDocumentsMongo(r.Context(), store, auth, kbListFilter{
				Scope:    q.Get("scope"),
				Cluster:  q.Get("cluster"),
				Instance: q.Get("instance"),
				Category: q.Get("category"),
				Tag:      q.Get("tag"),
				Query:    q.Get("q"),
				Status:   q.Get("status"),
				Limit:    limit,
			})
			if lErr != nil {
				writeKBHTTPError(w, lErr)
				return
			}
			writeJSONHTTP(w, resp)
		case http.MethodPost:
			var req kbCreateRequest
			if err := json.NewDecoder(io.LimitReader(r.Body, maxKnowledgeBaseDocumentBytes+64<<10)).Decode(&req); err != nil {
				writeKBHTTPError(w, kbErr(http.StatusBadRequest, "kb_invalid_body", "请求体 JSON 格式错误"))
				return
			}
			saved, created, cErr := kbCreateDocumentMongo(r.Context(), store, auth, req)
			if cErr != nil {
				writeKBHTTPError(w, cErr)
				return
			}
			status := http.StatusOK
			if created {
				status = http.StatusCreated
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(saved)
		default:
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		}
		return
	}

	parts := strings.Split(rel, "/")
	docID := parts[0]
	if len(parts) == 2 && parts[1] == "restore" {
		if r.Method != http.MethodPost {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		var req kbRestoreRequest
		if r.Body != nil {
			_ = json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req)
		}
		restored, rErr := kbRestoreDocumentMongo(r.Context(), store, auth, docID, req)
		if rErr != nil {
			writeKBHTTPError(w, rErr)
			return
		}
		writeJSONHTTP(w, restored)
		return
	}
	if len(parts) != 1 {
		writeKBHTTPError(w, kbErr(http.StatusNotFound, "kb_not_found", "无效的知识库接口路径"))
		return
	}

	switch r.Method {
	case http.MethodGet:
		doc, gErr := kbGetDocumentMongo(r.Context(), store, auth, docID)
		if gErr != nil {
			writeKBHTTPError(w, gErr)
			return
		}
		writeJSONHTTP(w, doc)
	case http.MethodPut:
		var req kbUpdateRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, maxKnowledgeBaseDocumentBytes+64<<10)).Decode(&req); err != nil {
			writeKBHTTPError(w, kbErr(http.StatusBadRequest, "kb_invalid_body", "请求体 JSON 格式错误"))
			return
		}
		updated, uErr := kbUpdateDocumentMongo(r.Context(), store, auth, docID, req)
		if uErr != nil {
			writeKBHTTPError(w, uErr)
			return
		}
		writeJSONHTTP(w, updated)
	case http.MethodDelete:
		permanent := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("permanent")), "true")
		deleted, dErr := kbDeleteDocumentMongo(r.Context(), store, auth, docID, permanent)
		if dErr != nil {
			writeKBHTTPError(w, dErr)
			return
		}
		writeJSONHTTP(w, map[string]any{
			"ok":        true,
			"permanent": permanent,
			"document":  deleted,
		})
	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

// ---------- Reverse-RPC Broker & MCP Integration (mcp_doops_kb_read) ----------

var errKBReadBrokerUnavailable = errors.New("kb_read_broker_unavailable")

func handleLocalKBReadBrokerHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req localKBReadBrokerRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid kb read broker request", http.StatusBadRequest)
		return
	}
	sessionID := strings.TrimSpace(req.SessionID)
	inventorySearchBroker.Lock()
	binding, ok := inventorySearchBroker.bySession[sessionID]
	inventorySearchBroker.Unlock()
	if !ok || binding.searchToken == "" || binding.callGateway == nil {
		http.Error(w, errKBReadBrokerUnavailable.Error()+": no active authorized session", http.StatusUnauthorized)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	raw, err := binding.callGateway(ctx, gatewayKBReadMethod, gatewayReverseKBReadParams{
		SearchToken:      binding.searchToken,
		kbReadMCPRequest: req.kbReadMCPRequest,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

func callLocalKBReadBroker(ctx context.Context, boundSessionID string, req kbReadMCPRequest) (json.RawMessage, error) {
	sockPath := inventorySearchSocketPath()
	client := &http.Client{
		Timeout: 22 * time.Second,
		Transport: &http.Transport{
			DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(dialCtx, "unix", sockPath)
			},
		},
	}
	payload, err := json.Marshal(localKBReadBrokerRequest{
		SessionID:        boundSessionID,
		kbReadMCPRequest: req,
	})
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://kb-read.local/kb-read", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errKBReadBrokerUnavailable, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && strings.Contains(string(body), errKBReadBrokerUnavailable.Error()) {
		return nil, fmt.Errorf("%w: %s", errKBReadBrokerUnavailable, strings.TrimSpace(string(body)))
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if msg == "" {
			msg = fmt.Sprintf("kb_read_failed (HTTP %d)", resp.StatusCode)
		}
		return nil, errors.New(msg)
	}
	return json.RawMessage(body), nil
}

func handleGatewayKBReadReverseRPC(h *GatewayHub, agent *GatewayAgent, id any, rawParams json.RawMessage) {
	var params gatewayReverseKBReadParams
	if err := json.Unmarshal(rawParams, &params); err != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: &api.RPCError{Code: -32602, Message: "invalid kb_read params"}})
		return
	}
	auth, ok := lookupInventorySearchSession(params.SearchToken, agent.Key)
	if !ok || h.credentialStore == nil || h.credentialStore.validateUserTokenAuth(auth) != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: &api.RPCError{Code: -32001, Message: "kb_read_unauthorized"}})
		return
	}
	store, ok := asMongoGatewayStore(h.credentialStore)
	if !ok || store == nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: &api.RPCError{Code: -32002, Message: "kb_store_unavailable"}})
		return
	}
	agentCluster, agentInstance, _ := strings.Cut(strings.TrimSpace(agent.Key), "/")
	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer cancel()
	result, rpcErr := executeGatewayKBRead(ctx, store, auth, agentCluster, agentInstance, params.kbReadMCPRequest)
	if rpcErr != nil {
		_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Error: rpcErr})
		return
	}
	_ = agent.writeJSON(api.JSONRPCResponse{JSONRPC: "2.0", ID: id, Result: result})
}

func executeGatewayKBRead(
	ctx context.Context,
	store *MongoGatewayStore,
	auth TokenAuth,
	agentCluster, agentInstance string,
	req kbReadMCPRequest,
) (any, *api.RPCError) {
	op := strings.ToLower(strings.TrimSpace(req.Operation))
	limit := req.Limit
	if limit <= 0 {
		limit = kbMCPDefaultLimit
	}
	if limit > kbMCPMaxLimit {
		limit = kbMCPMaxLimit
	}

	switch op {
	case "list", "search":
		if op == "search" && strings.TrimSpace(req.Query) == "" {
			return nil, &api.RPCError{Code: -32602, Message: "kb_read operation=search requires a non-empty query"}
		}
		resp, err := kbListDocumentsMongo(ctx, store, auth, kbListFilter{
			Scope:    req.Scope,
			Cluster:  agentCluster,
			Instance: agentInstance,
			Category: req.Category,
			Query:    req.Query,
			Status:   kbStatusActive,
			Limit:    limit,
		})
		if err != nil {
			return nil, &api.RPCError{Code: -32603, Message: err.Error()}
		}
		return map[string]any{
			"storage":    resp.Storage,
			"persistent": resp.Persistent,
			"target":     strings.Trim(agentCluster+"/"+agentInstance, "/"),
			"total":      resp.Total,
			"documents":  resp.Documents,
		}, nil

	case "read":
		if id := strings.TrimSpace(req.ID); id != "" {
			doc, err := kbGetDocumentMongo(ctx, store, auth, id)
			if err != nil {
				return nil, &api.RPCError{Code: -32603, Message: err.Error()}
			}
			doc.Content = redactSecretText(doc.Content)
			return doc, nil
		}
		name := strings.TrimSpace(req.Name)
		if name == "" {
			return nil, &api.RPCError{Code: -32602, Message: "kb_read operation=read requires id or name"}
		}
		listResp, err := kbListDocumentsMongo(ctx, store, auth, kbListFilter{
			Scope:    req.Scope,
			Cluster:  agentCluster,
			Instance: agentInstance,
			Status:   kbStatusActive,
			Limit:    kbMaxListLimit,
		})
		if err != nil {
			return nil, &api.RPCError{Code: -32603, Message: err.Error()}
		}
		// Match priority: exact path (target > cluster > global), then exact basename match.
		scopeRank := func(s string) int {
			switch s {
			case kbScopeTarget:
				return 3
			case kbScopeCluster:
				return 2
			case kbScopeGlobal:
				return 1
			default:
				return 0
			}
		}
		lowName := strings.ToLower(strings.TrimPrefix(name, "/"))
		var best *mongoKnowledgeDocumentRecord
		bestRank := -1
		for i := range listResp.Documents {
			d := listResp.Documents[i]
			lowPath := strings.ToLower(d.Path)
			lowBase := strings.ToLower(path.Base(d.Path))
			matchRank := -1
			if lowPath == lowName {
				matchRank = 10 + scopeRank(d.Scope)
			} else if lowBase == lowName {
				matchRank = scopeRank(d.Scope)
			}
			if matchRank > bestRank {
				bestRank = matchRank
				cp := d
				best = &cp
			}
		}
		if best == nil {
			return nil, &api.RPCError{Code: -32004, Message: fmt.Sprintf("knowledge base document %q not found", name)}
		}
		doc, err := kbGetDocumentMongo(ctx, store, auth, best.ID)
		if err != nil {
			return nil, &api.RPCError{Code: -32603, Message: err.Error()}
		}
		doc.Content = redactSecretText(doc.Content)
		return doc, nil

	default:
		return nil, &api.RPCError{Code: -32602, Message: "kb_read requires operation list, search, or read"}
	}
}

func handleKBReadMCPCall(ctx context.Context, boundSessionID string, rawArgs json.RawMessage) (string, error) {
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
	// Prefer the Agent's local persistent file library when explicitly configured
	// or populated on disk so files never need a MongoDB round-trip.
	if out, handled, err := tryLocalFileLibraryKBRead(boundSessionID, req); handled {
		return out, err
	}
	raw, err := callLocalKBReadBroker(ctx, boundSessionID, req)
	if err == nil {
		return string(raw), nil
	}
	if !errors.Is(err, errKBReadBrokerUnavailable) {
		return "", err
	}
	// Standalone/local fallback when running without an active Gateway reverse-RPC session
	// (e.g. offline agent unit tests).
	return fallbackLocalKBReadMCP(boundSessionID, req)
}

func tryLocalFileLibraryKBRead(sessionID string, req kbReadMCPRequest) (string, bool, error) {
	if strings.TrimSpace(os.Getenv("DOOPS_KB_ROOT")) != "" &&
		strings.TrimSpace(os.Getenv(fileLibraryRootEnv)) == "" &&
		strings.TrimSpace(os.Getenv(fileLibraryDataDirEnv)) == "" {
		return "", false, nil
	}
	flRoot, err := fileLibraryRoot()
	if err != nil {
		return "", false, nil
	}
	info, err := os.Stat(flRoot)
	if err != nil || !info.IsDir() {
		return "", false, nil
	}
	mount := inspectFileLibraryMount(flRoot)
	switch req.Operation {
	case "read":
		target := strings.TrimSpace(req.Name)
		if target == "" {
			target = strings.TrimSpace(req.ID)
		}
		if target == "" {
			return "", false, nil
		}
		var absPath string
		if filepath.IsAbs(target) {
			absPath = target
		} else {
			absPath = filepath.Join(flRoot, filepath.FromSlash(target))
			if _, statErr := os.Stat(absPath); statErr != nil {
				// Also try under knowledge/ shorthand
				alt := filepath.Join(flRoot, "knowledge", filepath.FromSlash(target))
				if _, altErr := os.Stat(alt); altErr == nil {
					absPath = alt
				}
			}
		}
		if !isPathInFileLibrary(absPath) {
			return "", false, nil
		}
		if _, statErr := os.Stat(absPath); statErr != nil {
			return "", false, nil
		}
		text, rErr := readFileLibraryFile(sessionID, absPath)
		return text, true, rErr

	case "list":
		docs, lErr := listFileLibraryTextDocuments(flRoot)
		if lErr != nil || len(docs) == 0 {
			return "", false, nil
		}
		encoded, mErr := json.Marshal(map[string]any{
			"storage":      "agent_file_library",
			"root":         flRoot,
			"persistent":   mount.Persistent,
			"file_library": mount,
			"total":        len(docs),
			"documents":    docs,
		})
		return string(encoded), true, mErr

	case "search":
		terms, tErr := normalizeSearchTerms(req.Query)
		if tErr != nil || len(terms) == 0 {
			return "", false, nil
		}
		docs, lErr := listFileLibraryTextDocuments(flRoot)
		if lErr != nil || len(docs) == 0 {
			return "", false, nil
		}
		matches := make([]mongoKnowledgeDocumentRecord, 0)
		for _, entry := range docs {
			absPath := filepath.Join(flRoot, filepath.FromSlash(entry.Name))
			text, rErr := readFileLibraryFile(sessionID, absPath)
			if rErr != nil {
				continue
			}
			rec := mongoKnowledgeDocumentRecord{
				ID:        entry.Name,
				Scope:     kbScopeTarget,
				Path:      entry.Name,
				Title:     extractKBTitle("", entry.Name, text),
				Category:  inferKBCategoryFromPath(entry.Name),
				Tags:      []string{},
				Content:   text,
				Summary:   extractKBDocumentSummary(text),
				SizeBytes: entry.Size,
				Status:    kbStatusActive,
				UpdatedAt: entry.Modified,
			}
			score, ok := scoreKBDocument(terms, rec)
			if !ok {
				continue
			}
			rec.Score = score
			rec.Snippet = buildKBSnippet(text, terms)
			rec.Content = ""
			matches = append(matches, rec)
		}
		if len(matches) == 0 {
			return "", false, nil
		}
		sort.SliceStable(matches, func(i, j int) bool {
			if matches[i].Score != matches[j].Score {
				return matches[i].Score > matches[j].Score
			}
			return matches[i].Path < matches[j].Path
		})
		encoded, mErr := json.Marshal(map[string]any{
			"storage":      "agent_file_library",
			"root":         flRoot,
			"persistent":   mount.Persistent,
			"file_library": mount,
			"total":        len(matches),
			"documents":    matches,
		})
		return string(encoded), true, mErr
	default:
		return "", false, nil
	}
}

func fallbackLocalKBReadMCP(sessionID string, req kbReadMCPRequest) (string, error) {
	switch req.Operation {
	case "list":
		return listKnowledgeBaseResult(sessionID)
	case "read":
		if strings.TrimSpace(req.Name) == "" {
			return "", errors.New("kb_read operation=read requires name")
		}
		root, err := knowledgeBaseRoot()
		if err != nil {
			return "", err
		}
		return readKnowledgeBaseFile(sessionID, filepath.Join(root, req.Name))
	case "search":
		terms, err := normalizeSearchTerms(req.Query)
		if err != nil || len(terms) == 0 {
			return "", errors.New("kb_read operation=search requires a valid query")
		}
		root, entries, err := listKnowledgeBaseDocuments(sessionID)
		if err != nil {
			return "", err
		}
		matches := make([]mongoKnowledgeDocumentRecord, 0)
		for _, entry := range entries {
			if entry.Kind != "document" {
				continue
			}
			text, rErr := readKnowledgeBaseFile(sessionID, filepath.Join(root, entry.Name))
			if rErr != nil {
				continue
			}
			rec := mongoKnowledgeDocumentRecord{
				ID:        entry.Name,
				Scope:     kbScopeTarget,
				Path:      entry.Name,
				Title:     extractKBTitle("", entry.Name, text),
				Category:  inferKBCategoryFromPath(entry.Name),
				Tags:      []string{},
				Content:   text,
				Summary:   extractKBDocumentSummary(text),
				SizeBytes: entry.Size,
				Status:    kbStatusActive,
				UpdatedAt: entry.Modified,
			}
			score, ok := scoreKBDocument(terms, rec)
			if !ok {
				continue
			}
			rec.Score = score
			rec.Snippet = buildKBSnippet(text, terms)
			rec.Content = ""
			matches = append(matches, rec)
		}
		encoded, err := json.Marshal(map[string]any{
			"storage":    "agent_local_fallback",
			"persistent": false,
			"total":      len(matches),
			"documents":  matches,
		})
		if err != nil {
			return "", err
		}
		return string(encoded), nil
	default:
		return "", fmt.Errorf("unsupported kb_read operation %q", req.Operation)
	}
}

// ---------- Inventory Search Integration (kind: "knowledge") ----------

func searchControlPlaneKnowledgeItems(
	ctx context.Context,
	h *GatewayHub,
	auth TokenAuth,
	terms []string,
	filterCluster, filterInstance string,
) ([]inventorySearchItem, string, error) {
	if h == nil || h.credentialStore == nil {
		return nil, "unavailable", errors.New("kb_store_unavailable")
	}
	store, ok := asMongoGatewayStore(h.credentialStore)
	if !ok || store == nil {
		return nil, "unavailable", errors.New("kb_store_unavailable")
	}
	active, isAdmin, _, err := store.resolveMongoInventoryActor(ctx, auth)
	if err != nil {
		return nil, "failed", err
	}
	if !active {
		return []inventorySearchItem{}, "ok", nil
	}
	cursor, err := store.Collection("assets").Find(ctx, bson.D{
		{Key: "kind", Value: kbMongoKind},
		{Key: "status", Value: kbStatusActive},
	}, options.Find().SetSort(bson.D{{Key: "updated_at", Value: -1}}))
	if err != nil {
		return nil, "failed", err
	}
	defer cursor.Close(ctx)

	out := make([]inventorySearchItem, 0)
	for cursor.Next(ctx) {
		var env mongoKnowledgeDocumentEnvelope
		if err := cursor.Decode(&env); err != nil {
			return nil, "failed", err
		}
		rec := env.KB
		readable, err := kbActorCanReadDoc(ctx, store, active, isAdmin, auth.UserID, rec)
		if err != nil {
			return nil, "failed", err
		}
		if !readable {
			continue
		}
		if filterCluster != "" {
			switch rec.Scope {
			case kbScopeGlobal:
				// Global KB docs stay visible in cluster/target scoped searches.
			case kbScopeCluster:
				if !strings.EqualFold(rec.Cluster, filterCluster) {
					continue
				}
			case kbScopeTarget:
				if !matchesTargetFilter(filterCluster, filterInstance, rec.Cluster, rec.Instance) {
					continue
				}
			}
		}
		score, ok := scoreKBDocument(terms, rec)
		if !ok {
			continue
		}
		targetStr := "global"
		if rec.Scope == kbScopeCluster {
			targetStr = rec.Cluster
		} else if rec.Scope == kbScopeTarget {
			targetStr = rec.Cluster + "/" + rec.Instance
		}
		desc := buildKBSnippet(rec.Content, terms)
		attrs := map[string]any{
			"path":       rec.Path,
			"scope":      rec.Scope,
			"category":   rec.Category,
			"tags":       rec.Tags,
			"updated_at": rec.UpdatedAt,
			"revision":   rec.Revision,
		}
		out = append(out, inventorySearchItem{
			Kind:        "knowledge",
			ID:          rec.ID,
			Name:        rec.Title,
			Description: desc,
			Target:      targetStr,
			State:       rec.Status,
			Attributes:  attrs,
			score:       score,
		})
	}
	if err := cursor.Err(); err != nil {
		return nil, "failed", err
	}
	return out, "ok", nil
}

// ---------- Stage-2 Monitor AI Patrol Recall ----------

func recallKnowledgeBaseForMonitorRun(
	ctx context.Context,
	h *GatewayHub,
	auth TokenAuth,
	cluster, instance string,
	run monitorRunRecord,
	items []monitorRunItemRecord,
) string {
	if h == nil || h.credentialStore == nil {
		return ""
	}
	store, ok := asMongoGatewayStore(h.credentialStore)
	if !ok || store == nil {
		return ""
	}
	active, isAdmin, _, err := store.resolveMongoInventoryActor(ctx, auth)
	if err != nil || !active {
		return ""
	}
	cursor, err := store.Collection("assets").Find(ctx, bson.D{
		{Key: "kind", Value: kbMongoKind},
		{Key: "status", Value: kbStatusActive},
	}, options.Find().SetSort(bson.D{{Key: "updated_at", Value: -1}}))
	if err != nil {
		return ""
	}
	defer cursor.Close(ctx)

	// Build signal tokens from run skills, schedule name, and abnormal asset names/check IDs.
	tokenSet := map[string]bool{}
	addTokens := func(s string) {
		for _, tok := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
			return r <= 0x20 || r == ',' || r == ';' || r == ':' || r == '/' || r == '(' || r == ')' || r == '[' || r == ']'
		}) {
			tok = strings.TrimSpace(tok)
			if utf8.RuneCountInString(tok) >= 2 {
				tokenSet[tok] = true
			}
		}
	}
	addTokens(run.ScheduleName)
	for _, sk := range run.Skills {
		addTokens(sk)
	}
	for _, it := range items {
		if it.Status == "pass" || it.Status == "skipped" {
			continue
		}
		addTokens(it.AssetName)
		addTokens(it.AssetID)
		for _, ck := range it.Checks {
			if ck.Status == "critical" || ck.Status == "warning" {
				addTokens(ck.ID)
				addTokens(ck.Name)
			}
		}
	}

	type scoredDoc struct {
		rec   mongoKnowledgeDocumentRecord
		score int
	}
	candidates := make([]scoredDoc, 0)
	for cursor.Next(ctx) {
		var env mongoKnowledgeDocumentEnvelope
		if err := cursor.Decode(&env); err != nil {
			continue
		}
		rec := env.KB
		// Match target context (global + run cluster + run target).
		switch rec.Scope {
		case kbScopeGlobal:
		case kbScopeCluster:
			if cluster == "" || !strings.EqualFold(rec.Cluster, cluster) {
				continue
			}
		case kbScopeTarget:
			if cluster == "" || instance == "" || !strings.EqualFold(rec.Cluster, cluster) || !strings.EqualFold(rec.Instance, instance) {
				continue
			}
		default:
			continue
		}
		readable, rErr := kbActorCanReadDoc(ctx, store, active, isAdmin, auth.UserID, rec)
		if rErr != nil || !readable {
			continue
		}
		score := 0
		switch rec.Category {
		case "baseline":
			score += 30
		case "postmortem":
			score += 25
		case "runbook":
			score += 20
		case "architecture":
			score += 15
		default:
			score += 5
		}
		if rec.Scope == kbScopeTarget {
			score += 15
		} else if rec.Scope == kbScopeCluster {
			score += 10
		}
		haystack := strings.ToLower(rec.Title + " " + rec.Path + " " + strings.Join(rec.Tags, " ") + " " + rec.Summary + " " + truncateUTF8Head(rec.Content, 2000))
		tokenHits := 0
		for tok := range tokenSet {
			if strings.Contains(haystack, tok) {
				tokenHits++
				score += 25
			}
		}
		// Require either a keyword hit against the current run or a high-value baseline/postmortem doc in scope.
		if tokenHits == 0 && rec.Category != "baseline" && rec.Category != "postmortem" {
			continue
		}
		candidates = append(candidates, scoredDoc{rec: rec, score: score})
	}
	if len(candidates) == 0 {
		return ""
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		return candidates[i].rec.UpdatedAt > candidates[j].rec.UpdatedAt
	})
	if len(candidates) > kbMonitorMaxRecallDocs {
		candidates = candidates[:kbMonitorMaxRecallDocs]
	}

	var b strings.Builder
	b.WriteString("\n[已沉淀运维知识库参考（仅供参考，不覆盖实时证据）]\n")
	for _, c := range candidates {
		rec := c.rec
		excerpt := truncateUTF8Head(redactSecretText(strings.TrimSpace(rec.Content)), 680)
		if excerpt == "" {
			excerpt = redactSecretText(rec.Summary)
		}
		fmt.Fprintf(&b, "- [%s/%s] %s (%s): %s\n", rec.Scope, rec.Category, redactSecretText(rec.Title), rec.Path, strings.ReplaceAll(excerpt, "\n", " "))
	}
	return truncateUTF8Head(b.String(), kbMonitorMaxBytes)
}
