package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
)

type webMode string

const (
	webModeCheck webMode = "check"
	webModePlan  webMode = "plan"
	webModeApply webMode = "apply"
)

func runWebCommand(args []string, sessionName string, servers []Server, configErr error, ss *SessionStore, verbose bool) error {
	flags := flag.NewFlagSet("web", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "Usage: doops [-session <s>] web --target <t> [--mode check|plan|apply] --request '<req>' [flags]")
		fmt.Fprintln(flags.Output(), "Note: Cloud AI Skill session (nginx-ops via doops_agent_prompt), not a deterministic local/plugin script.")
		fmt.Fprintln(flags.Output(), "\nFlags:")
		flags.PrintDefaults()
	}
	target := flags.String("target", "", "Configured Gateway target")
	request := flags.String("request", "", "Website deployment or Nginx operation in natural language")
	mode := flags.String("mode", string(webModeCheck), "Website mode: check, plan, or apply")
	site := flags.String("site", "", "Optional site name or identifier")
	dist := flags.String("dist", "", "Optional static/SPA dist directory path on the target or session workspace")
	upstream := flags.String("upstream", "", "Optional reverse-proxy upstream URL, e.g. http://127.0.0.1:8080")
	domain := flags.String("domain", "", "Optional site domain, e.g. app.example.com")
	httpsMode := flags.String("https", "", "Optional HTTPS mode: auto (ACME/certbot), existing, or off")
	runtimeMode := flags.String("runtime", "auto", "Nginx runtime preference: auto, host, docker, or k8s")
	subSession := flags.String("session", "", "Session ID (can also be set before subcommand)")
	var credentialRefs stringListFlag
	flags.Var(&credentialRefs, "credential", "Managed credential resource name; repeatable and only valid with --mode apply")
	if helpShown, err := parseFlagSetWithHelp(flags, args, os.Stdout); err != nil {
		return err
	} else if helpShown {
		return nil
	}
	if err := checkTrailingFlags("web", args, flags, false, nil); err != nil {
		return err
	}
	if *subSession != "" && sessionName == "" {
		sessionName = *subSession
	}
	if strings.TrimSpace(*target) == "" {
		return &exitCodeError{code: 2, err: fmt.Errorf("--target 必传，请指定 Gateway target")}
	}
	if strings.TrimSpace(*request) == "" {
		positional := strings.TrimSpace(strings.Join(flags.Args(), " "))
		if positional != "" {
			*request = positional
		}
	}
	if strings.TrimSpace(*request) == "" {
		return &exitCodeError{code: 2, err: fmt.Errorf("%s", withNext("web needs --request", "doops web --target "+*target+" --mode check --request '<site>'"))}
	}
	parsedMode, err := parseWebMode(*mode)
	if err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(*runtimeMode)) {
	case "", "auto", "host", "docker", "k8s":
	default:
		return fmt.Errorf("--runtime must be auto, host, docker, or k8s")
	}
	switch strings.ToLower(strings.TrimSpace(*httpsMode)) {
	case "", "auto", "existing", "off":
	default:
		return fmt.Errorf("--https must be auto, existing, or off")
	}
	if len(credentialRefs) > 0 && parsedMode != webModeApply {
		return fmt.Errorf("--credential 仅允许与 --mode apply 一起使用")
	}
	instruction := buildWebInstruction(parsedMode, *site, *dist, *upstream, *domain, *httpsMode, *runtimeMode, *request)
	return runSkillPrompt("nginx-ops", webGatewayOperation(parsedMode), *target, sessionName, instruction, "", []string(credentialRefs), servers, configErr, ss, verbose)
}

func parseWebMode(value string) (webMode, error) {
	switch webMode(strings.ToLower(strings.TrimSpace(value))) {
	case webModeCheck:
		return webModeCheck, nil
	case webModePlan:
		return webModePlan, nil
	case webModeApply:
		return webModeApply, nil
	default:
		return "", fmt.Errorf("unsupported --mode %q; use check, plan, or apply", value)
	}
}

func webGatewayOperation(mode webMode) string {
	if mode == webModeApply {
		return "apply"
	}
	return "ask"
}

func buildWebInstruction(mode webMode, siteID, dist, upstream, domain, httpsMode, runtimeMode, request string) string {
	purpose := "只读巡检目标的 Nginx / OpenResty / Ingress 站点配置、TLS 证书、DNS 与健康状态，不修改目标。"
	if mode == webModePlan {
		purpose = "只生成网站部署或 Nginx 变更计划（配置草案、验证步骤和回滚方案），不执行修改。"
	}
	if mode == webModeApply {
		purpose = "按用户需求通过原生 Nginx/OpenResty/Docker/K8s 工具直接完成网站部署或配置变更，无需再次请求确认；必须执行时间戳备份、nginx -t 校验、nginx -s reload 平滑重载与 curl --resolve 实测验收，失败立即回滚并保留证据。"
	}
	facts := make([]string, 0, 6)
	if v := strings.TrimSpace(siteID); v != "" {
		facts = append(facts, "site="+v)
	}
	if v := strings.TrimSpace(domain); v != "" {
		facts = append(facts, "domain="+v)
	}
	if v := strings.TrimSpace(dist); v != "" {
		facts = append(facts, "dist="+v)
	}
	if v := strings.TrimSpace(upstream); v != "" {
		facts = append(facts, "upstream="+v)
	}
	if v := strings.ToLower(strings.TrimSpace(httpsMode)); v != "" {
		facts = append(facts, "https="+v)
	}
	if v := strings.ToLower(strings.TrimSpace(runtimeMode)); v != "" && v != "auto" {
		facts = append(facts, "runtime="+v)
	}
	context := ""
	if len(facts) > 0 {
		context = "\n已知参数：" + strings.Join(facts, "; ")
	}
	return strings.TrimSpace(fmt.Sprintf(
		"使用 nginx-ops Skill 处理当前 DoOps Gateway target。%s%s\n不要输出任何 TLS 私钥、密码、SSH 凭据或 Gateway token 明文；严格遵守备份、nginx -t、平滑 reload 与回源验证闭环。\n用户需求：%s",
		purpose, context, strings.TrimSpace(request),
	))
}
