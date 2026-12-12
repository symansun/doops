package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxControlPlaneResponseBytes = 8 << 20

const assetUsage = `Usage:
  doops asset system <list|get|create|delete|website-add|website-remove> [flags]
  doops asset catalog <list|create|update|delete> [flags]

Manage DoOps control-plane assets (business systems, website probe targets, and
resource catalog entries). Control-plane HTTP calls reuse your Gateway login and
do not consume -session. All mutations support --dry-run, enforce expected_revision
optimistic locking, and verify the updated state via read-after-write.

Run "doops asset system -h" or "doops asset catalog -h" for subcommand flags.
`

func runAssetCommand(args []string, servers []Server, configErr error, out io.Writer) error {
	if len(args) == 0 || isHelpArg(args[0]) {
		_, err := fmt.Fprint(out, assetUsage)
		return err
	}
	switch args[0] {
	case "system", "systems":
		return runAssetSystemCommand(args[1:], servers, configErr, out)
	case "catalog":
		return runAssetCatalogCommand(args[1:], servers, configErr, out)
	default:
		return fmt.Errorf("unknown asset subcommand %q (expected system or catalog)", args[0])
	}
}

func isHelpArg(arg string) bool {
	switch strings.TrimSpace(arg) {
	case "-h", "--help", "help":
		return true
	default:
		return false
	}
}

func gatewayControlPlaneRequest(method, gateway, token, endpoint string, query url.Values, body []byte) ([]byte, error) {
	requestURL, err := gatewayURLWithPath(gateway, endpoint, query)
	if err != nil {
		return nil, err
	}
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, requestURL, bodyReader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token = strings.TrimSpace(token); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxControlPlaneResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(respBody) > maxControlPlaneResponseBytes {
		return nil, fmt.Errorf("gateway %s response exceeds %d bytes", endpoint, maxControlPlaneResponseBytes)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, decodeGatewayHTTPError("gateway "+endpoint, resp, respBody)
	}
	return respBody, nil
}

func writeJSONOutput(out io.Writer, value any) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

func parseBoundTarget(raw string) (cluster, instance string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", nil
	}
	c, i, ok := strings.Cut(raw, "/")
	c = strings.TrimSpace(c)
	i = strings.TrimSpace(i)
	if !ok || c == "" || i == "" || strings.Contains(i, "/") {
		return "", "", fmt.Errorf("--bound-target must be in <cluster>/<instance> form, got %q", raw)
	}
	return c, i, nil
}

type normalizedWebsiteURL struct {
	Scheme    string
	Domain    string
	Path      string
	Canonical string
}

// normalizeWebsiteURL aligns with Gateway's websiteCanonicalIdentity:
// lower(scheme)://lower(host) + path (default "/"), rejecting credentials, query strings, and fragments.
func normalizeWebsiteURL(raw string) (normalizedWebsiteURL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return normalizedWebsiteURL{}, fmt.Errorf("url must not be empty")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return normalizedWebsiteURL{}, fmt.Errorf("invalid url %q: %w", raw, err)
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return normalizedWebsiteURL{}, fmt.Errorf("url scheme must be http or https, got %q", raw)
	}
	if parsed.User != nil {
		return normalizedWebsiteURL{}, fmt.Errorf("url must not contain embedded credentials")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return normalizedWebsiteURL{}, fmt.Errorf("url must not contain query string or fragment")
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	if host == "" {
		return normalizedWebsiteURL{}, fmt.Errorf("url host must not be empty")
	}
	if parsed.Port() != "" {
		return normalizedWebsiteURL{}, fmt.Errorf("url host must not include a port (%q); Gateway website catalog stores domain without port", parsed.Host)
	}
	p := strings.TrimSpace(parsed.Path)
	if p == "" {
		p = "/"
	}
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return normalizedWebsiteURL{}, fmt.Errorf("invalid url path %q", p)
	}
	return normalizedWebsiteURL{
		Scheme:    scheme,
		Domain:    host,
		Path:      p,
		Canonical: scheme + "://" + host + p,
	}, nil
}

func canonicalWebsiteIdentity(scheme, domain, path string) string {
	p := strings.TrimSpace(path)
	if p == "" {
		p = "/"
	}
	return strings.ToLower(strings.TrimSpace(scheme)) + "://" + strings.ToLower(strings.TrimSpace(domain)) + p
}

func parseKeyValuePairs(pairs []string) (map[string]string, error) {
	out := make(map[string]string, len(pairs))
	for _, entry := range pairs {
		k, v, ok := strings.Cut(entry, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("invalid key=value pair %q", entry)
		}
		out[k] = strings.TrimSpace(v)
	}
	return out, nil
}
