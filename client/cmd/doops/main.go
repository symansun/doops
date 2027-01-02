package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"golang.org/x/term"
	"io"
	"os"
	"regexp"
	"strings"
	"syscall"
)

const cliContractVersion = "doops.sh/cli-contract/v3"

var (
	cliBuildVersion      = "dev"
	cliBuildCommit       = "unknown"
	globalOutputEnvelope = false
	askSkillSlugPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

func main() {
	rootFlags := flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	verbose := rootFlags.Bool("verbose", false, "Enable verbose logging")
	sessionName := rootFlags.String("session", "", "Session/Task ID for operation context; generated when omitted")
	printContract := rootFlags.Bool("contract", false, "Print the machine-readable CLI contract version")
	outputEnvelope := rootFlags.Bool("output-envelope", false, "Wrap non-raw, non-JSON remote text output with a random nonce boundary (or set DOOPS_UNTRUSTED_OUTPUT_ENVELOPE=1)")
	printRootUsage := func(w io.Writer) {
		fmt.Fprintf(w, `
Doops 分布式服务器管理工具 (doops.sh CLI)
专为 AI Agent 设计的自然语言运维通道。发布请求须明确 target、release、namespace 和 Chart；其它业务信息按任务需要提供。

配置文件路径: ~/.agent/skills/doops/config.json（唯一默认配置；DOOPS_CONFIG 可显式覆盖）

发布对象:
  普通业务 workload: ask --apply，不要求本机 kubeconfig 或先执行 push
  已具备自升级控制器的 Helm/独立 Docker Agent 镜像: upgrade，由独立控制器（K8S Job 或 Docker 兄弟容器）执行
  升级需 upgradeAudit v1；旧 Agent 首升须单独审查独立控制器或外部宿主脚本，见 BUILD_DEPLOY_SOP
  独立 Docker Agent（无公网 SSH）: doops upgrade --mode auto|docker（需宿主 Docker socket 或 hostAccess）；有外部 SSH 或离线恢复时使用 backend/scripts/release-host-agent.sh，不要求迁 K8S
    外部脚本必须显式提供 SSH --port、不可变镜像 digest、CI source commit 和 release；脚本 --dry-run 是真实只读预检
    严格校验主机密钥；可引用已认证私有 SSH socket，不接收密码/token；保留配置和旧容器，失败外部回滚
    完整参数与验收: backend/docs/BUILD_DEPLOY_SOP.md；禁止当前 Agent 进程直接替换自己
  Gateway 控制面: scripts/deploy-gateway.sh，不通过 target 发布自身

用法:
  doops [选项] <命令> [参数]

可用命令:
  list        列出已配置的 Gateway target 路由（--status 查询实时在线状态，支持 --json）
  sync        把当前登录能看到的在线 target 补进本机路由；加 --prune [--dry-run] 可清理未在线路由
  export      将线上凭据元数据、机器台账、业务系统、资源目录与定时计划导出为声明式 YAML
  diff        只读对比本地声明式 YAML 与线上 Gateway 实时状态的漂移差异
  apply       按拓扑依赖顺序将声明式 YAML（Credential/Machine/BusinessSystem/CatalogAsset/MonitorSchedule）幂等同步到线上
  search      在当前账号全局授权范围内只读检索机器、集群、业务系统、网站、数据库、镜像、仓库与托管凭据元数据
  asset       管理 DoOps 控制面资产：业务系统与网站探活入口（system）、资源目录（catalog），支持 --dry-run 与回读验证
  machines    查看或维护 Gateway 机器台账（列表、详情、更新、受审计删除、受管 SSH 凭据绑定，JSON 输出）
  monitor     查看监控概览与失败检查项（overview/runs）、触发复检、管理定时巡检计划（schedule）、告警规则（rule）与告警治理（alert-governance）
  skill       发现目标 Agent 可用 Skill（list）并以零明文方式运行已同步的 Skill 脚本（run，支持 --apply 与 --credential KEY=credName）
  sql         通过已安装的 DoSql 插件以零明文凭据执行数据库探查、查询、受控变更与版本迁移（转发至 dosql 插件）
  targets     查看 Gateway 操作状态（支持 --json）；--admission 回读 do-agent 内部名额与队列
  capabilities 检查 target Agent 的协议能力（支持 --json）
  exec        在目标 Agent 进程目录执行 Shell 命令；工作目录请显式 cd（--raw/--quiet 纯输出模式）
  ssh         通过结构化 argv 代理 SSH，避免多层命令引号被远端 shell 重解析（--raw/--quiet 纯输出模式）
  ask         发送自然语言指令（支持 --skill <slug> 显式指定目标 Skill），或用 --apply --application-plan FILE 提交已核对的应用部署计划
  web         通过统一 Gateway/Agent 入口调用云上 AI 网站 Skill（nginx-ops 会话，非确定性脚本）
  image       通用 OCI 镜像构建与复制（目标 Agent 执行）
  read        查看目标节点上的小文本文件（不用于下载大文件/二进制）
  write       写入文件到目标服务器
  info        获取节点系统信息 (CPU/内存/磁盘)
  k8s         受限 Kubernetes 观察与运维入口（--raw/--quiet 纯输出模式）
  credential  管理 Gateway 凭据元数据、绑定（grants）、版本（versions）与生命周期
  registry    通用 OCI 镜像 registry sync（DoOps 目标机执行）
  audit       查询当前登录可见的 Gateway 审计流水（list，平台管理员支持 --global，支持 --json）
  tunnel      查看隧道端口状态（status）、签发在线预览票据（preview-grant）与管理边缘域名路由（routes）
  version     查看 DoOps 发布身份（release tag 和精确提交）
  guide       按场景打印有序命令（onboard/diagnose/release/credential/...）
  task        查看或停止自己通过 exec --bg 提交的后台任务 (list/status/stop，支持 --json)
  history     查看本地操作历史（默认最近 50 条，支持 --limit/--target/--session/--json），不含 ask 或 exec 正文
  session     生成并输出一个新的唯一 Session ID
  push        极速增量推送本地代码到远端沙盒 (固定至 /root/ws/$SESSION)
  pull        下载已上传的 COS 快照；--storage gateway 获取远端当前工作区（已有非空/.git 目录需 --force）
  clean       清理远端节点上的工作区隔离沙盒（未传 --workspace 时默认复用显式 -session）
  admin       gateway 管理命令：用户、target 授权、实例归档/退役、代理路由、Webhook 和 API key
  upgrade     单目标独立控制器预检/升级/回滚，或 Fleet 批量管理（status|release|policy|rollout|discover）；--dry-run 只预览
  add         添加 gateway target
  remove      仅在 target 确认离线时删除本机 gateway target 配置
  login       登录 Gateway；--gateway <name|url> 指定 Gateway（登录属于 Gateway 而不是 target）；--target 仍可作为别名
  logout      退出登录：默认调用 Gateway 撤销密码登录 token 并清理本机记录（--local-only 跳过远端撤销）
  check       检查线上服务容器配置的镜像与最新构建是否一致

选项:
  -verbose         启用详细日志
  -session         会话/任务ID (多数命令可省略并自动生成到 stderr；pull、无 --workspace 的 clean 与 credential preflight 必须显式提供)
  -output-envelope 用 64-bit 随机 nonce 边界包裹非 --raw / 非 JSON 的远端文本输出（或设 DOOPS_UNTRUSTED_OUTPUT_ENVELOPE=1）
  -contract        输出机器可读的 CLI 契约版本
  -help            显示此帮助信息

	结构化应用部署示例:
	  doops -session release-<id> ask --target <target> --apply --application-plan plan.json [--credential <name>]
	  计划文件为一个 UTF-8 JSON 对象，最多 64000 字节。只引用托管凭据名称，不填写密码或令牌。
	  不能与 --msg、位置指令、--model、--database-ref 或 --repo-ref 合用。

	自然语言发布示例:
	  # --apply 授权本次任务做变更；目标 Agent 按原生 Helm 处理请求。
	  doops -session release-<id> ask --target <target> --apply --msg "在 target <target> 的 namespace apps 安装或升级 release app，使用 chart https://charts.example/app.tgz。"
`)
	}
	rootFlags.Usage = func() { printRootUsage(rootFlags.Output()) }
	if helpShown, err := parseFlagSetWithHelp(rootFlags, os.Args[1:], os.Stdout); err != nil {
		os.Exit(writeCLIError(err))
	} else if helpShown {
		os.Exit(0)
	}
	if *printContract {
		fmt.Println(cliContractVersion)
		return
	}
	globalOutputEnvelope = *outputEnvelope

	args := rootFlags.Args()
	if len(args) == 0 {
		printRootUsage(os.Stdout)
		os.Exit(0)
	}

	command := args[0]
	cmdArgs := args[1:]

	ss := NewSessionStore()
	servers, _, configErr := LoadConfig()

	switch command {
	case "registry":
		if err := runRegistryCommand(cmdArgs, *sessionName, servers, configErr, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}
	case "version":
		if len(cmdArgs) > 0 && isHelpArg(cmdArgs[0]) {
			fmt.Println("Usage: doops version\n\nPrint the DoOps CLI release tag and exact build commit.")
			return
		}
		fmt.Printf("release=%s commit=%s\n", cliBuildVersion, cliBuildCommit)

	case "capabilities":
		var target, required, subSession string
		var jsonOut bool
		capabilitiesFlag := flag.NewFlagSet("capabilities", flag.ContinueOnError)
		capabilitiesFlag.StringVar(&target, "target", "", "Configured Gateway target")
		capabilitiesFlag.StringVar(&required, "require", "", "Required protocol: structuredSSH, nativeSSH, executionLifecycle, managedSudo")
		capabilitiesFlag.StringVar(&subSession, "session", "", "Session ID (can also be set before subcommand)")
		capabilitiesFlag.BoolVar(&jsonOut, "json", false, "Emit structured JSON output")
		if helpShown, err := parseFlagSetWithHelp(capabilitiesFlag, cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		if strings.TrimSpace(subSession) != "" && strings.TrimSpace(*sessionName) == "" {
			*sessionName = strings.TrimSpace(subSession)
		}
		if target == "" || required == "" {
			fmt.Fprintln(os.Stderr, "Error: --target and --require are required")
			capabilitiesFlag.SetOutput(os.Stderr)
			capabilitiesFlag.Usage()
			os.Exit(2)
		}
		if err := validateRequiredProtocol(required); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(2)
		}
		requireConfig(configErr)
		server := findServer(servers, target)
		if server == nil {
			fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
			os.Exit(1)
		}
		*sessionName = resolveSession(*sessionName)
		token := mustResolveToken(*server)
		client := NewMCPClient(*server, ss, *sessionName, *verbose)
		client.Token = token
		defer client.Close()
		if err := client.RequireProtocol(required); err != nil {
			os.Exit(writeCLIError(err))
		}
		if jsonOut {
			exitOnErr(writeJSONOutput(os.Stdout, map[string]any{
				"target":   target,
				"protocol": required,
				"status":   "ready",
			}))
			return
		}
		fmt.Printf("target=%s protocol=%s status=ready\n", target, required)

	case "session":
		if len(cmdArgs) > 0 && isHelpArg(cmdArgs[0]) {
			fmt.Println("Usage: doops session\n\nGenerate and print a new unique Session ID.")
			return
		}
		fmt.Println(newSessionID())
		os.Exit(0)

	case "sync":
		if err := runSync(cmdArgs, servers, configErr, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}

	case "list":
		var showStatus, jsonOut bool
		listFlag := flag.NewFlagSet("list", flag.ContinueOnError)
		listFlag.BoolVar(&showStatus, "status", false, "Query configured Gateways to show online/offline status for each local route")
		listFlag.BoolVar(&jsonOut, "json", false, "Emit structured JSON output")
		if helpShown, err := parseFlagSetWithHelp(listFlag, cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		if configErr != nil {
			if os.IsNotExist(configErr) {
				if jsonOut {
					exitOnErr(writeJSONOutput(os.Stdout, map[string]any{"servers": []cliServerListEntry{}}))
					return
				}
				fmt.Println("No doops nodes configured.")
				fmt.Println("First login (discovers visible targets): doops login --gateway <gateway-url>")
				fmt.Println("To pin a route first: doops add --name <name> --gateway <gateway-url> --cluster <cluster> --instance <instance>")
				return
			}
			fmt.Fprintf(os.Stderr, "Error loading config: %v\n", configErr)
			os.Exit(1)
		}
		if jsonOut {
			entries, err := buildServerListEntries(servers, showStatus, ResolveToken, fetchGatewayTargets)
			if err != nil {
				os.Exit(writeCLIError(err))
			}
			exitOnErr(writeJSONOutput(os.Stdout, map[string]any{"servers": entries}))
			return
		}
		var err error
		if showStatus {
			err = printServerListWithStatus(os.Stdout, servers, ResolveToken, fetchGatewayTargets)
		} else {
			err = printServerList(os.Stdout, servers)
		}
		if err != nil {
			os.Exit(writeCLIError(err))
		}

	case "task":
		os.Exit(runTaskCommand(cmdArgs, servers, configErr, os.Stdout))
	case "export":
		if err := runStateExportCommand(cmdArgs, servers, configErr, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}
	case "diff":
		if err := runStateApplyCommand(cmdArgs, servers, configErr, os.Stdout, true); err != nil {
			os.Exit(writeCLIError(err))
		}
	case "apply":
		if err := runStateApplyCommand(cmdArgs, servers, configErr, os.Stdout, false); err != nil {
			os.Exit(writeCLIError(err))
		}
	case "search":
		if err := runSearchCommand(cmdArgs, servers, configErr, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}
	case "asset":
		if err := runAssetCommand(cmdArgs, servers, configErr, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}
	case "monitor":
		if err := runMonitorCommand(cmdArgs, servers, configErr, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}
	case "skill":
		if err := runSkillCommand(cmdArgs, *sessionName, servers, configErr, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}
	case "sql":
		if err := runSQLCommand(cmdArgs, *sessionName, servers, configErr, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}
	case "machines":
		if err := runMachines(cmdArgs, servers, configErr, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}
	case "audit":
		if err := runAuditCommand(cmdArgs, servers, configErr, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}
	case "tunnel":
		if err := runTunnelCommand(cmdArgs, servers, configErr, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}
	case "targets":
		var target, subSession string
		var admission, jsonOut bool
		targetsFlag := flag.NewFlagSet("targets", flag.ContinueOnError)
		targetsFlag.StringVar(&target, "target", "", "Configured target to query")
		targetsFlag.BoolVar(&admission, "admission", false, "Read live do-agent turn permits and queues")
		targetsFlag.StringVar(&subSession, "session", "", "Session ID for --admission probe (can also be set before subcommand)")
		targetsFlag.BoolVar(&jsonOut, "json", false, "Emit structured JSON output")
		if helpShown, err := parseFlagSetWithHelp(targetsFlag, cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		if strings.TrimSpace(subSession) != "" && strings.TrimSpace(*sessionName) == "" {
			*sessionName = strings.TrimSpace(subSession)
		}
		if target == "" {
			fmt.Fprintln(os.Stderr, "Error: --target is required")
			targetsFlag.SetOutput(os.Stderr)
			targetsFlag.Usage()
			os.Exit(2)
		}
		requireConfig(configErr)
		server := findServer(servers, target)
		if server == nil {
			fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
			os.Exit(1)
		}
		token := mustResolveToken(*server)
		targets, err := fetchGatewayTargets(server.Gateway, token)
		if err != nil {
			os.Exit(writeCLIError(err))
		}
		targets = filterGatewayTargets(targets, server.Cluster, server.Instance)
		if len(targets) == 0 {
			os.Exit(writeCLIError(&targetOfflineError{
				message: gatewayTargetUnavailableMessage(server.Cluster, server.Instance),
			}))
		}
		if jsonOut {
			payload := map[string]any{"targets": targets}
			if admission {
				client := NewMCPClient(*server, ss, resolveSession(*sessionName), *verbose)
				client.Token = token
				result, err := client.CallAndCapture("doops_node_info", map[string]interface{}{"section": "admission"})
				client.Close()
				if err != nil {
					os.Exit(writeCLIError(err))
				}
				var parsedAdmission any
				if json.Unmarshal([]byte(result), &parsedAdmission) == nil {
					payload["admission"] = parsedAdmission
				} else {
					payload["admission_raw"] = result
				}
			}
			exitOnErr(writeJSONOutput(os.Stdout, payload))
			return
		}
		printTargets(os.Stdout, targets)
		fmt.Println("ACTIVE/QUEUED count Gateway operations, not do-agent turn permits or prompt queues.")
		if admission {
			client := NewMCPClient(*server, ss, resolveSession(*sessionName), *verbose)
			client.Token = token
			result, err := client.CallAndCapture("doops_node_info", map[string]interface{}{"section": "admission"})
			client.Close()
			if err == nil {
				err = printAdmissionStatus(os.Stdout, result)
			}
			if err != nil {
				os.Exit(writeCLIError(err))
			}
		}

	case "admin":
		printAdminUsage := func(w io.Writer) {
			fmt.Fprintln(w, "Usage: doops admin user <list|create|password|disable|delete> ...")
			fmt.Fprintln(w, "       doops admin grant <list|add|delete> ...")
			fmt.Fprintln(w, "       doops admin instance <list|archive|unarchive|delete> ...")
			fmt.Fprintln(w, "       doops admin proxy <list|set|delete> ...")
			fmt.Fprintln(w, "       doops admin webhook <list|create|show|update|delete|rotate-secret|test|deliveries> ...")
			fmt.Fprintln(w, "Usage: doops admin token create --target <gateway-target> --user <username> [--name label] [--expires 720h] [--save-as target] [--out-file <path>] [--allow-stdout-secret]")
			fmt.Fprintln(w, "       doops admin token list --target <gateway-target>")
			fmt.Fprintln(w, "       doops admin token revoke --target <gateway-target> --id <token-id>")
		}
		if len(cmdArgs) >= 1 && isHelpArg(cmdArgs[0]) {
			printAdminUsage(os.Stdout)
			return
		}
		if len(cmdArgs) >= 1 && cmdArgs[0] == "user" {
			runAdminUsers(cmdArgs[1:], servers, configErr)
			return
		}
		if len(cmdArgs) >= 1 && cmdArgs[0] == "grant" {
			runAdminGrants(cmdArgs[1:], servers, configErr)
			return
		}
		if len(cmdArgs) >= 1 && cmdArgs[0] == "instance" {
			runAdminInstances(cmdArgs[1:], servers, configErr)
			return
		}
		if len(cmdArgs) >= 1 && cmdArgs[0] == "proxy" {
			runAdminProxyRoutes(cmdArgs[1:], servers, configErr)
			return
		}
		if len(cmdArgs) >= 1 && cmdArgs[0] == "webhook" {
			runAdminWebhooks(cmdArgs[1:], servers, configErr)
			return
		}
		if len(cmdArgs) >= 1 && cmdArgs[0] == "token" && (len(cmdArgs) == 1 || isHelpArg(cmdArgs[1])) {
			printTokenUsage := func(w io.Writer) {
				fmt.Fprintln(w, "Usage: doops admin token create --target <gateway-target> --user <username> [--name label] [--expires 720h] [--save-as target] [--out-file <path>] [--allow-stdout-secret]")
				fmt.Fprintln(w, "       doops admin token list --target <gateway-target>")
				fmt.Fprintln(w, "       doops admin token revoke --target <gateway-target> --id <token-id>")
			}
			if len(cmdArgs) >= 2 && isHelpArg(cmdArgs[1]) {
				printTokenUsage(os.Stdout)
				return
			}
			printTokenUsage(os.Stderr)
			os.Exit(2)
		}
		if len(cmdArgs) < 2 {
			printAdminUsage(os.Stderr)
			os.Exit(2)
		}
		if cmdArgs[0] == "token" && cmdArgs[1] == "list" {
			runAdminTokensList(cmdArgs[2:], servers, configErr)
			return
		}
		if cmdArgs[0] == "token" && cmdArgs[1] == "revoke" {
			runAdminTokenRevoke(cmdArgs[2:], servers, configErr)
			return
		}
		if cmdArgs[0] != "token" || cmdArgs[1] != "create" {
			printAdminUsage(os.Stderr)
			os.Exit(2)
		}
		var target, user, label, expires, saveAs, outFile string
		var allowStdoutSecret bool
		adminFlag := flag.NewFlagSet("admin token create", flag.ContinueOnError)
		adminFlag.StringVar(&target, "target", "", "Configured gateway target whose token/gateway should be used")
		adminFlag.StringVar(&user, "user", "", "Gateway user name to issue a token for")
		adminFlag.StringVar(&label, "name", "", "Token label")
		adminFlag.StringVar(&expires, "expires", "", "Optional token TTL, e.g. 720h")
		adminFlag.StringVar(&saveAs, "save-as", "", "Optional configured target name to cache the issued token for")
		adminFlag.StringVar(&outFile, "out-file", "", "Atomically write issued token to this 0600 file instead of printing to stdout")
		adminFlag.BoolVar(&allowStdoutSecret, "allow-stdout-secret", false, "Allow printing issued token to non-TTY stdout without warning")
		if helpShown, err := parseFlagSetWithHelp(adminFlag, cmdArgs[2:], os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		if strings.TrimSpace(target) == "" {
			fmt.Fprintln(os.Stderr, "Error: --target is required")
			adminFlag.SetOutput(os.Stderr)
			adminFlag.Usage()
			os.Exit(2)
		}
		requireConfig(configErr)
		server := findServer(servers, target)
		if server == nil || strings.TrimSpace(server.Gateway) == "" {
			fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
			os.Exit(1)
		}
		gateway := server.Gateway
		token := mustResolveToken(*server)
		if strings.TrimSpace(user) == "" {
			fmt.Fprintln(os.Stderr, "Error: --user is required")
			adminFlag.SetOutput(os.Stderr)
			adminFlag.Usage()
			os.Exit(2)
		}
		saveGateway := ""
		if strings.TrimSpace(saveAs) != "" {
			saveServer := findServer(servers, saveAs)
			if saveServer == nil || strings.TrimSpace(saveServer.Gateway) == "" {
				fmt.Fprintln(os.Stderr, targetNotFound(servers, saveAs))
				os.Exit(1)
			}
			if gatewayAuthKey(saveServer.Gateway) != gatewayAuthKey(gateway) {
				fmt.Fprintln(os.Stderr, "Error: --save-as target belongs to a different gateway")
				os.Exit(1)
			}
			saveGateway = saveServer.Gateway
		}
		issued, err := GatewayAdminTokenCreate(gateway, token, gatewayAdminTokenCreateRequest{
			User:    user,
			Name:    label,
			Expires: expires,
		})
		if err != nil {
			os.Exit(writeCLIError(err))
		}
		fmt.Printf("token_type=%s\n", issued.TokenType)
		if issued.Username != "" {
			fmt.Printf("username=%s\n", issued.Username)
		}
		fmt.Printf("token_id=%s\n", issued.TokenID)
		if err := emitAdminSecrets(os.Stdout, os.Stderr, outFile, allowStdoutSecret,
			[]string{"token=" + issued.Token},
			[]string{"warning=store this token now; gateway only keeps its hash"},
		); err != nil {
			os.Exit(writeCLIError(err))
		}
		if saveGateway != "" {
			auth, err := LoadAuth()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error loading credentials: %v\n", err)
				os.Exit(1)
			}
			credential, err := issued.credential(issued.Token, "admin-token")
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error validating issued token metadata: %v\n", err)
				os.Exit(1)
			}
			auth.SetGatewayRecord(saveGateway, credential)
			if err := auth.Save(); err != nil {
				fmt.Fprintf(os.Stderr, "Error saving issued token: %v\n", err)
				os.Exit(1)
			}
			fmt.Printf("Cached issued token for gateway %s\n", gatewayAuthKey(saveGateway))
		}

	case "k8s":
		req, err := buildK8SRequest(cmdArgs)
		if errors.Is(err, errK8SHelp) {
			fmt.Println(k8sUsage)
			os.Exit(0)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(2)
		}
		if strings.TrimSpace(req.Session) != "" && strings.TrimSpace(*sessionName) == "" {
			*sessionName = strings.TrimSpace(req.Session)
		}
		if configErr != nil {
			printConfigError(os.Stderr, configErr)
			os.Exit(1)
		}
		server := findServer(servers, req.Target)
		if server == nil {
			fmt.Fprintln(os.Stderr, targetNotFound(servers, req.Target))
			os.Exit(1)
		}

		*sessionName = resolveSession(*sessionName)
		token, err := ResolveToken(*server)
		if err != nil {
			os.Exit(writeCLIError(err))
		}
		client := NewMCPClient(*server, ss, *sessionName, *verbose)
		client.Token = token
		client.RawOutput = req.RawOutput
		client.OutputEnvelope = outputEnvelopeEnabled(globalOutputEnvelope) && !req.RawOutput
		defer client.Close()

		msg, err := runK8SRequest(client, req)
		if err != nil {
			os.Exit(writeCLIError(err))
		}
		if msg != "" && !req.RawOutput {
			fmt.Println(msg)
		}
		RecordHistory(server.Name, *sessionName, fmt.Sprintf("k8s %s", req.Payload["operation"]))

	case "credential":
		if err := runCredentialCommand(cmdArgs, *sessionName, servers, configErr, os.Stdin, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}

	case "web":
		if err := runWebCommand(cmdArgs, *sessionName, servers, configErr, ss, *verbose); err != nil {
			os.Exit(writeCLIError(err))
		}

	case "image":
		if err := runImageCommand(cmdArgs, *sessionName, servers, configErr, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}

	case "exec", "ssh", "ask", "write", "read", "info":
		var target, cmdStr, msgStr, path, modelStr, askSkill, contentStr, fileStr, sshHost, sshMachine, sshUser, storageMode, credentialName, sudoUser, sudoCredential string
		var sshPort int
		var credentialRefs stringListFlag
		var applicationPlanFiles stringListFlag
		var applicationPlan json.RawMessage
		var databaseRefs stringListFlag
		var repositoryRefs stringListFlag
		var sshOptions stringListFlag
		var subSession string
		var apply, background, rawOutput, quietOutput, sudoMode bool
		subFlag := flag.NewFlagSet(command, flag.ContinueOnError)
		subFlag.StringVar(&target, "target", "", "Target server name")
		subFlag.StringVar(&subSession, "session", "", "Session ID (can also be set before subcommand)")

		switch command {
		case "exec":
			subFlag.StringVar(&cmdStr, "cmd", "", "Command to execute")
			subFlag.BoolVar(&background, "bg", false, "Run as a detached background task hosted by the Gateway (requires executionLifecycle + detachedBackground); Ctrl-C releases the stream without stopping the task; the Gateway enforces the maximum task lifetime")
			subFlag.BoolVar(&rawOutput, "raw", false, "Raw stdout mode: suppress [TARGETING] banner, agent progress heartbeats, and terminal wrapper text so stdout contains only raw command output (alias: --quiet)")
			subFlag.BoolVar(&quietOutput, "quiet", false, "Alias for --raw: suppress [TARGETING] banner, agent progress heartbeats, and terminal wrapper text")
			subFlag.BoolVar(&sudoMode, "sudo", false, "Run command with sudo elevation (uses --sudo-credential if set, otherwise sudo -n)")
			subFlag.StringVar(&sudoUser, "sudo-user", "", "Target user for sudo -u <user> (implies --sudo)")
			subFlag.StringVar(&sudoCredential, "sudo-credential", "", "Managed opaque credential name/ID bound to target for sudo password (implies --sudo)")
		case "ssh":
			subFlag.StringVar(&sshHost, "host", "", "SSH destination, for example ops@app.internal (optional when --machine is set)")
			subFlag.IntVar(&sshPort, "port", 0, "SSH port (optional, defaults to 22)")
			subFlag.StringVar(&sshUser, "user", "", "SSH username override (optional)")
			subFlag.StringVar(&credentialName, "credential", "", "Managed opaque credential name/ID bound to target for password/key auth")
			subFlag.StringVar(&sshMachine, "machine", "", "Inventory machine asset_id to resolve address and stored login password")
			subFlag.Var(&sshOptions, "option", "SSH option flag or key=value (repeatable, e.g. --option=ConnectTimeout=5 --option=-p2222)")
			subFlag.BoolVar(&rawOutput, "raw", false, "Raw stdout mode: suppress [TARGETING] banner, agent progress heartbeats, and terminal wrapper text so stdout contains only raw command output (alias: --quiet)")
			subFlag.BoolVar(&quietOutput, "quiet", false, "Alias for --raw: suppress [TARGETING] banner, agent progress heartbeats, and terminal wrapper text")
			subFlag.BoolVar(&sudoMode, "sudo", false, "Run remote command with sudo elevation (uses --sudo-credential, falls back to --credential/--machine password, or sudo -n)")
			subFlag.StringVar(&sudoUser, "sudo-user", "", "Target user for sudo -u <user> (implies --sudo)")
			subFlag.StringVar(&sudoCredential, "sudo-credential", "", "Managed opaque credential name/ID bound to target for sudo password only (preserves SSH key auth; implies --sudo)")
		case "ask":
			subFlag.StringVar(&msgStr, "msg", "", "Instruction")
			subFlag.StringVar(&askSkill, "skill", "", "Explicit target Skill slug to activate (^[a-z0-9][a-z0-9-]{0,62}$; incompatible with --application-plan)")
			subFlag.Var(&applicationPlanFiles, "application-plan", "Reviewed application deployment plan in a UTF-8 JSON `FILE` (max 64000 bytes). Requires --apply; incompatible with --msg, positional instructions, --model, --skill, --database-ref and --repo-ref")
			subFlag.StringVar(&modelStr, "model", "", "Model to use for this instruction (optional)")
			subFlag.BoolVar(&apply, "apply", false, "Allow the instruction to make the changes it requests")
			subFlag.Var(&credentialRefs, "credential", "Managed credential resource name (repeatable; requires --apply). A Helm credential bound to the target is used without this flag; name one to pick among several, or to add a registry, TLS or opaque credential")
			subFlag.Var(&databaseRefs, "database-ref", "Database asset reference for the conversation (repeatable)")
			subFlag.Var(&repositoryRefs, "repo-ref", "Code repository reference, optionally ID@branch (repeatable)")
		case "write":
			subFlag.StringVar(&path, "path", "", "Destination path")
			subFlag.StringVar(&contentStr, "content", "", "Content to write; for multi-line content prefer --file or stdin")
			subFlag.StringVar(&fileStr, "file", "", "Read content from local file; use - to read stdin")
			subFlag.StringVar(&storageMode, "storage", "cos", "Storage mode: cos (default, Gateway COS config) or gateway (local relay)")
			subFlag.StringVar(&credentialName, "credential", "", "Ignored for cos; COS settings come from the Gateway")
		case "read":
			subFlag.StringVar(&path, "path", "", "Source path")
			subFlag.StringVar(&storageMode, "storage", "cos", "Storage mode: cos (default, Gateway COS config) or gateway (local relay)")
			subFlag.StringVar(&credentialName, "credential", "", "Ignored for cos; COS settings come from the Gateway")
		}

		if helpShown, err := parseFlagSetWithHelp(subFlag, cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		if command == "ask" {
			var err error
			applicationPlan, err = readAskApplicationPlan(subFlag, applicationPlanFiles, apply)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(2)
			}
			askSkill = strings.TrimSpace(askSkill)
			if askSkill != "" {
				if applicationPlan != nil {
					fmt.Fprintln(os.Stderr, "Error: --skill cannot be combined with --application-plan")
					os.Exit(2)
				}
				if !askSkillSlugPattern.MatchString(askSkill) {
					fmt.Fprintf(os.Stderr, "Error: invalid --skill %q: must match ^[a-z0-9][a-z0-9-]{0,62}$\n", askSkill)
					os.Exit(2)
				}
			}
			if err := checkTrailingFlags("ask", cmdArgs, subFlag, false, nil); err != nil {
				os.Exit(writeCLIError(err))
			}
		} else if command == "exec" || command == "ssh" {
			if err := checkTrailingFlags(command, cmdArgs, subFlag, true, nil); err != nil {
				os.Exit(writeCLIError(err))
			}
		}

		// 智能指令补充：支持位置参数直接作为 msg/cmd
		positionalArgs := subFlag.Args()
		if len(positionalArgs) > 0 {
			combined := strings.Join(positionalArgs, " ")
			if command == "ask" && msgStr == "" {
				msgStr = combined
			} else if command == "exec" && cmdStr == "" {
				cmdStr = combined
			}
		}

		// 子命令中的 -session 回填全局值
		if subSession != "" && *sessionName == "" {
			*sessionName = subSession
		}

		rawMode := (command == "exec" || command == "ssh") && (rawOutput || quietOutput)

		if (command == "exec" || command == "ssh") && (strings.TrimSpace(sudoUser) != "" || strings.TrimSpace(sudoCredential) != "") {
			sudoMode = true
		}
		if (command == "exec" || command == "ssh") && sudoMode {
			if err := validateCLISudoUser(sudoUser); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(2)
			}
			if command == "exec" && background {
				fmt.Fprintln(os.Stderr, "Error: --sudo cannot be combined with --bg")
				os.Exit(2)
			}
			if command == "ssh" && len(positionalArgs) == 0 {
				fmt.Fprintln(os.Stderr, "Error: --sudo requires a remote command")
				os.Exit(2)
			}
		}

		if target == "" {
			fmt.Fprintln(os.Stderr, "Error: --target 必传，请指定目标服务器名称。")
			os.Exit(2)
		}
		if configErr != nil {
			printConfigError(os.Stderr, configErr)
			os.Exit(1)
		}

		// 指令/命令校验 (支持位置参数提取后)
		if command == "ask" && applicationPlan == nil && strings.TrimSpace(msgStr) == "" {
			fmt.Fprintln(os.Stderr, withNext("Error: ask needs an instruction", "doops ask --target "+target+" --msg '<what to do>'", "doops guide diagnose"))
			os.Exit(2)
		}
		if command == "ask" && len(credentialRefs) != 0 && !apply {
			fmt.Fprintln(os.Stderr, withNext("Error: --credential is materialized only for a change task; add --apply", "doops ask --target "+target+" --apply --credential <name> --msg '<change>'"))
			os.Exit(2)
		}
		if command == "exec" && strings.TrimSpace(cmdStr) == "" {
			fmt.Fprintln(os.Stderr, withNext("Error: exec needs a command", "doops exec --target "+target+" --cmd '<cmd>'"))
			os.Exit(2)
		}
		if command == "ssh" {
			if strings.TrimSpace(sshHost) == "" && strings.TrimSpace(sshMachine) == "" {
				fmt.Fprintln(os.Stderr, "Error: --host 或 --machine 至少传一个。用法: doops ssh --target <t> (--host <user@host> [--credential <name>] | --machine <asset-id>) -- <cmd>")
				os.Exit(2)
			}
			if strings.TrimSpace(credentialName) != "" && strings.TrimSpace(sshMachine) != "" {
				fmt.Fprintln(os.Stderr, "Error: --credential 与 --machine 不能同时指定，请二选一")
				os.Exit(2)
			}
			if sshPort < 0 || sshPort > 65535 {
				fmt.Fprintln(os.Stderr, "Error: --port 必须在 1..65535 之间")
				os.Exit(2)
			}
			normalizedOptions, err := normalizeSSHOptions(sshOptions)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(2)
			}
			if (strings.TrimSpace(credentialName) != "" || strings.TrimSpace(sshMachine) != "") && sshOptionsContainBatchMode(normalizedOptions) {
				fmt.Fprintln(os.Stderr, "Error: BatchMode=yes 会禁用密码认证，使用 --credential 或 --machine 时请去掉 BatchMode=yes")
				os.Exit(2)
			}
			sshOptions = normalizedOptions
		}
		if command == "read" && strings.TrimSpace(path) == "" {
			fmt.Fprintln(os.Stderr, withNext("Error: read needs --path (small text files; use pull for large or binary files)", "doops read --target "+target+" --path <remote-file>"))
			os.Exit(2)
		}
		if command == "write" && strings.TrimSpace(path) == "" {
			fmt.Fprintln(os.Stderr, withNext("Error: write needs --path", "doops write --target "+target+" --path <remote-file> --file <local-file>"))
			os.Exit(2)
		}
		storageMode, storageErr := normalizeStorageMode(storageMode)
		if storageErr != nil && (command == "read" || command == "write") {
			fmt.Fprintf(os.Stderr, "Error: %v\n", storageErr)
			os.Exit(2)
		}

		server := findServer(servers, target)
		if server == nil {
			fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
			os.Exit(1)
		}
		token, err := ResolveToken(*server)
		if err != nil {
			os.Exit(writeCLIError(err))
		}
		*sessionName = resolveSession(*sessionName)

		client := NewMCPClient(*server, ss, *sessionName, *verbose)
		client.Token = token
		client.RawOutput = rawMode
		client.OutputEnvelope = outputEnvelopeEnabled(globalOutputEnvelope) && !rawMode
		defer client.Close() // 确保持久 WebSocket 连接在命令结束后释放

		if !rawMode {
			endpoint := fmt.Sprintf("%s -> %s/%s", server.Gateway, server.Cluster, server.Instance)
			fmt.Printf("\033[93m[TARGETING]\033[0m Server: %s (%s), Use: %s\n",
				server.Name, endpoint, server.Use)
		}

		if command == "exec" && background {
			if err := client.ExecBg(cmdStr, server.Name); err != nil {
				os.Exit(writeCLIError(err))
			}
			RecordHistory(server.Name, *sessionName, "exec --bg")
			break
		}

		var toolName string
		arguments := make(map[string]interface{})

		switch command {
		case "exec":
			toolName = "doops_shell"
			arguments["command"] = cmdStr
			if rawMode {
				arguments["raw_output"] = true
			}
			if sudoMode {
				arguments["sudo"] = true
				if strings.TrimSpace(sudoUser) != "" {
					arguments["sudo_user"] = strings.TrimSpace(sudoUser)
				}
				if strings.TrimSpace(sudoCredential) != "" {
					arguments["sudo_credential_ref"] = strings.TrimSpace(sudoCredential)
				}
			}
		case "ssh":
			toolName = "doops_ssh"
			if rawMode {
				arguments["raw_output"] = true
			}
			if strings.TrimSpace(sshHost) != "" {
				arguments["host"] = strings.TrimSpace(sshHost)
			}
			if sshPort > 0 {
				arguments["port"] = sshPort
			}
			if strings.TrimSpace(sshUser) != "" {
				arguments["username"] = strings.TrimSpace(sshUser)
			}
			if strings.TrimSpace(credentialName) != "" {
				arguments["credential_ref"] = strings.TrimSpace(credentialName)
			}
			if strings.TrimSpace(sshMachine) != "" {
				arguments["machine_id"] = strings.TrimSpace(sshMachine)
			}
			if sudoMode {
				arguments["sudo"] = true
				if strings.TrimSpace(sudoUser) != "" {
					arguments["sudo_user"] = strings.TrimSpace(sudoUser)
				}
				if strings.TrimSpace(sudoCredential) != "" {
					arguments["sudo_credential_ref"] = strings.TrimSpace(sudoCredential)
				}
			}
			arguments["options"] = []string(sshOptions)
			arguments["command"] = positionalArgs
		case "ask":
			toolName = "doops_agent_prompt"
			if applicationPlan != nil {
				arguments["application_plan"] = applicationPlan
			} else {
				instruction, err := appendConversationReferences(msgStr, []string(databaseRefs), []string(repositoryRefs))
				if err != nil {
					fmt.Fprintf(os.Stderr, "Error: %v\n", err)
					os.Exit(2)
				}
				arguments["instruction"] = instruction
				if modelStr != "" {
					arguments["model"] = modelStr
				}
				if askSkill != "" {
					arguments["skill"] = askSkill
				}
			}
			if apply {
				arguments["operation"] = "apply"
			}
			if len(credentialRefs) != 0 {
				arguments["credential_refs"] = []string(credentialRefs)
			}
		case "write":
			content, err := resolveWriteContent(contentStr, fileStr, subFlag.Args(), os.Stdin)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(2)
			}
			if storageMode == "cos" {
				result, err := runCOSWrite(*server, *sessionName, credentialName, token, path, []byte(content), nil)
				if err != nil {
					fmt.Fprintf(os.Stderr, "Error: %v\n", err)
					os.Exit(1)
				}
				fmt.Printf("storage: cos\nbucket: %s\nkey: %s\npresigned_get: %s\n", result.Bucket, result.Key, result.URL)
				RecordHistory(server.Name, *sessionName, "doops_cos write "+path)
				break
			}
			toolName = "doops_file_write"
			arguments["path"] = path
			encoded, encoding := encodeWriteContent([]byte(content))
			arguments["content"] = encoded
			if encoding != "" {
				arguments["encoding"] = encoding
			}
		case "read":
			if storageMode == "cos" {
				result, err := runCOSRead(*server, *sessionName, credentialName, token, path, nil)
				if err != nil {
					fmt.Fprintf(os.Stderr, "Error: %v\n", err)
					os.Exit(1)
				}
				fmt.Printf("storage: cos\nbucket: %s\nkey: %s\npresigned_get: %s\n", result.Bucket, result.Key, result.URL)
				RecordHistory(server.Name, *sessionName, "doops_cos read "+path)
				break
			}
			toolName = "doops_file_read"
			arguments["path"] = path
		case "info":
			toolName = "doops_node_info"
		}

		if (command == "read" || command == "write") && storageMode == "cos" {
			break
		}

		if toolName == "doops_ssh" {
			if err := client.RequireProtocol("structuredSSH"); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			if strings.TrimSpace(credentialName) != "" || strings.TrimSpace(sshMachine) != "" {
				if err := client.RequireProtocol("nativeSSH"); err != nil {
					fmt.Fprintf(os.Stderr, "Error: %v\n", err)
					os.Exit(1)
				}
			}
		}
		if (toolName == "doops_ssh" || toolName == "doops_shell") && sudoMode {
			if err := client.RequireProtocol("managedSudo"); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
		}
		if err := client.Call(toolName, arguments); err != nil {
			if command == "ask" && apply {
				err = askCredentialNext(err, target)
			}
			os.Exit(writeCLIError(err))
		}

		RecordHistory(server.Name, *sessionName, command)

	case "guide":
		if err := runGuide(cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}

	case "history":
		if err := runHistoryCommand(cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		}

	case "login":
		var target, gateway, username, label string
		var tokenStdin bool
		loginFlag := flag.NewFlagSet("login", flag.ContinueOnError)
		loginFlag.StringVar(&gateway, "gateway", "", "Gateway URL (also accepts a configured route name). When used alone, discovers visible online targets")
		loginFlag.StringVar(&target, "target", "", "Backward-compatible alias: resolve this target's Gateway and log in there")
		loginFlag.BoolVar(&tokenStdin, "token-stdin", false, "Validate and import a Gateway token from stdin without issuing another token")
		loginFlag.StringVar(&username, "username", "", "Gateway username")
		loginFlag.StringVar(&label, "name", "", "Token label for password login")
		if helpShown, err := parseFlagSetWithHelp(loginFlag, cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}

		resolvedGateway, server, err := resolveLoginGateway(target, gateway, servers, configErr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			loginFlag.SetOutput(os.Stderr)
			loginFlag.Usage()
			os.Exit(2)
		}
		gateway = resolvedGateway
		auth, err := LoadAuth()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error loading credentials: %v\n", err)
			os.Exit(1)
		}
		previous := auth.GetGatewayRecord(gateway)
		var credential GatewayAuth
		if tokenStdin {
			if strings.TrimSpace(username) != "" {
				fmt.Fprintln(os.Stderr, "Error: --token-stdin cannot be combined with --username")
				os.Exit(2)
			}
			data, err := io.ReadAll(io.LimitReader(os.Stdin, 16*1024))
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error reading gateway token from stdin: %v\n", err)
				os.Exit(1)
			}
			token := strings.TrimSpace(string(data))
			if token == "" {
				fmt.Fprintln(os.Stderr, "Error: gateway token from stdin is empty")
				os.Exit(2)
			}
			credential, err = GatewayCurrentAuth(gateway, token, "token-stdin")
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error validating gateway token: %v\n", err)
				os.Exit(1)
			}
		} else {
			if strings.TrimSpace(username) == "" {
				fmt.Print("Gateway username: ")
				fmt.Scanln(&username)
			}
			fmt.Printf("Enter gateway password for %s: ", username)
			bytePassword, err := term.ReadPassword(int(syscall.Stdin))
			fmt.Println()
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error reading password: %v\n", err)
				os.Exit(1)
			}
			if label == "" {
				label = "doops login"
			}
			issued, err := GatewayLogin(gateway, username, string(bytePassword), label)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error logging in to gateway: %v\n", err)
				os.Exit(1)
			}
			credential = issued
		}
		auth.SetGatewayRecord(gateway, credential)
		if err := auth.Save(); err != nil {
			fmt.Fprintf(os.Stderr, "Error saving credentials: %v\n", err)
			os.Exit(1)
		}
		if server == nil {
			live, err := fetchGatewayTargets(gateway, credential.Token)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: gateway login succeeded but target discovery failed: %v\n", err)
				fmt.Fprintln(os.Stderr, "Gateway login is saved. Check Gateway target discovery and retry once the target list is available.")
				os.Exit(1)
			}
			routes, err := persistVisibleGatewayRoutes(servers, gateway, live)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: gateway login succeeded but saving discovered targets failed: %v\n", err)
				os.Exit(1)
			}
			discovered := len(routes) - len(servers)
			fmt.Printf("Successfully logged in to Gateway %s; discovered %d target(s)\n", gatewayAuthKey(gateway), discovered)
			if len(live) == 0 {
				fmt.Println("No online targets are visible for this account.")
			} else if discovered == 0 {
				fmt.Printf("All %d visible target(s) are already configured.\n", len(live))
			}
		} else {
			fmt.Printf("Successfully cached gateway token for %s\n", gatewayAuthKey(gateway))
		}
		if previous.TokenID != "" && previous.TokenID != credential.TokenID {
			fmt.Printf("replaced_token_id=%s\n", previous.TokenID)
			fmt.Printf("replaced_username=%s\n", previous.Username)
		}
		if credential.TokenID != "" {
			fmt.Printf("cached_token_id=%s\n", credential.TokenID)
		}
		fmt.Printf("username=%s source=%s\n", credential.Username, credential.Source)
		if credential.ExpiresAt != "" {
			fmt.Printf("expires_at=%s\n", credential.ExpiresAt)
		} else {
			fmt.Println("expires_at=never")
		}

	case "logout":
		var target, gateway string
		var localOnly bool
		logoutFlag := flag.NewFlagSet("logout", flag.ContinueOnError)
		logoutFlag.StringVar(&target, "target", "", "Configured target name")
		logoutFlag.StringVar(&gateway, "gateway", "", "Gateway URL when no local target is configured")
		logoutFlag.BoolVar(&localOnly, "local-only", false, "Skip POST /v1/auth/logout and only remove the local auth.json entry")
		if helpShown, err := parseFlagSetWithHelp(logoutFlag, cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}

		resolvedGateway, _, err := resolveLoginGateway(target, gateway, servers, configErr)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			logoutFlag.SetOutput(os.Stderr)
			logoutFlag.Usage()
			os.Exit(2)
		}
		auth, err := LoadAuth()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error loading credentials: %v\n", err)
			os.Exit(1)
		}
		serverRevoked := "skipped"
		existing := auth.GetGatewayRecord(resolvedGateway)
		if !localOnly && strings.TrimSpace(existing.Token) != "" {
			revoked, logoutErr := GatewayLogout(resolvedGateway, existing.Token)
			if logoutErr != nil {
				fmt.Fprintf(os.Stderr, "warning: server logout failed (%v); continuing local cleanup\n", logoutErr)
				serverRevoked = "false"
			} else if revoked {
				serverRevoked = "true"
			} else {
				serverRevoked = "false"
			}
		}
		auth.RemoveGateway(resolvedGateway)
		if err := auth.Save(); err != nil {
			fmt.Fprintf(os.Stderr, "Error saving credentials: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Removed local login for gateway %s (server_revoked=%s)\n", gatewayAuthKey(resolvedGateway), serverRevoked)

	case "add":
		var name, aliases, use, gateway, cluster, instance string
		addFlag := flag.NewFlagSet("add", flag.ContinueOnError)
		addFlag.StringVar(&name, "name", "", "Node name (required)")
		addFlag.StringVar(&aliases, "aliases", "", "Comma separated aliases, e.g. demo,prod,staging")
		addFlag.StringVar(&aliases, "alias", "", "Comma separated aliases, e.g. demo,prod,staging")
		addFlag.StringVar(&use, "use", "Manually added node", "Description")
		addFlag.StringVar(&gateway, "gateway", "", "Public Gateway URL")
		addFlag.StringVar(&cluster, "cluster", "", "Gateway cluster name (required)")
		addFlag.StringVar(&instance, "instance", "", "Gateway agent instance name (required)")

		if helpShown, err := parseFlagSetWithHelp(addFlag, cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}

		name = strings.TrimSpace(name)
		gateway = strings.TrimSpace(gateway)
		cluster = strings.TrimSpace(cluster)
		instance = strings.TrimSpace(instance)
		if name == "" || gateway == "" || cluster == "" || instance == "" {
			fmt.Fprintln(os.Stderr, "Error: --name, --gateway, --cluster, and --instance are all required and must be non-empty.")
			addFlag.SetOutput(os.Stderr)
			addFlag.Usage()
			os.Exit(2)
		}
		if configErr != nil {
			if !os.IsNotExist(configErr) {
				fmt.Fprintf(os.Stderr, "Error loading config: %v\n", configErr)
				os.Exit(1)
			}
			servers = nil
		}

		newServer := Server{
			Name:     name,
			Aliases:  normalizeAliases([]string{aliases}),
			Use:      use,
			Gateway:  gateway,
			Cluster:  cluster,
			Instance: instance,
		}

		updated := false
		for i, s := range servers {
			if serverMatchesTarget(s, name) {
				servers[i] = newServer
				updated = true
				break
			}
		}
		if conflict := findAliasConflict(servers, newServer); conflict != "" {
			fmt.Fprintf(os.Stderr, "Error: alias/name conflict with existing target '%s'.\n", conflict)
			os.Exit(1)
		}
		if conflict := findRouteConflict(servers, newServer); conflict != "" {
			fmt.Fprintf(os.Stderr, "Error: gateway route %s/%s is already configured as target '%s'.\n", newServer.Cluster, newServer.Instance, conflict)
			os.Exit(1)
		}
		if !updated {
			servers = append(servers, newServer)
		}
		if err := saveServers(servers); err != nil {
			fmt.Fprintf(os.Stderr, "Error saving config: %v\n", err)
			os.Exit(1)
		}
		if updated {
			fmt.Printf("✅ Node '%s' updated successfully.\n", name)
		} else {
			fmt.Printf("✅ Gateway target '%s' (%s/%s via %s) added successfully.\n", name, newServer.Cluster, newServer.Instance, gateway)
		}

	case "remove", "rm":
		var target, subSession string
		removeFlag := flag.NewFlagSet("remove", flag.ContinueOnError)
		removeFlag.StringVar(&target, "target", "", "Configured Gateway target to remove")
		removeFlag.StringVar(&subSession, "session", "", "Session ID (can also be set before subcommand)")
		if helpShown, err := parseFlagSetWithHelp(removeFlag, cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		if strings.TrimSpace(subSession) != "" && strings.TrimSpace(*sessionName) == "" {
			*sessionName = strings.TrimSpace(subSession)
		}
		if strings.TrimSpace(target) == "" {
			fmt.Fprintln(os.Stderr, "Error: --target is required")
			removeFlag.SetOutput(os.Stderr)
			removeFlag.Usage()
			os.Exit(2)
		}
		requireConfig(configErr)
		index := -1
		for i, candidate := range servers {
			if serverMatchesTarget(candidate, target) {
				index = i
				break
			}
		}
		if index < 0 {
			fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
			os.Exit(1)
		}
		*sessionName = resolveSession(*sessionName)
		server := servers[index]
		token := mustResolveToken(server)
		online, err := probeGatewayTarget(server, token, *sessionName)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: cannot verify target is offline; refusing to remove '%s': %v\n", target, err)
			os.Exit(1)
		}
		if online {
			fmt.Fprintf(os.Stderr, "Error: target %s/%s is online; refusing to remove '%s'.\n", server.Cluster, server.Instance, target)
			os.Exit(1)
		}
		remaining, removed, err := removeServer(servers, target)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if err := saveServers(remaining); err != nil {
			fmt.Fprintf(os.Stderr, "Error saving config: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Removed offline Gateway target '%s' (%s/%s).\n", removed.Name, removed.Cluster, removed.Instance)

	case "push":
		var target, src, dest string
		var dryRun bool
		var pushSession string
		var storageMode, credentialName string
		pushFlag := flag.NewFlagSet("push", flag.ContinueOnError)
		pushFlag.StringVar(&target, "target", "", "Target server name")
		pushFlag.StringVar(&src, "src", ".", "Local source directory")
		pushFlag.StringVar(&dest, "dest", "", "Remote destination (用于推导 session 隔离标识)")
		pushFlag.BoolVar(&dryRun, "dry-run", false, "Preview only, don't actually sync")
		pushFlag.StringVar(&pushSession, "session", "", "Session ID (can also be set before subcommand)")
		pushFlag.StringVar(&storageMode, "storage", "cos", "Storage mode: cos (default, preserves Git executable bits; requires snapshot-capable Gateway/Agent) or gateway (local relay)")
		pushFlag.StringVar(&credentialName, "credential", "", "Ignored for cos; COS settings come from the Gateway")
		if helpShown, err := parseFlagSetWithHelp(pushFlag, cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}

		// 子命令中的 -session 回填全局值
		if pushSession != "" && *sessionName == "" {
			*sessionName = pushSession
		}

		if target == "" {
			fmt.Fprintln(os.Stderr, "Error: --target is required")
			pushFlag.SetOutput(os.Stderr)
			pushFlag.Usage()
			os.Exit(2)
		}
		requireConfig(configErr)

		server := findServer(servers, target)
		if server == nil {
			fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
			os.Exit(1)
		}

		storageMode, storageErr := normalizeStorageMode(storageMode)
		if storageErr != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", storageErr)
			os.Exit(2)
		}
		if storageMode == "cos" {
			token := mustResolveToken(*server)
			if _, err := pushCOS(*server, src, dest, dryRun, *sessionName, credentialName, token, nil); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			RecordHistory(server.Name, *sessionName, fmt.Sprintf("cos push %s -> %s", src, dest))
			break
		}
		if err := Push(*server, src, dest, dryRun, nil, *sessionName); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		RecordHistory(server.Name, *sessionName, fmt.Sprintf("push %s -> %s", src, dest))

	case "pull":
		var target, dest string
		var pullSession string
		var storageMode, credentialName, commit string
		var force bool
		pullFlag := flag.NewFlagSet("pull", flag.ContinueOnError)
		pullFlag.StringVar(&target, "target", "", "Target server name")
		pullFlag.StringVar(&dest, "dest", "", "Local destination directory (default: ./<session>)")
		pullFlag.StringVar(&pullSession, "session", "", "Session ID (can also be set before subcommand)")
		pullFlag.StringVar(&storageMode, "storage", "cos", "Storage mode: cos (default, uploaded snapshot with executable metadata) or gateway (current remote workspace)")
		pullFlag.StringVar(&credentialName, "credential", "", "Ignored for cos; COS settings come from the Gateway")
		pullFlag.StringVar(&commit, "commit", "", "Snapshot commit to pull; only used by the default cos mode")
		pullFlag.BoolVar(&force, "force", false, "Allow overwriting an existing non-empty directory or Git repository")
		if helpShown, err := parseFlagSetWithHelp(pullFlag, cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}

		if pullSession != "" && *sessionName == "" {
			*sessionName = pullSession
		}
		if target == "" {
			fmt.Fprintln(os.Stderr, "Error: --target is required")
			pullFlag.SetOutput(os.Stderr)
			pullFlag.Usage()
			os.Exit(2)
		}
		if *sessionName == "" {
			fmt.Fprintln(os.Stderr, "Error: -session 必传，请指定要拉取的远端工作区")
			os.Exit(2)
		}
		requireConfig(configErr)

		server := findServer(servers, target)
		if server == nil {
			fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
			os.Exit(1)
		}
		storageMode, storageErr := normalizeStorageMode(storageMode)
		if storageErr != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", storageErr)
			os.Exit(2)
		}
		if storageMode == "gateway" && strings.TrimSpace(commit) != "" {
			fmt.Fprintln(os.Stderr, "Error: --commit is only valid with --storage cos")
			os.Exit(2)
		}
		if storageMode == "cos" {
			token := mustResolveToken(*server)
			if err := pullWorkspaceWithForce(*server, dest, *sessionName, "cos", credentialName, token, commit, force); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			RecordHistory(server.Name, *sessionName, fmt.Sprintf("cos pull -> %s", dest))
			break
		}
		if err := pullWorkspaceWithForce(*server, dest, *sessionName, "gateway", "", "", "", force); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		RecordHistory(server.Name, *sessionName, fmt.Sprintf("pull -> %s", dest))

	case "clean":
		var target, workspace, cleanSession string
		cleanFlag := flag.NewFlagSet("clean", flag.ContinueOnError)
		cleanFlag.StringVar(&target, "target", "", "Target server name")
		cleanFlag.StringVar(&workspace, "workspace", "", "Workspace name to clean (defaults to explicit -session when omitted)")
		cleanFlag.StringVar(&cleanSession, "session", "", "Session ID (can also be set before subcommand)")
		if helpShown, err := parseFlagSetWithHelp(cleanFlag, cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		if cleanSession != "" && *sessionName == "" {
			*sessionName = cleanSession
		}

		if target == "" {
			fmt.Fprintln(os.Stderr, "Error: --target is required")
			cleanFlag.SetOutput(os.Stderr)
			cleanFlag.Usage()
			os.Exit(2)
		}
		resolvedWorkspace, err := resolveCleanWorkspace(workspace, *sessionName)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			cleanFlag.SetOutput(os.Stderr)
			cleanFlag.Usage()
			os.Exit(2)
		}
		workspace = resolvedWorkspace
		requireConfig(configErr)

		server := findServer(servers, target)
		if server == nil {
			fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
			os.Exit(1)
		}
		*sessionName = resolveSession(*sessionName)

		token := mustResolveToken(*server)
		client := NewMCPClient(*server, ss, *sessionName, *verbose)
		client.Token = token
		defer client.Close()

		if err := Clean(client, workspace); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		RecordHistory(server.Name, *sessionName, fmt.Sprintf("clean workspace=%s", workspace))

	case "upgrade":
		if len(cmdArgs) > 0 && isFleetUpgradeSubcommand(cmdArgs[0]) {
			runFleetUpgradeCommand(cmdArgs[0], cmdArgs[1:], servers, configErr)
			break
		}
		var target, image, mode, namespace, workload, container, release, upgradeSession, sourceCommit, ciURL string
		var dryRun, rollback, allowMissingRollbackBaseline bool
		upgradeFlag := flag.NewFlagSet("upgrade", flag.ContinueOnError)
		upgradeFlag.StringVar(&target, "target", "", "Configured Gateway target")
		upgradeFlag.StringVar(&image, "image", "", "doops-agent image, repository:tag or repository@sha256:<digest>")
		upgradeFlag.StringVar(&mode, "mode", "auto", "Agent upgrade mode: auto, k8s, or docker (auto detects Helm K8s or standalone Docker; external SSH hosts may also use backend/scripts/release-host-agent.sh)")
		upgradeFlag.StringVar(&namespace, "namespace", "", "Optional namespace (K8s namespace, or docker for standalone Docker)")
		upgradeFlag.StringVar(&workload, "workload", "", "Optional K8s deployment name or Docker container name")
		upgradeFlag.StringVar(&container, "container", "", "Container name (K8s: doops-agent; Docker: target container name, auto-discovered when omitted)")
		upgradeFlag.StringVar(&release, "release", "", "Optional Helm release; discovered when omitted")
		upgradeFlag.StringVar(&upgradeSession, "session", "", "Session ID")
		upgradeFlag.StringVar(&sourceCommit, "source-commit", "", "Optional full CI source commit recorded with the upgrade audit")
		upgradeFlag.StringVar(&ciURL, "ci-url", "", "Optional HTTPS CI record URL without credentials, query or fragment")
		upgradeFlag.BoolVar(&dryRun, "dry-run", false, "Preview parameters only; does not verify live release, mounts or permissions, or create a Job")
		upgradeFlag.BoolVar(&rollback, "rollback", false, "Restore the previous verified revision and check its recorded release commit")
		upgradeFlag.BoolVar(&allowMissingRollbackBaseline, "allow-missing-rollback-baseline", false, "Proceed when the image an automatic rollback would restore is gone from the registry; the automatic rollback can then not restore the backup")
		upgradeFlag.Usage = func() {
			w := upgradeFlag.Output()
			fmt.Fprintln(w, "Usage:")
			fmt.Fprintln(w, "  doops [-session <s>] upgrade --target <t> (--image <ref> | --rollback) [flags]   Single-target Agent upgrade/rollback")
			fmt.Fprintln(w, "  doops upgrade status   --target <admin-t> [--json]                               Fleet version matrix & overview")
			fmt.Fprintln(w, "  doops upgrade release  <list|add|delete> --target <admin-t> [flags]              Manage release catalog")
			fmt.Fprintln(w, "  doops upgrade policy   <list|set|delete> --target <admin-t> [flags]              Manage cluster upgrade policies")
			fmt.Fprintln(w, "  doops upgrade rollout  <create|status|resume|cancel|rollback> --target <admin-t> Manage staged fleet rollouts")
			fmt.Fprintln(w, "  doops upgrade discover --target <admin-t> --cluster <c> --instance <i> [flags]   Discover workload via delegate")
			fmt.Fprintln(w, "\nSingle-target flags:")
			upgradeFlag.PrintDefaults()
		}
		if helpShown, err := parseFlagSetWithHelp(upgradeFlag, cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		if upgradeSession != "" && *sessionName == "" {
			*sessionName = upgradeSession
		}
		if target == "" || (image == "" && !rollback) {
			fmt.Fprintln(os.Stderr, "Error: --target is required; also provide --image unless using --rollback")
			upgradeFlag.SetOutput(os.Stderr)
			upgradeFlag.Usage()
			os.Exit(2)
		}
		requireConfig(configErr)
		server := findServer(servers, target)
		if server == nil {
			fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
			os.Exit(1)
		}
		*sessionName = resolveSession(*sessionName)
		if err := UpgradeAgents(*server, UpgradeOptions{
			Image:                        image,
			Mode:                         mode,
			Namespace:                    namespace,
			Workload:                     workload,
			Container:                    container,
			Release:                      release,
			DryRun:                       dryRun,
			Rollback:                     rollback,
			Session:                      *sessionName,
			SourceCommit:                 sourceCommit,
			CIURL:                        ciURL,
			AllowMissingRollbackBaseline: allowMissingRollbackBaseline,
		}, *verbose); err != nil {
			os.Exit(writeCLIError(err))
		}

	case "check":
		var target, deployment, namespace, image, checkSession string
		checkFlag := flag.NewFlagSet("check", flag.ContinueOnError)
		checkFlag.StringVar(&target, "target", "", "Target server name")
		checkFlag.StringVar(&deployment, "deployment", "", "Deployment name (e.g. openwork)")
		checkFlag.StringVar(&namespace, "namespace", "default", "Kubernetes namespace (e.g. apps)")
		checkFlag.StringVar(&image, "image", "", "Image name (e.g. registry.example.com/apps/demo)")
		checkFlag.StringVar(&checkSession, "session", "", "Session ID (can also be set before subcommand)")
		if helpShown, err := parseFlagSetWithHelp(checkFlag, cmdArgs, os.Stdout); err != nil {
			os.Exit(writeCLIError(err))
		} else if helpShown {
			return
		}
		if checkSession != "" && *sessionName == "" {
			*sessionName = checkSession
		}

		if target == "" || deployment == "" || image == "" {
			fmt.Fprintln(os.Stderr, "Error: --target, --deployment and --image are required")
			checkFlag.SetOutput(os.Stderr)
			checkFlag.Usage()
			os.Exit(2)
		}
		requireConfig(configErr)

		server := findServer(servers, target)
		if server == nil {
			fmt.Fprintln(os.Stderr, targetNotFound(servers, target))
			os.Exit(1)
		}
		*sessionName = resolveSession(*sessionName)

		token := mustResolveToken(*server)
		client := NewMCPClient(*server, ss, *sessionName, *verbose)
		client.Token = token
		defer client.Close()

		if err := CheckDeployment(client, namespace, deployment, image); err != nil {
			os.Exit(writeCLIError(err))
		}
		RecordHistory(server.Name, *sessionName, fmt.Sprintf("check %s/%s", namespace, deployment))

	default:
		fmt.Fprintln(os.Stderr, unknownCommand(command))
		os.Exit(1)
	}
}

func printConfigError(out io.Writer, err error) {
	fmt.Fprintf(out, "Error: no doops node config found: %v\n", err)
	fmt.Fprintln(out, "First login (discovers visible targets): doops login --gateway <gateway-url>")
	fmt.Fprintln(out, "To pin a route first: doops add --name <name> --gateway <gateway-url> --cluster <cluster> --instance <instance>")
}
