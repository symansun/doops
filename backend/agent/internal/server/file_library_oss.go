package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	fileLibraryBucketCatalogKind     = "file_library_bucket"
	fileLibraryDefaultMaxUploadBytes = int64(1 << 30)  // 1 GiB
	fileLibraryHardMaxUploadBytes    = int64(5 << 30)  // 5 GiB
	fileLibraryMultipartThreshold    = int64(16 << 20) // 16 MiB
	fileLibraryPartSize              = int64(16 << 20) // 16 MiB (1 GiB = 64 parts)
	fileLibraryPresignPutTTL         = 30 * time.Minute
	fileLibraryPresignGetTTL         = 15 * time.Minute
	fileLibraryInternalPullTTL       = 10 * time.Minute
	fileLibraryMaxTextReadBytes      = int64(1 << 20) // 1 MiB
	fileLibraryDirMarkerName         = ".doops-dir"
)

var (
	fileLibraryBucketNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	fileLibraryCredNamePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
)

type fileLibraryOSSCredential struct {
	Endpoint         string
	InternalEndpoint string
	Region           string
	AccessKeyID      string
	SecretAccessKey  string
	PathStyle        bool
}

type fileLibraryBucketBinding struct {
	ID               string `json:"id,omitempty"`
	Cluster          string `json:"cluster"`
	Instance         string `json:"instance"`
	Bucket           string `json:"bucket"`
	Prefix           string `json:"prefix"`
	CredentialRef    string `json:"credential_ref"`
	Endpoint         string `json:"endpoint"`
	PathStyle        bool   `json:"path_style"`
	MaxUploadBytes   int64  `json:"max_upload_bytes"`
	AutoCreateBucket bool   `json:"auto_create_bucket"`
	UpdatedAt        string `json:"updated_at,omitempty"`
}

type fileLibraryObjectEntry struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	IsDir        bool   `json:"is_dir"`
	Size         int64  `json:"size,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
	ETag         string `json:"etag,omitempty"`
}

type fileLibraryUploadPartURL struct {
	PartNumber int32  `json:"part_number"`
	URL        string `json:"url"`
}

type fileLibraryHTTPHandler struct {
	hub *GatewayHub
}

func newFileLibraryHTTPHandler(h *GatewayHub) *fileLibraryHTTPHandler {
	return &fileLibraryHTTPHandler{hub: h}
}

func (f *fileLibraryHTTPHandler) Handle(w http.ResponseWriter, r *http.Request) {
	if f == nil || f.hub == nil {
		writeFileLibraryError(w, http.StatusServiceUnavailable, "file_library_unavailable", "控制面未就绪")
		return
	}
	auth, err := f.hub.authenticateUser(r)
	if err != nil {
		f.hub.writeUserAuthError(w, r, err)
		return
	}
	rel := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v1/file-library"), "/")
	switch {
	case rel == "binding" && r.Method == http.MethodGet:
		f.handleGetBinding(w, r, auth)
	case rel == "binding" && r.Method == http.MethodPost:
		f.handleMutateBinding(w, r, auth)
	case rel == "objects" && r.Method == http.MethodGet:
		f.handleListObjects(w, r, auth)
	case rel == "upload/init" && r.Method == http.MethodPost:
		f.handleUploadInit(w, r, auth)
	case rel == "upload/part" && r.Method == http.MethodPost:
		f.handleUploadPartRelay(w, r, auth)
	case rel == "upload/complete" && r.Method == http.MethodPost:
		f.handleUploadComplete(w, r, auth)
	case rel == "upload/abort" && r.Method == http.MethodPost:
		f.handleUploadAbort(w, r, auth)
	case rel == "presign-get" && r.Method == http.MethodPost:
		f.handlePresignGet(w, r, auth)
	case rel == "download" && r.Method == http.MethodGet:
		f.handleDownloadRelay(w, r, auth)
	case rel == "object/action" && r.Method == http.MethodPost:
		f.handleObjectAction(w, r, auth)
	case rel == "sync-to-agent" && r.Method == http.MethodPost:
		f.handleSyncToAgent(w, r, auth)
	default:
		writeFileLibraryError(w, http.StatusNotFound, "file_library_route_not_found", "不支持的文件库接口")
	}
}

func writeFileLibraryError(w http.ResponseWriter, status int, code, message string) {
	writeDoopsError(w, status, "", doopsErrorResponse{
		Error:   code,
		Code:    code,
		Message: message,
	})
}

func writeFileLibraryJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (f *fileLibraryHTTPHandler) authorizeTarget(w http.ResponseWriter, auth TokenAuth, cluster, instance string) (string, string, bool) {
	cluster = strings.TrimSpace(cluster)
	instance = strings.TrimSpace(instance)
	if cluster == "" || instance == "" {
		writeFileLibraryError(w, http.StatusBadRequest, "target_required", "需要指定 cluster 与 instance")
		return "", "", false
	}
	if f.hub.credentialStore == nil {
		writeFileLibraryError(w, http.StatusServiceUnavailable, "store_unavailable", "控制面存储未初始化")
		return "", "", false
	}
	if !f.hub.credentialStore.UserIsPlatformAdmin(auth.UserID) &&
		!f.hub.credentialStore.UserCanUseTarget(auth.UserID, cluster, instance) {
		writeFileLibraryError(w, http.StatusForbidden, "forbidden", "无权访问该目标 Agent 的文件库")
		return "", "", false
	}
	return cluster, instance, true
}

func (f *fileLibraryHTTPHandler) handleGetBinding(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	cluster, instance, ok := f.authorizeTarget(w, auth, r.URL.Query().Get("cluster"), r.URL.Query().Get("instance"))
	if !ok {
		return
	}
	binding, err := f.loadBinding(r.Context(), cluster, instance)
	if err != nil {
		writeFileLibraryError(w, http.StatusInternalServerError, "binding_load_failed", err.Error())
		return
	}
	if binding == nil {
		writeFileLibraryJSON(w, http.StatusOK, map[string]any{
			"mode":             "local_pvc",
			"cluster":          cluster,
			"instance":         instance,
			"max_upload_bytes": int64(64 << 20),
		})
		return
	}
	writeFileLibraryJSON(w, http.StatusOK, map[string]any{
		"mode":             "oss",
		"cluster":          cluster,
		"instance":         instance,
		"binding":          binding,
		"max_upload_bytes": binding.MaxUploadBytes,
	})
}

func (f *fileLibraryHTTPHandler) handleMutateBinding(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	if f.hub.credentialStore == nil || !f.hub.credentialStore.UserIsPlatformAdmin(auth.UserID) {
		writeFileLibraryError(w, http.StatusForbidden, "admin_required", "仅平台管理员可配置 Agent 对象存储绑定")
		return
	}
	var body struct {
		Op               string `json:"op"`
		Cluster          string `json:"cluster"`
		Instance         string `json:"instance"`
		Bucket           string `json:"bucket"`
		Prefix           string `json:"prefix"`
		CredentialRef    string `json:"credential_ref"`
		PathStyle        *bool  `json:"path_style"`
		AutoCreateBucket *bool  `json:"auto_create_bucket"`
		MaxUploadBytes   int64  `json:"max_upload_bytes"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_json", "请求体格式无效")
		return
	}
	cluster := strings.TrimSpace(body.Cluster)
	instance := strings.TrimSpace(body.Instance)
	if cluster == "" || instance == "" {
		writeFileLibraryError(w, http.StatusBadRequest, "target_required", "cluster 与 instance 不能为空")
		return
	}

	op := strings.ToLower(strings.TrimSpace(body.Op))
	if op == "" {
		op = "bind"
	}
	if op == "unbind" {
		if err := f.deleteBinding(r.Context(), cluster, instance); err != nil {
			writeFileLibraryError(w, http.StatusInternalServerError, "unbind_failed", err.Error())
			return
		}
		f.recordAudit(auth, cluster, instance, ActionWrite, "file-library unbind oss bucket", "success", "")
		writeFileLibraryJSON(w, http.StatusOK, map[string]any{"mode": "local_pvc", "cluster": cluster, "instance": instance})
		return
	}
	if op != "bind" {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_op", "op 仅支持 bind 或 unbind")
		return
	}

	bucket := strings.TrimSpace(strings.ToLower(body.Bucket))
	if !fileLibraryBucketNamePattern.MatchString(bucket) {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_bucket", "Bucket 名称不合法（仅允许小写字母、数字、连字符和点，长度 3-63）")
		return
	}
	credRef := strings.TrimSpace(body.CredentialRef)
	if !fileLibraryCredNamePattern.MatchString(credRef) {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_credential_ref", "凭据名称不合法")
		return
	}
	prefix, err := normalizeFileLibraryPrefix(body.Prefix)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_prefix", err.Error())
		return
	}
	maxBytes := body.MaxUploadBytes
	if maxBytes <= 0 {
		maxBytes = fileLibraryDefaultMaxUploadBytes
	}
	if maxBytes > fileLibraryHardMaxUploadBytes {
		maxBytes = fileLibraryHardMaxUploadBytes
	}
	autoCreate := true
	if body.AutoCreateBucket != nil {
		autoCreate = *body.AutoCreateBucket
	}

	ossCfg, err := f.resolveOSSCredential(auth, cluster, instance, credRef)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "credential_resolve_failed", err.Error())
		return
	}
	if body.PathStyle != nil {
		ossCfg.PathStyle = *body.PathStyle
	}

	serverClient, _, err := newFileLibraryS3Clients(r.Context(), ossCfg)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "s3_client_failed", err.Error())
		return
	}
	if err := ensureFileLibraryBucketReady(r.Context(), serverClient, bucket, autoCreate); err != nil {
		f.recordAudit(auth, cluster, instance, ActionWrite, "file-library bind bucket="+bucket, "error", err.Error())
		writeFileLibraryError(w, http.StatusBadGateway, "bucket_unreachable", err.Error())
		return
	}

	saved, err := f.saveBinding(r.Context(), auth.UserID, fileLibraryBucketBinding{
		Cluster:          cluster,
		Instance:         instance,
		Bucket:           bucket,
		Prefix:           prefix,
		CredentialRef:    credRef,
		Endpoint:         ossCfg.Endpoint,
		PathStyle:        ossCfg.PathStyle,
		MaxUploadBytes:   maxBytes,
		AutoCreateBucket: autoCreate,
	})
	if err != nil {
		writeFileLibraryError(w, http.StatusInternalServerError, "binding_save_failed", err.Error())
		return
	}
	f.recordAudit(auth, cluster, instance, ActionWrite, "file-library bind bucket="+bucket+" cred="+credRef, "success", "")
	writeFileLibraryJSON(w, http.StatusOK, map[string]any{
		"mode":             "oss",
		"cluster":          cluster,
		"instance":         instance,
		"binding":          saved,
		"max_upload_bytes": saved.MaxUploadBytes,
	})
}

func (f *fileLibraryHTTPHandler) loadBoundClients(
	ctx context.Context,
	auth TokenAuth,
	cluster, instance string,
) (*fileLibraryBucketBinding, fileLibraryOSSCredential, *s3.Client, *s3.Client, error) {
	binding, err := f.loadBinding(ctx, cluster, instance)
	if err != nil {
		return nil, fileLibraryOSSCredential{}, nil, nil, err
	}
	if binding == nil {
		return nil, fileLibraryOSSCredential{}, nil, nil, errors.New("file_library_oss_not_bound")
	}
	ossCfg, err := f.resolveOSSCredential(auth, cluster, instance, binding.CredentialRef)
	if err != nil {
		return nil, fileLibraryOSSCredential{}, nil, nil, err
	}
	ossCfg.PathStyle = binding.PathStyle
	serverClient, publicClient, err := newFileLibraryS3Clients(ctx, ossCfg)
	if err != nil {
		return nil, fileLibraryOSSCredential{}, nil, nil, err
	}
	return binding, ossCfg, serverClient, publicClient, nil
}

func (f *fileLibraryHTTPHandler) handleListObjects(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	cluster, instance, ok := f.authorizeTarget(w, auth, r.URL.Query().Get("cluster"), r.URL.Query().Get("instance"))
	if !ok {
		return
	}
	relPrefix, err := normalizeFileLibraryPrefix(r.URL.Query().Get("prefix"))
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_prefix", err.Error())
		return
	}
	binding, _, serverClient, _, err := f.loadBoundClients(r.Context(), auth, cluster, instance)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "oss_unavailable", err.Error())
		return
	}

	fullPrefix := joinS3Key(binding.Prefix, relPrefix)
	if fullPrefix != "" && !strings.HasSuffix(fullPrefix, "/") {
		fullPrefix += "/"
	}

	out, err := serverClient.ListObjectsV2(r.Context(), &s3.ListObjectsV2Input{
		Bucket:    aws.String(binding.Bucket),
		Prefix:    aws.String(fullPrefix),
		Delimiter: aws.String("/"),
		MaxKeys:   aws.Int32(1000),
	})
	if err != nil {
		writeFileLibraryError(w, http.StatusBadGateway, "s3_list_failed", sanitizeS3Error(err))
		return
	}

	entries := make([]fileLibraryObjectEntry, 0, len(out.CommonPrefixes)+len(out.Contents))
	seen := make(map[string]bool)
	for _, cp := range out.CommonPrefixes {
		raw := aws.ToString(cp.Prefix)
		rel := strings.TrimPrefix(raw, fullPrefix)
		name := strings.TrimSuffix(rel, "/")
		if name == "" || strings.HasPrefix(name, ".") || seen["dir:"+name] {
			continue
		}
		seen["dir:"+name] = true
		entryPath := joinS3Key(relPrefix, name)
		entries = append(entries, fileLibraryObjectEntry{
			Name:  name,
			Path:  entryPath,
			IsDir: true,
		})
	}
	for _, obj := range out.Contents {
		rawKey := aws.ToString(obj.Key)
		if rawKey == fullPrefix || strings.HasSuffix(rawKey, "/") {
			continue
		}
		name := strings.TrimPrefix(rawKey, fullPrefix)
		if name == "" || name == fileLibraryDirMarkerName || strings.Contains(name, "/") || strings.HasPrefix(name, ".doops-") {
			continue
		}
		if seen["file:"+name] {
			continue
		}
		seen["file:"+name] = true
		mod := ""
		if obj.LastModified != nil {
			mod = obj.LastModified.UTC().Format(time.RFC3339)
		}
		entries = append(entries, fileLibraryObjectEntry{
			Name:         name,
			Path:         joinS3Key(relPrefix, name),
			IsDir:        false,
			Size:         aws.ToInt64(obj.Size),
			LastModified: mod,
			ETag:         strings.Trim(aws.ToString(obj.ETag), `"`),
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return entries[i].Name < entries[j].Name
	})

	writeFileLibraryJSON(w, http.StatusOK, map[string]any{
		"bucket":  binding.Bucket,
		"prefix":  relPrefix,
		"entries": entries,
	})
}

func (f *fileLibraryHTTPHandler) handleUploadInit(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	var body struct {
		Cluster     string `json:"cluster"`
		Instance    string `json:"instance"`
		Path        string `json:"path"`
		Size        int64  `json:"size"`
		ContentType string `json:"content_type"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_json", "请求体格式无效")
		return
	}
	cluster, instance, ok := f.authorizeTarget(w, auth, body.Cluster, body.Instance)
	if !ok {
		return
	}
	relPath, err := normalizeFileLibraryObjectPath(body.Path)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_path", err.Error())
		return
	}
	if body.Size < 0 {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_size", "文件大小不合法")
		return
	}

	binding, _, serverClient, publicClient, err := f.loadBoundClients(r.Context(), auth, cluster, instance)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "oss_unavailable", err.Error())
		return
	}
	maxBytes := binding.MaxUploadBytes
	if maxBytes <= 0 {
		maxBytes = fileLibraryDefaultMaxUploadBytes
	}
	if body.Size > maxBytes {
		writeFileLibraryError(w, http.StatusRequestEntityTooLarge, "file_too_large",
			fmt.Sprintf("文件大小 %d 字节超过上限 %d 字节", body.Size, maxBytes))
		return
	}

	fullKey := joinS3Key(binding.Prefix, relPath)
	contentType := strings.TrimSpace(body.ContentType)
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	presigner := s3.NewPresignClient(publicClient)

	if body.Size <= fileLibraryMultipartThreshold {
		signed, sErr := presigner.PresignPutObject(r.Context(), &s3.PutObjectInput{
			Bucket:      aws.String(binding.Bucket),
			Key:         aws.String(fullKey),
			ContentType: aws.String(contentType),
		}, s3.WithPresignExpires(fileLibraryPresignPutTTL))
		if sErr != nil {
			writeFileLibraryError(w, http.StatusBadGateway, "presign_failed", sanitizeS3Error(sErr))
			return
		}
		f.recordAudit(auth, cluster, instance, ActionWrite, "file-library upload init single path="+relPath, "success", "")
		writeFileLibraryJSON(w, http.StatusOK, map[string]any{
			"mode":      "single",
			"bucket":    binding.Bucket,
			"key":       fullKey,
			"path":      relPath,
			"part_size": body.Size,
			"parts":     []fileLibraryUploadPartURL{{PartNumber: 1, URL: signed.URL}},
		})
		return
	}

	partCount, partSize, err := planFileLibraryMultipart(body.Size, fileLibraryPartSize)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "multipart_plan_failed", err.Error())
		return
	}
	created, err := serverClient.CreateMultipartUpload(r.Context(), &s3.CreateMultipartUploadInput{
		Bucket:      aws.String(binding.Bucket),
		Key:         aws.String(fullKey),
		ContentType: aws.String(contentType),
	})
	if err != nil {
		writeFileLibraryError(w, http.StatusBadGateway, "multipart_init_failed", sanitizeS3Error(err))
		return
	}
	uploadID := aws.ToString(created.UploadId)
	parts := make([]fileLibraryUploadPartURL, 0, partCount)
	for i := int32(1); i <= partCount; i++ {
		signed, sErr := presigner.PresignUploadPart(r.Context(), &s3.UploadPartInput{
			Bucket:     aws.String(binding.Bucket),
			Key:        aws.String(fullKey),
			UploadId:   aws.String(uploadID),
			PartNumber: aws.Int32(i),
		}, s3.WithPresignExpires(fileLibraryPresignPutTTL))
		if sErr != nil {
			_, _ = serverClient.AbortMultipartUpload(r.Context(), &s3.AbortMultipartUploadInput{
				Bucket:   aws.String(binding.Bucket),
				Key:      aws.String(fullKey),
				UploadId: aws.String(uploadID),
			})
			writeFileLibraryError(w, http.StatusBadGateway, "presign_part_failed", sanitizeS3Error(sErr))
			return
		}
		parts = append(parts, fileLibraryUploadPartURL{PartNumber: i, URL: signed.URL})
	}
	f.recordAudit(auth, cluster, instance, ActionWrite, fmt.Sprintf("file-library upload init multipart path=%s parts=%d", relPath, partCount), "success", "")
	writeFileLibraryJSON(w, http.StatusOK, map[string]any{
		"mode":      "multipart",
		"bucket":    binding.Bucket,
		"key":       fullKey,
		"path":      relPath,
		"upload_id": uploadID,
		"part_size": partSize,
		"parts":     parts,
	})
}

func (f *fileLibraryHTTPHandler) handleUploadPartRelay(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	q := r.URL.Query()
	cluster, instance, ok := f.authorizeTarget(w, auth, q.Get("cluster"), q.Get("instance"))
	if !ok {
		return
	}
	relPath, err := normalizeFileLibraryObjectPath(q.Get("path"))
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_path", err.Error())
		return
	}
	binding, _, serverClient, _, err := f.loadBoundClients(r.Context(), auth, cluster, instance)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "oss_unavailable", err.Error())
		return
	}
	fullKey := joinS3Key(binding.Prefix, relPath)
	mode := strings.ToLower(strings.TrimSpace(q.Get("mode")))
	if mode == "" {
		mode = "multipart"
	}
	maxPartBytes := fileLibraryPartSize + (1 << 20)
	if r.ContentLength > maxPartBytes {
		writeFileLibraryError(w, http.StatusRequestEntityTooLarge, "part_too_large", "单个分片体积超过上限")
		return
	}
	// Read one bounded 16 MiB part into a seekable bytes.Reader so AWS SDK v2 can compute ContentLength cleanly.
	partBytes, err := io.ReadAll(io.LimitReader(r.Body, maxPartBytes+1))
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "part_read_failed", "读取上传分片失败")
		return
	}
	if int64(len(partBytes)) > maxPartBytes {
		writeFileLibraryError(w, http.StatusRequestEntityTooLarge, "part_too_large", "单个分片体积超过上限")
		return
	}

	if mode == "single" {
		ct := strings.TrimSpace(q.Get("content_type"))
		if ct == "" {
			ct = "application/octet-stream"
		}
		out, pErr := serverClient.PutObject(r.Context(), &s3.PutObjectInput{
			Bucket:        aws.String(binding.Bucket),
			Key:           aws.String(fullKey),
			Body:          bytes.NewReader(partBytes),
			ContentLength: aws.Int64(int64(len(partBytes))),
			ContentType:   aws.String(ct),
		})
		if pErr != nil {
			f.recordAudit(auth, cluster, instance, ActionWrite, "file-library upload relay single path="+relPath, "error", sanitizeS3Error(pErr))
			writeFileLibraryError(w, http.StatusBadGateway, "s3_put_failed", sanitizeS3Error(pErr))
			return
		}
		f.recordAudit(auth, cluster, instance, ActionWrite, "file-library upload relay single path="+relPath, "success", "")
		writeFileLibraryJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"part_number": 1,
			"size":        len(partBytes),
			"etag":        strings.Trim(aws.ToString(out.ETag), `"`),
		})
		return
	}

	uploadID := strings.TrimSpace(q.Get("upload_id"))
	partNum, pErr := strconv.Atoi(strings.TrimSpace(q.Get("part_number")))
	if uploadID == "" || pErr != nil || partNum < 1 || partNum > 10000 {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_part_params", "multipart 中转需要合法的 upload_id 与 part_number")
		return
	}
	out, uErr := serverClient.UploadPart(r.Context(), &s3.UploadPartInput{
		Bucket:        aws.String(binding.Bucket),
		Key:           aws.String(fullKey),
		UploadId:      aws.String(uploadID),
		PartNumber:    aws.Int32(int32(partNum)),
		Body:          bytes.NewReader(partBytes),
		ContentLength: aws.Int64(int64(len(partBytes))),
	})
	if uErr != nil {
		writeFileLibraryError(w, http.StatusBadGateway, "s3_upload_part_failed", sanitizeS3Error(uErr))
		return
	}
	writeFileLibraryJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"part_number": partNum,
		"size":        len(partBytes),
		"etag":        strings.Trim(aws.ToString(out.ETag), `"`),
	})
}

func (f *fileLibraryHTTPHandler) handleDownloadRelay(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	q := r.URL.Query()
	cluster, instance, ok := f.authorizeTarget(w, auth, q.Get("cluster"), q.Get("instance"))
	if !ok {
		return
	}
	relPath, err := normalizeFileLibraryObjectPath(q.Get("path"))
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_path", err.Error())
		return
	}
	binding, _, serverClient, _, err := f.loadBoundClients(r.Context(), auth, cluster, instance)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "oss_unavailable", err.Error())
		return
	}
	fullKey := joinS3Key(binding.Prefix, relPath)
	obj, err := serverClient.GetObject(r.Context(), &s3.GetObjectInput{
		Bucket: aws.String(binding.Bucket),
		Key:    aws.String(fullKey),
	})
	if err != nil {
		writeFileLibraryError(w, http.StatusNotFound, "object_not_found", sanitizeS3Error(err))
		return
	}
	defer obj.Body.Close()

	ct := strings.TrimSpace(aws.ToString(obj.ContentType))
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if obj.ContentLength != nil && *obj.ContentLength >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(*obj.ContentLength, 10))
	}
	if et := strings.TrimSpace(aws.ToString(obj.ETag)); et != "" {
		w.Header().Set("ETag", et)
	}
	forceDownload := q.Get("download") == "1" || q.Get("download") == "true" || isUnsafeInlineContentType(ct)
	if forceDownload {
		filename := sanitizeDownloadFilename(path.Base(relPath))
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	}
	f.recordAudit(auth, cluster, instance, ActionRead, fmt.Sprintf("file-library download relay path=%s download=%t", relPath, forceDownload), "success", "")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, obj.Body)
}

func (f *fileLibraryHTTPHandler) handleUploadComplete(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	var body struct {
		Cluster  string `json:"cluster"`
		Instance string `json:"instance"`
		Path     string `json:"path"`
		UploadID string `json:"upload_id"`
		Parts    []struct {
			PartNumber int32  `json:"part_number"`
			ETag       string `json:"etag"`
		} `json:"parts"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 512*1024)).Decode(&body); err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_json", "请求体格式无效")
		return
	}
	cluster, instance, ok := f.authorizeTarget(w, auth, body.Cluster, body.Instance)
	if !ok {
		return
	}
	relPath, err := normalizeFileLibraryObjectPath(body.Path)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_path", err.Error())
		return
	}
	uploadID := strings.TrimSpace(body.UploadID)
	if uploadID == "" {
		writeFileLibraryError(w, http.StatusBadRequest, "upload_id_required", "upload_id 不能为空")
		return
	}
	binding, _, serverClient, _, err := f.loadBoundClients(r.Context(), auth, cluster, instance)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "oss_unavailable", err.Error())
		return
	}
	fullKey := joinS3Key(binding.Prefix, relPath)

	completedParts := make([]s3types.CompletedPart, 0, len(body.Parts))
	needServerETags := len(body.Parts) == 0
	for _, p := range body.Parts {
		et := strings.TrimSpace(p.ETag)
		if p.PartNumber <= 0 || et == "" {
			needServerETags = true
			break
		}
		completedParts = append(completedParts, s3types.CompletedPart{
			PartNumber: aws.Int32(p.PartNumber),
			ETag:       aws.String(et),
		})
	}
	if needServerETags {
		// Reverse-proxy CORS fallback: fetch authoritative ETags from S3 ListParts.
		serverParts, lErr := listAllMultipartParts(r.Context(), serverClient, binding.Bucket, fullKey, uploadID)
		if lErr != nil {
			writeFileLibraryError(w, http.StatusBadGateway, "list_parts_failed", sanitizeS3Error(lErr))
			return
		}
		if len(serverParts) == 0 {
			writeFileLibraryError(w, http.StatusBadRequest, "no_uploaded_parts", "未检测到已上传的分片")
			return
		}
		completedParts = serverParts
	}
	sort.Slice(completedParts, func(i, j int) bool {
		return aws.ToInt32(completedParts[i].PartNumber) < aws.ToInt32(completedParts[j].PartNumber)
	})

	done, err := serverClient.CompleteMultipartUpload(r.Context(), &s3.CompleteMultipartUploadInput{
		Bucket:   aws.String(binding.Bucket),
		Key:      aws.String(fullKey),
		UploadId: aws.String(uploadID),
		MultipartUpload: &s3types.CompletedMultipartUpload{
			Parts: completedParts,
		},
	})
	if err != nil {
		f.recordAudit(auth, cluster, instance, ActionWrite, "file-library upload complete path="+relPath, "error", sanitizeS3Error(err))
		writeFileLibraryError(w, http.StatusBadGateway, "multipart_complete_failed", sanitizeS3Error(err))
		return
	}
	f.recordAudit(auth, cluster, instance, ActionWrite, "file-library upload complete path="+relPath, "success", "")
	writeFileLibraryJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"bucket": binding.Bucket,
		"key":    fullKey,
		"path":   relPath,
		"etag":   strings.Trim(aws.ToString(done.ETag), `"`),
	})
}

func (f *fileLibraryHTTPHandler) handleUploadAbort(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	var body struct {
		Cluster  string `json:"cluster"`
		Instance string `json:"instance"`
		Path     string `json:"path"`
		UploadID string `json:"upload_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_json", "请求体格式无效")
		return
	}
	cluster, instance, ok := f.authorizeTarget(w, auth, body.Cluster, body.Instance)
	if !ok {
		return
	}
	relPath, err := normalizeFileLibraryObjectPath(body.Path)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_path", err.Error())
		return
	}
	uploadID := strings.TrimSpace(body.UploadID)
	if uploadID == "" {
		writeFileLibraryError(w, http.StatusBadRequest, "upload_id_required", "upload_id 不能为空")
		return
	}
	binding, _, serverClient, _, err := f.loadBoundClients(r.Context(), auth, cluster, instance)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "oss_unavailable", err.Error())
		return
	}
	fullKey := joinS3Key(binding.Prefix, relPath)
	_, err = serverClient.AbortMultipartUpload(r.Context(), &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(binding.Bucket),
		Key:      aws.String(fullKey),
		UploadId: aws.String(uploadID),
	})
	if err != nil {
		writeFileLibraryError(w, http.StatusBadGateway, "multipart_abort_failed", sanitizeS3Error(err))
		return
	}
	writeFileLibraryJSON(w, http.StatusOK, map[string]any{"aborted": true})
}

func (f *fileLibraryHTTPHandler) handlePresignGet(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	var body struct {
		Cluster    string `json:"cluster"`
		Instance   string `json:"instance"`
		Path       string `json:"path"`
		Download   bool   `json:"download"`
		InlineText bool   `json:"inline_text"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_json", "请求体格式无效")
		return
	}
	cluster, instance, ok := f.authorizeTarget(w, auth, body.Cluster, body.Instance)
	if !ok {
		return
	}
	relPath, err := normalizeFileLibraryObjectPath(body.Path)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_path", err.Error())
		return
	}
	binding, _, serverClient, publicClient, err := f.loadBoundClients(r.Context(), auth, cluster, instance)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "oss_unavailable", err.Error())
		return
	}
	fullKey := joinS3Key(binding.Prefix, relPath)
	head, err := serverClient.HeadObject(r.Context(), &s3.HeadObjectInput{
		Bucket: aws.String(binding.Bucket),
		Key:    aws.String(fullKey),
	})
	if err != nil {
		writeFileLibraryError(w, http.StatusNotFound, "object_not_found", sanitizeS3Error(err))
		return
	}
	size := aws.ToInt64(head.ContentLength)
	etag := strings.Trim(aws.ToString(head.ETag), `"`)
	contentType := aws.ToString(head.ContentType)

	input := &s3.GetObjectInput{
		Bucket: aws.String(binding.Bucket),
		Key:    aws.String(fullKey),
	}
	if body.Download {
		filename := sanitizeDownloadFilename(path.Base(relPath))
		input.ResponseContentDisposition = aws.String(fmt.Sprintf(`attachment; filename="%s"`, filename))
	}
	presigner := s3.NewPresignClient(publicClient)
	signed, err := presigner.PresignGetObject(r.Context(), input, s3.WithPresignExpires(fileLibraryPresignGetTTL))
	if err != nil {
		writeFileLibraryError(w, http.StatusBadGateway, "presign_get_failed", sanitizeS3Error(err))
		return
	}

	resp := map[string]any{
		"url":          signed.URL,
		"bucket":       binding.Bucket,
		"key":          fullKey,
		"path":         relPath,
		"size":         size,
		"etag":         etag,
		"content_type": contentType,
	}
	if body.InlineText {
		if size > fileLibraryMaxTextReadBytes {
			writeFileLibraryError(w, http.StatusBadRequest, "text_too_large", "文本超过 1 MiB 在线编辑上限，请直接下载查看")
			return
		}
		obj, gErr := serverClient.GetObject(r.Context(), &s3.GetObjectInput{
			Bucket: aws.String(binding.Bucket),
			Key:    aws.String(fullKey),
		})
		if gErr != nil {
			writeFileLibraryError(w, http.StatusBadGateway, "object_read_failed", sanitizeS3Error(gErr))
			return
		}
		defer obj.Body.Close()
		data, rErr := io.ReadAll(io.LimitReader(obj.Body, fileLibraryMaxTextReadBytes+1))
		if rErr != nil {
			writeFileLibraryError(w, http.StatusBadGateway, "object_read_failed", redactSecretText(rErr.Error()))
			return
		}
		if !looksLikeText(data) {
			writeFileLibraryError(w, http.StatusBadRequest, "binary_file", "该文件为二进制内容，无法文本编辑")
			return
		}
		resp["text"] = string(data)
	}
	f.recordAudit(auth, cluster, instance, ActionRead, fmt.Sprintf("file-library presign-get path=%s inline=%t download=%t", relPath, body.InlineText, body.Download), "success", "")
	writeFileLibraryJSON(w, http.StatusOK, resp)
}

func (f *fileLibraryHTTPHandler) handleObjectAction(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	var body struct {
		Cluster  string `json:"cluster"`
		Instance string `json:"instance"`
		Op       string `json:"op"`
		Path     string `json:"path"`
		NewPath  string `json:"new_path"`
		Content  string `json:"content"`
		IsDir    bool   `json:"is_dir"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, fileLibraryMaxTextReadBytes+64*1024)).Decode(&body); err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_json", "请求体格式无效")
		return
	}
	cluster, instance, ok := f.authorizeTarget(w, auth, body.Cluster, body.Instance)
	if !ok {
		return
	}
	binding, _, serverClient, _, err := f.loadBoundClients(r.Context(), auth, cluster, instance)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "oss_unavailable", err.Error())
		return
	}

	op := strings.ToLower(strings.TrimSpace(body.Op))
	switch op {
	case "mkdir":
		relDir, err := normalizeFileLibraryPrefix(body.Path)
		if err != nil || relDir == "" {
			writeFileLibraryError(w, http.StatusBadRequest, "invalid_path", "目录路径无效")
			return
		}
		markerKey := joinS3Key(binding.Prefix, relDir+"/"+fileLibraryDirMarkerName)
		_, err = serverClient.PutObject(r.Context(), &s3.PutObjectInput{
			Bucket:      aws.String(binding.Bucket),
			Key:         aws.String(markerKey),
			Body:        bytes.NewReader(nil),
			ContentType: aws.String("application/x-directory"),
		})
		if err != nil {
			writeFileLibraryError(w, http.StatusBadGateway, "mkdir_failed", sanitizeS3Error(err))
			return
		}
		f.recordAudit(auth, cluster, instance, ActionWrite, "file-library mkdir path="+relDir, "success", "")
		writeFileLibraryJSON(w, http.StatusOK, map[string]any{"ok": true, "path": relDir})

	case "write_text":
		relPath, err := normalizeFileLibraryObjectPath(body.Path)
		if err != nil {
			writeFileLibraryError(w, http.StatusBadRequest, "invalid_path", err.Error())
			return
		}
		data := []byte(body.Content)
		if int64(len(data)) > fileLibraryMaxTextReadBytes {
			writeFileLibraryError(w, http.StatusBadRequest, "text_too_large", "在线文本写入不能超过 1 MiB")
			return
		}
		fullKey := joinS3Key(binding.Prefix, relPath)
		out, err := serverClient.PutObject(r.Context(), &s3.PutObjectInput{
			Bucket:      aws.String(binding.Bucket),
			Key:         aws.String(fullKey),
			Body:        bytes.NewReader(data),
			ContentType: aws.String("text/plain; charset=utf-8"),
		})
		if err != nil {
			writeFileLibraryError(w, http.StatusBadGateway, "write_failed", sanitizeS3Error(err))
			return
		}
		f.recordAudit(auth, cluster, instance, ActionWrite, "file-library write_text path="+relPath, "success", "")
		writeFileLibraryJSON(w, http.StatusOK, map[string]any{
			"ok":   true,
			"path": relPath,
			"size": len(data),
			"etag": strings.Trim(aws.ToString(out.ETag), `"`),
		})

	case "rename":
		srcRel, err := normalizeFileLibraryObjectPath(body.Path)
		if err != nil {
			writeFileLibraryError(w, http.StatusBadRequest, "invalid_path", err.Error())
			return
		}
		dstRel, err := normalizeFileLibraryObjectPath(body.NewPath)
		if err != nil {
			writeFileLibraryError(w, http.StatusBadRequest, "invalid_new_path", err.Error())
			return
		}
		srcKey := joinS3Key(binding.Prefix, srcRel)
		dstKey := joinS3Key(binding.Prefix, dstRel)
		if body.IsDir {
			if err := moveS3Prefix(r.Context(), serverClient, binding.Bucket, srcKey+"/", dstKey+"/"); err != nil {
				writeFileLibraryError(w, http.StatusBadGateway, "rename_failed", sanitizeS3Error(err))
				return
			}
		} else {
			copySource := url.PathEscape(binding.Bucket + "/" + srcKey)
			_, err = serverClient.CopyObject(r.Context(), &s3.CopyObjectInput{
				Bucket:     aws.String(binding.Bucket),
				Key:        aws.String(dstKey),
				CopySource: aws.String(copySource),
			})
			if err != nil {
				writeFileLibraryError(w, http.StatusBadGateway, "rename_failed", sanitizeS3Error(err))
				return
			}
			_, _ = serverClient.DeleteObject(r.Context(), &s3.DeleteObjectInput{
				Bucket: aws.String(binding.Bucket),
				Key:    aws.String(srcKey),
			})
		}
		f.recordAudit(auth, cluster, instance, ActionWrite, "file-library rename "+srcRel+" -> "+dstRel, "success", "")
		writeFileLibraryJSON(w, http.StatusOK, map[string]any{"ok": true, "path": dstRel})

	case "delete":
		relPath, err := normalizeFileLibraryObjectPath(body.Path)
		if err != nil {
			writeFileLibraryError(w, http.StatusBadRequest, "invalid_path", err.Error())
			return
		}
		fullKey := joinS3Key(binding.Prefix, relPath)
		if body.IsDir {
			if err := deleteS3Prefix(r.Context(), serverClient, binding.Bucket, fullKey+"/"); err != nil {
				writeFileLibraryError(w, http.StatusBadGateway, "delete_failed", sanitizeS3Error(err))
				return
			}
		} else {
			_, err = serverClient.DeleteObject(r.Context(), &s3.DeleteObjectInput{
				Bucket: aws.String(binding.Bucket),
				Key:    aws.String(fullKey),
			})
			if err != nil {
				writeFileLibraryError(w, http.StatusBadGateway, "delete_failed", sanitizeS3Error(err))
				return
			}
		}
		f.recordAudit(auth, cluster, instance, ActionWrite, "file-library delete path="+relPath, "success", "")
		writeFileLibraryJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_op", "不支持的对象操作")
	}
}

func (f *fileLibraryHTTPHandler) handleSyncToAgent(w http.ResponseWriter, r *http.Request, auth TokenAuth) {
	var body struct {
		Cluster   string `json:"cluster"`
		Instance  string `json:"instance"`
		Path      string `json:"path"`
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&body); err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_json", "请求体格式无效")
		return
	}
	cluster, instance, ok := f.authorizeTarget(w, auth, body.Cluster, body.Instance)
	if !ok {
		return
	}
	relPath, err := normalizeFileLibraryObjectPath(body.Path)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "invalid_path", err.Error())
		return
	}
	sessionID := strings.TrimSpace(body.SessionID)
	if sessionID == "" {
		sessionID = "fl-sync"
	}
	if err := validateSession(sessionID); err != nil {
		sessionID = "fl-sync"
	}

	binding, _, serverClient, _, err := f.loadBoundClients(r.Context(), auth, cluster, instance)
	if err != nil {
		writeFileLibraryError(w, http.StatusBadRequest, "oss_unavailable", err.Error())
		return
	}
	fullKey := joinS3Key(binding.Prefix, relPath)
	head, err := serverClient.HeadObject(r.Context(), &s3.HeadObjectInput{
		Bucket: aws.String(binding.Bucket),
		Key:    aws.String(fullKey),
	})
	if err != nil {
		writeFileLibraryError(w, http.StatusNotFound, "object_not_found", sanitizeS3Error(err))
		return
	}
	size := aws.ToInt64(head.ContentLength)
	etag := strings.Trim(aws.ToString(head.ETag), `"`)

	// Sign against serverClient (uses internal_endpoint over cluster LAN when configured; Agent never sees AK/SK).
	presigner := s3.NewPresignClient(serverClient)
	signed, err := presigner.PresignGetObject(r.Context(), &s3.GetObjectInput{
		Bucket: aws.String(binding.Bucket),
		Key:    aws.String(fullKey),
	}, s3.WithPresignExpires(fileLibraryInternalPullTTL))
	if err != nil {
		writeFileLibraryError(w, http.StatusBadGateway, "presign_pull_failed", sanitizeS3Error(err))
		return
	}

	rawOut, callErr := f.hub.RunInternalToolCall(r.Context(), cluster, instance, fileLibraryPullTool, map[string]any{
		"session_id":    sessionID,
		"url":           signed.URL,
		"relative_path": relPath,
		"expected_size": size,
		"expected_etag": etag,
	})
	if callErr != nil {
		safeErr := redactSecretText(callErr.Error())
		f.recordAudit(auth, cluster, instance, ActionPush, "file-library sync-to-agent path="+relPath, "error", safeErr)
		writeFileLibraryError(w, http.StatusBadGateway, "agent_sync_failed", safeErr)
		return
	}
	var pullRes fileLibraryPullResult
	if err := json.Unmarshal([]byte(strings.TrimSpace(rawOut)), &pullRes); err != nil {
		writeFileLibraryError(w, http.StatusBadGateway, "agent_sync_parse_failed", "Agent 返回同步结果异常")
		return
	}
	f.recordAudit(auth, cluster, instance, ActionPush, "file-library sync-to-agent path="+relPath, "success", "")
	writeFileLibraryJSON(w, http.StatusOK, pullRes)
}

func (f *fileLibraryHTTPHandler) recordAudit(auth TokenAuth, cluster, instance string, action GatewayAction, summary, status, errMsg string) {
	if f.hub == nil || f.hub.credentialStore == nil {
		return
	}
	auditID, err := f.hub.credentialStore.StartAudit(AuditEvent{
		Cluster:        cluster,
		Instance:       instance,
		Action:         action,
		CommandSummary: summary,
		StartedAt:      time.Now().UTC(),
	}.withAuth(auth))
	if err != nil {
		return
	}
	_ = f.hub.credentialStore.FinishAudit(auditID, AuditFinish{
		Status:  status,
		Error:   redactSecretText(errMsg),
		EndedAt: time.Now().UTC(),
	})
}

// ---------- Credential Resolution & S3 Client Construction ----------

func (f *fileLibraryHTTPHandler) resolveOSSCredential(auth TokenAuth, cluster, instance, credRef string) (fileLibraryOSSCredential, error) {
	if f.hub == nil || f.hub.credentialStore == nil {
		return fileLibraryOSSCredential{}, errors.New("credential_store_unavailable")
	}
	resolved, err := f.hub.credentialStore.AuthorizeCredentialUse(CredentialUseRequest{
		ActorID:    auth.UserID,
		Credential: credRef,
		Scope: CredentialGrantScope{
			Cluster:  cluster,
			Instance: instance,
			Use:      CredentialUseOpaqueSecret,
		},
	})
	if err != nil {
		return fileLibraryOSSCredential{}, fmt.Errorf("凭据 %q 不可用或未绑定到目标 %s/%s（请确保该 opaqueSecret 凭据已授权并激活）", credRef, cluster, instance)
	}
	if resolved.Resource.Type != CredentialTypeOpaque {
		return fileLibraryOSSCredential{}, fmt.Errorf("凭据 %q 必须是 opaqueSecret 类型", credRef)
	}
	payload, err := f.hub.credentialStore.ResolveCredentialPayload(resolved.Resource.ID, resolved.Version.ID)
	if err != nil {
		return fileLibraryOSSCredential{}, errors.New("credential_payload_unavailable")
	}
	defer clear(payload)
	return parseFileLibraryOSSCredential(payload)
}

func parseFileLibraryOSSCredential(payload []byte) (fileLibraryOSSCredential, error) {
	var envelope struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return fileLibraryOSSCredential{}, errors.New("凭据载荷 JSON 解析失败")
	}
	flat := make(map[string]string, len(envelope.Data))
	for k, v := range envelope.Data {
		flat[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if val := flat[k]; val != "" {
				return val
			}
		}
		return ""
	}
	cfg := fileLibraryOSSCredential{
		Endpoint:         strings.TrimRight(pick("endpoint", "s3_endpoint", "oss_endpoint"), "/"),
		InternalEndpoint: strings.TrimRight(pick("internal_endpoint", "s3_internal_endpoint", "oss_internal_endpoint"), "/"),
		Region:           pick("region", "s3_region", "oss_region"),
		AccessKeyID:      pick("access_key_id", "s3_access_key_id", "oss_access_key_id", "access_key"),
		SecretAccessKey:  pick("secret_access_key", "s3_secret_access_key", "oss_secret_access_key", "secret_key"),
		PathStyle:        true,
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if ps := strings.ToLower(pick("path_style", "s3_path_style", "use_path_style")); ps != "" {
		cfg.PathStyle = ps == "true" || ps == "1" || ps == "yes"
	}
	if cfg.Endpoint == "" {
		return fileLibraryOSSCredential{}, errors.New("凭据缺少 endpoint 字段（如 https://s3.example.com）")
	}
	parsed, err := url.Parse(cfg.Endpoint)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && !isLoopbackURL(parsed)) || isForbiddenMetadataOrLinkLocalHost(parsed.Hostname()) {
		return fileLibraryOSSCredential{}, errors.New("endpoint 必须是合法的 https:// 地址且不得指向元数据/链路本地地址")
	}
	if cfg.InternalEndpoint != "" {
		iparsed, iErr := url.Parse(cfg.InternalEndpoint)
		if iErr != nil || iparsed.Host == "" || (iparsed.Scheme != "http" && iparsed.Scheme != "https") || isForbiddenMetadataOrLinkLocalHost(iparsed.Hostname()) {
			return fileLibraryOSSCredential{}, errors.New("internal_endpoint 必须是合法的 http:// 或 https:// 地址且不得指向元数据/链路本地地址")
		}
	}
	if cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
		return fileLibraryOSSCredential{}, errors.New("凭据缺少 access_key_id 或 secret_access_key 字段")
	}
	return cfg, nil
}

func isLoopbackURL(u *url.URL) bool {
	if u.Scheme != "http" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

// isForbiddenMetadataOrLinkLocalHost blocks cloud metadata endpoints and
// link-local/unspecified IP ranges to prevent SSRF via object-store endpoints
// or presigned pull URLs.
func isForbiddenMetadataOrLinkLocalHost(rawHost string) bool {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(rawHost), "."))
	if host == "" {
		return true
	}
	switch host {
	case "metadata", "metadata.google.internal", "metadata.goog", "metadata.azure.internal", "instance-data", "100.100.100.200":
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	return addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsUnspecified() || addr.IsMulticast()
}

func isUnsafeInlineContentType(ct string) bool {
	media := strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
	switch media {
	case "text/html", "application/xhtml+xml", "image/svg+xml", "text/javascript", "application/javascript", "text/xml", "application/xml":
		return true
	default:
		return false
	}
}

func sanitizeDownloadFilename(name string) string {
	clean := strings.TrimSpace(name)
	replacer := strings.NewReplacer("\r", "_", "\n", "_", `"`, "_", ";", "_", "\\", "_", "/", "_")
	clean = replacer.Replace(clean)
	if clean == "" || clean == "." || clean == ".." {
		return "download"
	}
	return clean
}

func newFileLibraryS3Clients(ctx context.Context, cfg fileLibraryOSSCredential) (serverClient *s3.Client, publicClient *s3.Client, err error) {
	build := func(endpoint string) (*s3.Client, error) {
		awsCfg, lErr := awsconfig.LoadDefaultConfig(
			ctx,
			awsconfig.WithRegion(cfg.Region),
			awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, "")),
		)
		if lErr != nil {
			return nil, lErr
		}
		return s3.NewFromConfig(awsCfg, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(endpoint)
			o.UsePathStyle = cfg.PathStyle
			o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
			o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
		}), nil
	}
	publicClient, err = build(cfg.Endpoint)
	if err != nil {
		return nil, nil, err
	}
	if cfg.InternalEndpoint != "" && cfg.InternalEndpoint != cfg.Endpoint {
		serverClient, err = build(cfg.InternalEndpoint)
		if err != nil {
			return nil, nil, err
		}
		return serverClient, publicClient, nil
	}
	return publicClient, publicClient, nil
}

func ensureFileLibraryBucketReady(ctx context.Context, client *s3.Client, bucket string, autoCreate bool) error {
	_, err := client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucket)})
	if err == nil {
		return nil
	}
	if !autoCreate {
		return fmt.Errorf("Bucket %q 不可访问：%s", bucket, sanitizeS3Error(err))
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		code := apiErr.ErrorCode()
		if code != "NotFound" && code != "NoSuchBucket" && code != "404" {
			return fmt.Errorf("校验 Bucket %q 失败：%s", bucket, sanitizeS3Error(err))
		}
	}
	if _, cErr := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucket)}); cErr != nil {
		return fmt.Errorf("自动创建 Bucket %q 失败：%s", bucket, sanitizeS3Error(cErr))
	}
	return nil
}

// ---------- Catalog Persistence (inventory_resource_catalog, zero new tables) ----------

func (f *fileLibraryHTTPHandler) bindingCatalogID(cluster, instance string) string {
	return fmt.Sprintf("flbucket:%s/%s", cluster, instance)
}

func (f *fileLibraryHTTPHandler) loadBinding(ctx context.Context, cluster, instance string) (*fileLibraryBucketBinding, error) {
	store, ok := asMongoGatewayStore(f.hub.credentialStore)
	if !ok || store == nil || store.database == nil {
		return nil, nil
	}
	var doc mongoResourceCatalogDoc
	err := store.Collection("assets").FindOne(ctx, bson.D{
		{Key: "kind", Value: "inventory_resource_catalog"},
		{Key: "catalog.kind", Value: fileLibraryBucketCatalogKind},
		{Key: "catalog.cluster", Value: cluster},
		{Key: "catalog.instance", Value: instance},
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeFileLibraryBindingDoc(doc), nil
}

func decodeFileLibraryBindingDoc(doc mongoResourceCatalogDoc) *fileLibraryBucketBinding {
	var stored catalogStoredValues
	_ = json.Unmarshal([]byte(doc.Catalog.DetailsJSON), &stored)
	details := stored.Details
	if details == nil {
		details = map[string]string{}
	}
	attrs := stored.Attributes
	if attrs == nil {
		attrs = map[string]any{}
	}
	pathStyle := true
	if ps := strings.ToLower(details["path_style"]); ps != "" {
		pathStyle = ps == "true" || ps == "1"
	}
	maxBytes := fileLibraryDefaultMaxUploadBytes
	switch v := attrs["max_upload_bytes"].(type) {
	case float64:
		if int64(v) > 0 {
			maxBytes = int64(v)
		}
	case int64:
		if v > 0 {
			maxBytes = v
		}
	case string:
		if parsed, err := strconv.ParseInt(v, 10, 64); err == nil && parsed > 0 {
			maxBytes = parsed
		}
	}
	autoCreate := true
	if b, ok := attrs["auto_create_bucket"].(bool); ok {
		autoCreate = b
	}
	return &fileLibraryBucketBinding{
		ID:               doc.Catalog.ID,
		Cluster:          doc.Catalog.Cluster,
		Instance:         doc.Catalog.Instance,
		Bucket:           details["bucket"],
		Prefix:           details["prefix"],
		CredentialRef:    details["credential_ref"],
		Endpoint:         details["endpoint"],
		PathStyle:        pathStyle,
		MaxUploadBytes:   maxBytes,
		AutoCreateBucket: autoCreate,
		UpdatedAt:        doc.UpdatedAt,
	}
}

func (f *fileLibraryHTTPHandler) saveBinding(ctx context.Context, actorID string, binding fileLibraryBucketBinding) (*fileLibraryBucketBinding, error) {
	store, ok := asMongoGatewayStore(f.hub.credentialStore)
	if !ok || store == nil || store.database == nil {
		return nil, errors.New("mongodb_store_unavailable")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	id := f.bindingCatalogID(binding.Cluster, binding.Instance)
	stored := catalogStoredValues{
		Details: map[string]string{
			"bucket":         binding.Bucket,
			"prefix":         binding.Prefix,
			"credential_ref": binding.CredentialRef,
			"endpoint":       binding.Endpoint,
			"path_style":     strconv.FormatBool(binding.PathStyle),
		},
		Attributes: map[string]any{
			"max_upload_bytes":   binding.MaxUploadBytes,
			"auto_create_bucket": binding.AutoCreateBucket,
		},
	}
	rawJSON, err := json.Marshal(stored)
	if err != nil {
		return nil, err
	}
	doc := mongoResourceCatalogDoc{
		ID:        "inventory_resource_catalog:" + id,
		Kind:      "inventory_resource_catalog",
		Status:    "active",
		UpdatedAt: now,
		Target:    mongoResourceCatalogTarget{Cluster: binding.Cluster, Instance: binding.Instance},
		Catalog: mongoResourceCatalogRecord{
			ID:          id,
			Kind:        fileLibraryBucketCatalogKind,
			Cluster:     binding.Cluster,
			Instance:    binding.Instance,
			CreatedBy:   actorID,
			Name:        binding.Bucket,
			DetailsJSON: string(rawJSON),
			IdentityKey: id,
			Revision:    1,
		},
	}
	_, err = store.Collection("assets").ReplaceOne(
		ctx,
		bson.D{{Key: "_id", Value: doc.ID}},
		doc,
		options.Replace().SetUpsert(true),
	)
	if err != nil {
		return nil, err
	}
	binding.ID = id
	binding.UpdatedAt = now
	return &binding, nil
}

func (f *fileLibraryHTTPHandler) deleteBinding(ctx context.Context, cluster, instance string) error {
	store, ok := asMongoGatewayStore(f.hub.credentialStore)
	if !ok || store == nil || store.database == nil {
		return errors.New("mongodb_store_unavailable")
	}
	_, err := store.Collection("assets").DeleteMany(ctx, bson.D{
		{Key: "kind", Value: "inventory_resource_catalog"},
		{Key: "catalog.kind", Value: fileLibraryBucketCatalogKind},
		{Key: "catalog.cluster", Value: cluster},
		{Key: "catalog.instance", Value: instance},
	})
	return err
}

// ---------- S3 Multipart, Prefix & Path Helpers ----------

func planFileLibraryMultipart(totalBytes, partSize int64) (int32, int64, error) {
	if totalBytes <= 0 {
		return 0, 0, errors.New("multipart requires positive file size")
	}
	if partSize < 5<<20 {
		partSize = 5 << 20
	}
	parts := (totalBytes + partSize - 1) / partSize
	if parts > 10000 {
		partSize = (totalBytes + 9999) / 10000
		parts = (totalBytes + partSize - 1) / partSize
	}
	if parts < 1 || parts > 10000 {
		return 0, 0, errors.New("multipart part count out of S3 bounds")
	}
	return int32(parts), partSize, nil
}

func listAllMultipartParts(ctx context.Context, client *s3.Client, bucket, key, uploadID string) ([]s3types.CompletedPart, error) {
	parts := make([]s3types.CompletedPart, 0)
	var marker *string
	for {
		out, err := client.ListParts(ctx, &s3.ListPartsInput{
			Bucket:           aws.String(bucket),
			Key:              aws.String(key),
			UploadId:         aws.String(uploadID),
			PartNumberMarker: marker,
		})
		if err != nil {
			return nil, err
		}
		for _, p := range out.Parts {
			parts = append(parts, s3types.CompletedPart{
				PartNumber: p.PartNumber,
				ETag:       p.ETag,
			})
		}
		if !aws.ToBool(out.IsTruncated) || out.NextPartNumberMarker == nil {
			break
		}
		marker = out.NextPartNumberMarker
	}
	return parts, nil
}

func deleteS3Prefix(ctx context.Context, client *s3.Client, bucket, prefix string) error {
	var token *string
	for {
		out, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(bucket),
			Prefix:            aws.String(prefix),
			ContinuationToken: token,
		})
		if err != nil {
			return err
		}
		if len(out.Contents) > 0 {
			objs := make([]s3types.ObjectIdentifier, 0, len(out.Contents))
			for _, o := range out.Contents {
				objs = append(objs, s3types.ObjectIdentifier{Key: o.Key})
			}
			_, dErr := client.DeleteObjects(ctx, &s3.DeleteObjectsInput{
				Bucket: aws.String(bucket),
				Delete: &s3types.Delete{Objects: objs, Quiet: aws.Bool(true)},
			})
			if dErr != nil {
				return dErr
			}
		}
		if !aws.ToBool(out.IsTruncated) {
			break
		}
		token = out.NextContinuationToken
	}
	return nil
}

func moveS3Prefix(ctx context.Context, client *s3.Client, bucket, srcPrefix, dstPrefix string) error {
	var token *string
	for {
		out, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(bucket),
			Prefix:            aws.String(srcPrefix),
			ContinuationToken: token,
		})
		if err != nil {
			return err
		}
		for _, o := range out.Contents {
			srcKey := aws.ToString(o.Key)
			dstKey := dstPrefix + strings.TrimPrefix(srcKey, srcPrefix)
			copySource := url.PathEscape(bucket + "/" + srcKey)
			if _, cErr := client.CopyObject(ctx, &s3.CopyObjectInput{
				Bucket:     aws.String(bucket),
				Key:        aws.String(dstKey),
				CopySource: aws.String(copySource),
			}); cErr != nil {
				return cErr
			}
			if _, dErr := client.DeleteObject(ctx, &s3.DeleteObjectInput{
				Bucket: aws.String(bucket),
				Key:    aws.String(srcKey),
			}); dErr != nil {
				return dErr
			}
		}
		if !aws.ToBool(out.IsTruncated) {
			break
		}
		token = out.NextContinuationToken
	}
	return nil
}

func normalizeFileLibraryPrefix(raw string) (string, error) {
	trimmed := strings.Trim(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", nil
	}
	if strings.Contains(trimmed, "\x00") || strings.Contains(trimmed, "\\") {
		return "", errors.New("路径包含非法字符")
	}
	parts := strings.Split(trimmed, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.New("路径不允许包含空段、. 或 ..")
		}
	}
	return strings.Join(parts, "/"), nil
}

func normalizeFileLibraryObjectPath(raw string) (string, error) {
	norm, err := normalizeFileLibraryPrefix(raw)
	if err != nil {
		return "", err
	}
	if norm == "" {
		return "", errors.New("文件路径不能为空")
	}
	return norm, nil
}

func joinS3Key(prefix, rel string) string {
	p := strings.Trim(prefix, "/")
	r := strings.Trim(rel, "/")
	if p == "" {
		return r
	}
	if r == "" {
		return p
	}
	return p + "/" + r
}

func sanitizeS3Error(err error) string {
	if err == nil {
		return ""
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return redactSecretText(fmt.Sprintf("%s: %s", apiErr.ErrorCode(), apiErr.ErrorMessage()))
	}
	return redactSecretText(err.Error())
}
