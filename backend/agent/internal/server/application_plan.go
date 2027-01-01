package server

import (
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strings"
)

const applicationPlanAction = "application-plan"

// The Gateway and Agent images ship the same instructions. Never substitute the
// terminal command-generation prompt when the deployment Skill is unavailable.
func applicationPlanPrompt() (string, bool) {
	raw, err := os.ReadFile("skills/agent/app-deploy/SKILL.md")
	if err != nil {
		return "", false
	}
	md := strings.ReplaceAll(string(raw), "\r\n", "\n")
	name, description := parseSkillFrontmatter(md)
	_, body, ok := strings.Cut(md, "\n---\n")
	if !ok || name != "app-deploy" || description == "" || !strings.Contains(body, "## 应用部署草稿模式") {
		return "", false
	}
	return "当前处于应用部署草稿模式。只返回草稿字段。\n" + body, true
}

var (
	planSensitive = regexp.MustCompile(`(?i)(密码|口令|私钥|密钥|令牌|password|passwd|token|secret|api[_-]?key|authorization|cookie)\s*["']?\s*([:：=]|\s+|是|为)\s*\S`)
	planSignals   = map[string]*regexp.Regexp{
		"helm":     regexp.MustCompile(`(?i)\bhelm\b`),
		"compose":  regexp.MustCompile(`(?i)\bcompose\b`),
		"deploy":   regexp.MustCompile(`(?i)部署|发布|上线|升级|更新|\bdeploy\b`),
		"rollback": regexp.MustCompile(`(?i)回滚|回退|\brollback\b`),
	}
	planValue           = regexp.MustCompile(`^[a-zA-Z0-9_./:@-]+$`)
	planReleaseLabel    = regexp.MustCompile(`(?i)\brelease\b|发行名|发布名|发布实例`)
	planNamespaceLabel  = regexp.MustCompile(`(?i)命名空间|项目|\b(namespace|project|ns)\b`)
	planWorkloadLabel   = regexp.MustCompile(`(?i)工作负载|服务名?|\b(workload|deployment|service)\b`)
	planDomainLabel     = regexp.MustCompile(`(?i)域名|网站|访问地址|\b(domain|hostname)\b`)
	planCredentialLabel = regexp.MustCompile(`(?i)凭据|\bcredential(?:s|_refs)?\b`)
	planCredentials     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*(?:[ ,]+[a-z0-9][a-z0-9-]*)*$`)
)

func sensitiveApplicationPlan(text string) bool {
	return planSensitive.MatchString(text) || credentialScalarContainsInlineMaterial(text) || redactSecretText(text) != text
}

// Both model drafts and reviewed plans must be flat objects with unique keys.
func decodeApplicationFields(raw string) (map[string]string, bool) {
	dec := json.NewDecoder(strings.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	plan := map[string]string{}
	for dec.More() {
		k, err := dec.Token()
		key, ok := k.(string)
		var value string
		if err != nil || !ok || plan[key] != "" || dec.Decode(&value) != nil || value == "" || len(value) > 1024 || sensitiveApplicationPlan(value) {
			return nil, false
		}
		plan[key] = value
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return plan, true
}

// A valid empty draft requests clarification from the user.
func parseApplicationPlan(question, raw string) (map[string]string, bool) {
	plan, ok := decodeApplicationFields(raw)
	if !ok {
		return nil, false
	}
	for key, value := range plan {
		if !applicationPlanFact(key, value, question) {
			return nil, false
		}
	}
	if plan["action"] == "deploy" && plan["revision"] != "" ||
		plan["action"] == "rollback" && (plan["chart"] != "" || plan["values"] != "") ||
		plan["runtime"] == "helm" && plan["directory"] != "" ||
		plan["runtime"] == "compose" && (plan["release"] != "" || plan["chart"] != "" || plan["values"] != "" || plan["revision"] != "") {
		return nil, false
	}
	return plan, true
}

func applicationPlanFact(key, value, question string) bool {
	switch key {
	case "runtime":
		return (value == "helm" || value == "compose") && planSignals[value].MatchString(question)
	case "action":
		return (value == "deploy" || value == "rollback") && planSignals[value].MatchString(question)
	case "credentials":
		names := strings.Fields(strings.ReplaceAll(value, ",", " "))
		if !planCredentialLabel.MatchString(question) || !planCredentials.MatchString(value) || validateExplicitCredentialNames(names) != nil {
			return false
		}
	case "version":
		if !appImage.MatchString(value) || strings.HasSuffix(value, ":latest") {
			return false
		}
	case "revision":
		if !appRevision.MatchString(value) {
			return false
		}
	case "chart", "values":
		if !appAsset(value) {
			return false
		}
	case "release":
		if !planReleaseLabel.MatchString(question) || !appLabel.MatchString(value) {
			return false
		}
	case "namespace":
		if !planNamespaceLabel.MatchString(question) || !appProject.MatchString(value) {
			return false
		}
	case "workload":
		if !planWorkloadLabel.MatchString(question) || !appService.MatchString(value) {
			return false
		}
	case "domain":
		if !planDomainLabel.MatchString(question) || !strings.Contains(value, ".") || !appDNSName(value) {
			return false
		}
	case "directory":
		if !planValue.MatchString(value) || !strings.HasPrefix(value, "/") {
			return false
		}
	default:
		return false
	}
	// Do not turn part of an image, URL or directory into a separate field.
	return regexp.MustCompile(`(^|[^a-zA-Z0-9_./@-])` + regexp.QuoteMeta(value) + `($|[^a-zA-Z0-9_./:@-])`).MatchString(question)
}
