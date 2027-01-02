package agentserver

import (
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var AssetLabel = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._()（）/-]{0,79}$`)

var hostPart = regexp.MustCompile("^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$")

var gitBranchPart = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$")

func CatalogGitBranch(s string) bool {
	if !gitBranchPart.MatchString(s) {
		return false
	}
	if strings.Contains(s, "..") || strings.Contains(s, "@{") || strings.Contains(s, "//") ||
		strings.HasSuffix(s, "/") || strings.HasSuffix(s, ".") || strings.HasSuffix(s, ".lock") {
		return false
	}
	return true
}

func NormalizeRepositoryURL(raw string) (string, bool) {
	if raw == "" || len(raw) > 253 || strings.TrimSpace(raw) != raw || !InventoryMetadata(raw) {
		return "", false
	}
	if CredentialScalarContainsInlineMaterial(raw) || strings.ContainsAny(raw, " \t\r\n?#@\\") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	host := u.Host
	port := ""
	if strings.Contains(host, ":") {
		h, p, err := net.SplitHostPort(host)
		if err != nil || !CatalogPort(p) {
			return "", false
		}
		host, port = h, p
	}
	if !CatalogHost(host) {
		return "", false
	}
	cleanPath := strings.TrimSuffix(u.Path, "/")
	if cleanPath == "" || !strings.HasPrefix(cleanPath, "/") || strings.Contains(cleanPath, "//") {
		return "", false
	}
	for _, seg := range strings.Split(strings.TrimPrefix(cleanPath, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	canonicalHost := strings.ToLower(host)
	if port != "" {
		canonicalHost += ":" + port
	}
	canonicalPath := strings.TrimSuffix(cleanPath, ".git")
	if canonicalPath == "" || canonicalPath == "/" {
		return "", false
	}
	return "https://" + canonicalHost + canonicalPath, true
}

func CatalogHost(s string) bool {
	if net.ParseIP(s) != nil {
		return true
	}
	if s == "" || len(s) > 253 {
		return false
	}
	for _, v := range strings.Split(s, ".") {
		if !hostPart.MatchString(v) {
			return false
		}
	}
	return true
}

func CatalogPort(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n > 0 && n <= 65535 && strconv.Itoa(n) == s
}
