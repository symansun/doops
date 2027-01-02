"use client"

import type { RpcEvent } from "../core/client.ts"
import { DEFAULT_FILE_LIBRARY_ROOT, FL_PROBE_BEGIN } from "../files/file-library.ts"
import { demoCreateBackgroundTask } from "./admin-fleet.ts"
import {
  DEMO_SETTINGS_JSON,
  demoDeletePath,
  demoEnsureDirectory,
  demoFileContent,
  demoFileLibraryProbeOutput,
  demoListMachineSFTP,
  demoListing,
  demoReadMachineSFTPFile,
  demoRenamePath,
  demoWriteFile,
} from "./file-library.ts"
import { demoApplyReply, demoAssistantReply, sleep } from "./world.ts"

function demoToolError(onEvent: (ev: RpcEvent) => void, message: string): never {
  onEvent({ type: "error", error: message })
  onEvent({ type: "done" })
  throw new Error(message)
}

async function emitChunks(
  chunks: string[],
  onEvent: (ev: RpcEvent) => void,
  signal?: AbortSignal,
  delay = 160,
) {
  onEvent({ type: "open" })
  for (const c of chunks) {
    signal?.throwIfAborted()
    await sleep(delay)
    signal?.throwIfAborted()
    onEvent({ type: "output", data: c })
  }
}

function unquoteShellArg(raw: string): string {
  const trimmed = raw.trim()
  if ((trimmed.startsWith("'") && trimmed.endsWith("'")) || (trimmed.startsWith('"') && trimmed.endsWith('"'))) {
    return trimmed.slice(1, -1).replace(/'\\''/g, "'")
  }
  return trimmed
}

function shellOutput(cmd: string): string[] {
  const c = cmd.trim()

  if (c.includes(FL_PROBE_BEGIN)) {
    return [demoFileLibraryProbeOutput()]
  }

  const lsMatch = c.match(/(?:^|;\s*)ls\s+-1Ap\s+(?:"([^"]+)"|'([^']+)'|(\S+))/)
  if (lsMatch) {
    const dir = lsMatch[1] || lsMatch[2] || lsMatch[3] || "/"
    return demoListing(dir)
  }

  const mkdirOnlyMatch = c.match(/^mkdir\s+-p\s+--?\s*(.+)$/) || c.match(/^mkdir\s+-p\s+(.+)$/)
  if (mkdirOnlyMatch && !c.includes(";")) {
    const targetDir = unquoteShellArg(mkdirOnlyMatch[1])
    if (targetDir.startsWith("/")) demoEnsureDirectory(targetDir)
    return [""]
  }

  const rmMatch = c.match(/^rm\s+-rf\s+--\s+(.+)$/)
  if (rmMatch) {
    const targetPath = unquoteShellArg(rmMatch[1])
    if (targetPath.startsWith("/")) demoDeletePath(targetPath)
    return [""]
  }

  const mvMatch = c.match(/mv\s+-n\s+--\s+('[^']+'|"[^"]+"|\S+)\s+('[^']+'|"[^"]+"|\S+)/)
  if (mvMatch) {
    const src = unquoteShellArg(mvMatch[1])
    const dst = unquoteShellArg(mvMatch[2])
    if (!demoRenamePath(src, dst)) {
      return ["rename failed: target exists\n"]
    }
    return [""]
  }

  if (c.includes("__DOOPS_STAT_BEGIN__")) {
    const pathMatch = c.match(/P=('[^']+'|"[^"]+"|\S+)/)
    const filePath = pathMatch ? unquoteShellArg(pathMatch[1]) : ""
    const size = demoFileContent(filePath).length
    return [`__DOOPS_STAT_BEGIN__\nKIND=file\nSIZE=${size}\n__DOOPS_STAT_END__\n`]
  }

  if (/^set -eu\ncommand -v buildctl/.test(c)) {
    return [
      "#1 [internal] load build definition from Dockerfile\n",
      "#5 exporting to image\n",
      `#5 exporting manifest sha256:${"4f".repeat(32)} done\n`,
      "(演示模式) 已模拟镜像构建校验流程，未触达真实节点。\n",
    ]
  }
  if (/^set -eu\ncommand -v timeout/.test(c) && /skopeo/.test(c)) {
    const synced = [...c.matchAll(/echo "([^"\s]+) manifest_digest=/g)].map((m) => m[1])
    const lines = [
      "Getting image source signatures\n",
      `Copying blob sha256:${"1a".repeat(32)} done\n`,
      "Writing manifest to image destination\n",
    ]
    if (synced.length) {
      for (const ref of synced) lines.push(`${ref} manifest_digest=sha256:${"9e".repeat(32)}\n`)
    } else if (/manifest_digest=/.test(c)) {
      lines.push(`manifest_digest=sha256:${"9e".repeat(32)}\n`)
    }
    lines.push("(演示模式) 已模拟不可变摘要镜像同步。\n")
    return lines
  }
  if (/find .* -printf/.test(c)) {
    return ["d\tartifacts\n", "f\tREADME.md\n", "f\toutput.md\n"]
  }
  if (/git -C .* rev-parse --is-inside-work-tree/.test(c)) {
    return ["git\tready\n", " M output.md\n", "?? artifacts/result.md\n"]
  }
  if (/git -C .* show HEAD:/.test(c)) {
    return ["# Previous result\n\nThe previous workspace result is available here.\n"]
  }
  if (/git -C .* rev-parse HEAD/.test(c)) {
    return ["branch\tmain\n", "head\t0123456789abcdef0123456789abcdef01234567\n"]
  }
  if (/git -C .* log -n/.test(c)) {
    return ["0123456789abcdef0123456789abcdef01234567\t2026-10-11T08:00:00Z\tdoops\tCreate workspace result\n"]
  }
  if (/grep -RFil/.test(c)) {
    const root = c.match(/\/root\/ws\/[A-Za-z0-9._-]+/)?.[0] || "/root/ws/demo-session"
    return [`${root}/output.md\n`, `${root}/artifacts/result.md\n`]
  }
  if (/do-agent\s+--version/.test(c)) {
    return ["doagent 0.5.7 (acp-events/v1, trusted_result_attestation=true)\n"]
  }
  if (/uptime|^top|load/.test(c)) {
    return [" 09:14:32 up 18 days,  3:21,  1 user,  load average: 0.18, 0.12, 0.09\n"]
  }
  if (/df(\s|$)/.test(c)) {
    return [
      "Filesystem      Size  Used Avail Use% Mounted on\n",
      "/dev/vda1        80G   28G   49G  37% /\n",
      "/dev/vdb1       100G   24G   76G  24% /data/doops\n",
    ]
  }
  if (/free|mem/.test(c)) {
    return [
      "               total        used        free      shared  buff/cache   available\n",
      "Mem:          15.6Gi       5.4Gi       2.2Gi       180Mi       8.0Gi       9.8Gi\n",
    ]
  }
  if (/systemctl status|service/.test(c)) {
    return [
      "● cloud-portal.service - Cloud Portal Gateway Service\n",
      "   Loaded: loaded (/etc/systemd/system/cloud-portal.service; enabled)\n",
      "   Active: active (running) since Mon 2026-12-06 03:11:40 UTC; 18 days ago\n",
      " Main PID: 1287 (cloud-portal)\n",
      "   Memory: 184.2M\n",
    ]
  }
  if (/docker ps|docker container/.test(c)) {
    return [
      "CONTAINER ID   IMAGE                                        STATUS         PORTS                  NAMES\n",
      "a1b2c3d4e5f6   harbor.acme.example/apps/cloud-portal:2.4.2  Up 5 days      0.0.0.0:8080->8080/tcp cloud-portal\n",
      "f6e5d4c3b2a1   nginx:1.27-alpine                            Up 5 days      0.0.0.0:80->80/tcp     nginx-gateway\n",
    ]
  }
  if (/ls(\s|$)/.test(c)) {
    return ["bin  conf  data  logs  releases  current -> releases/2.4.2\n"]
  }
  if (/whoami/.test(c)) return ["doops\n"]
  if (/uname/.test(c)) return ["Linux web-01 6.8.0-49-generic #49-Ubuntu SMP x86_64 GNU/Linux\n"]
  return ["(演示模式) 命令已在沙箱模拟执行，返回示例输出。\n"]
}

function demoK8sResourceJson(kind: string, namespace: string): string {
  type DemoResource = {
    metadata: { name: string; namespace?: string; creationTimestamp: string }
    spec?: object
    status: object
  }
  const resources: Record<string, DemoResource[]> = {
    nodes: [
      { metadata: { name: "node-web-01", creationTimestamp: "2026-08-19T08:00:00Z" }, status: { capacity: { cpu: "16", memory: "32Gi" }, conditions: [{ type: "Ready", status: "True" }] } },
      { metadata: { name: "node-web-02", creationTimestamp: "2026-08-19T08:00:00Z" }, status: { capacity: { cpu: "16", memory: "32Gi" }, conditions: [{ type: "Ready", status: "True" }] } },
      { metadata: { name: "node-gpu-01", creationTimestamp: "2026-08-19T08:00:00Z" }, status: { capacity: { cpu: "64", memory: "512Gi", "nvidia.com/gpu": "2" }, conditions: [{ type: "Ready", status: "True" }] } },
    ],
    namespaces: [
      { metadata: { name: "apps", creationTimestamp: "2026-09-01T08:00:00Z" }, status: { phase: "Active" } },
      { metadata: { name: "auth", creationTimestamp: "2026-09-01T08:00:00Z" }, status: { phase: "Active" } },
      { metadata: { name: "doops-system", creationTimestamp: "2026-09-01T08:00:00Z" }, status: { phase: "Active" } },
      { metadata: { name: "monitoring", creationTimestamp: "2026-09-01T08:00:00Z" }, status: { phase: "Active" } },
    ],
    deployments: [
      { metadata: { name: "cloud-portal", namespace: "apps", creationTimestamp: "2026-10-29T08:00:00Z" }, spec: { replicas: 2 }, status: { readyReplicas: 2, availableReplicas: 2 } },
      { metadata: { name: "report-worker", namespace: "apps", creationTimestamp: "2026-10-27T08:00:00Z" }, spec: { replicas: 1 }, status: { readyReplicas: 1, availableReplicas: 1 } },
      { metadata: { name: "sso-gateway", namespace: "auth", creationTimestamp: "2026-10-26T08:00:00Z" }, spec: { replicas: 2 }, status: { readyReplicas: 2, availableReplicas: 2 } },
      { metadata: { name: "doops-agent", namespace: "doops-system", creationTimestamp: "2026-10-25T08:00:00Z" }, spec: { replicas: 1 }, status: { readyReplicas: 1, availableReplicas: 1 } },
    ],
    pods: [
      { metadata: { name: "cloud-portal-7c9d8f-2xk4p", namespace: "apps", creationTimestamp: "2026-12-20T08:00:00Z" }, status: { phase: "Running", containerStatuses: [{ ready: true }] } },
      { metadata: { name: "cloud-portal-7c9d8f-q8mzn", namespace: "apps", creationTimestamp: "2026-12-20T08:00:00Z" }, status: { phase: "Running", containerStatuses: [{ ready: true }] } },
      { metadata: { name: "report-worker-7b8d", namespace: "apps", creationTimestamp: "2026-12-18T08:00:00Z" }, status: { phase: "Running", containerStatuses: [{ ready: true, restartCount: 6 }] } },
      { metadata: { name: "sso-gateway-6f4b2-9m1k", namespace: "auth", creationTimestamp: "2026-12-19T08:00:00Z" }, status: { phase: "Running", containerStatuses: [{ ready: true }] } },
    ],
  }
  const items = resources[kind] || []
  const scoped = namespace && (kind === "pods" || kind === "deployments")
  return JSON.stringify({
    apiVersion: "v1",
    kind: "List",
    items: scoped ? items.filter((item) => item.metadata.namespace === namespace) : items,
  }) + "\n"
}

function k8sOutput(args: Record<string, unknown>): string[] {
  const ns = String(args.namespace || "apps")
  const resource = String(args.resource || "deployment/cloud-portal")
  const name = String(args.name || "")
  switch (args.operation) {
    case "get":
      if (args.output === "json") return [demoK8sResourceJson(String(args.kind), String(args.namespace || ""))]
      if (/^nodes?$/.test(String(args.kind))) {
        return [
          "NAME          STATUS   ROLES           AGE   VERSION\n",
          "node-web-01   Ready    control-plane   92d   v1.30.4\n",
          "node-web-02   Ready    <none>          92d   v1.30.4\n",
          "node-gpu-01   Ready    gpu-worker      92d   v1.30.4\n",
        ]
      }
      return [
        "NAME                        READY   STATUS    RESTARTS   AGE\n",
        "cloud-portal-7c9d8f-2xk4p   1/1     Running   0          4d\n",
        "cloud-portal-7c9d8f-q8mzn   1/1     Running   0          4d\n",
        "report-worker-7b8d          1/1     Running   6          6d\n",
      ]
    case "describe":
      return [`Name:         ${name}\n`, `Namespace:    ${ns}\n`, "Status:       Running\n", "Events:       <none>\n"]
    case "logs":
      return [
        `[演示] ${resource} 最近日志\n`,
        "2026-12-24T08:00:01Z INFO  cloud-portal listening on :8080\n",
        "2026-12-24T08:00:05Z INFO  GET /healthz 200 1ms\n",
      ]
    case "events":
      return [
        "LAST SEEN   TYPE     REASON              OBJECT                    MESSAGE\n",
        "2m          Normal   ScalingReplicaSet   deployment/cloud-portal   Scaled up replica set cloud-portal-7c9d8f to 2\n",
      ]
    case "top":
      return args.kind === "nodes"
        ? ["NAME          CPU(cores)   CPU%   MEMORY(bytes)   MEMORY%\n", "node-web-02   9120m        57%    26800Mi         83%\n"]
        : ["NAME                        CPU(cores)   MEMORY(bytes)\n", "cloud-portal-7c9d8f-2xk4p   42m          312Mi\n"]
    case "rollout-status":
      return [`deployment "${resource.split("/")[1] || resource}" successfully rolled out\n`]
    case "configmap-keys":
      return [
        "NAMESPACE   NAME                  KEYS\n",
        `${ns}        cloud-portal-config   LOG_LEVEL,app.yaml\n`,
      ]
    case "helm-list":
      return [JSON.stringify([{ name: "cloud-portal", namespace: ns, revision: "14", status: "deployed", chart: "cloud-portal-2.4.2", app_version: "2.4.2" }]) + "\n"]
    case "helm-history":
      return [JSON.stringify([{ revision: 13, status: "superseded", chart: "cloud-portal-2.4.1" }, { revision: 14, status: "deployed", chart: "cloud-portal-2.4.2" }]) + "\n"]
    case "helm-status":
      return [JSON.stringify({ name: name || "cloud-portal", namespace: ns, info: { status: "deployed" }, version: 14 }) + "\n"]
    case "helm-values":
      return ["image.repository\n", "image.tag\n", "replicaCount\n", "resources.limits.memory\n"]
    case "rollout-restart":
      return [`[演示] ${resource} restarted（未操作真实集群）\n`]
    case "scale":
      return [`[演示] ${resource} scaled to ${args.replicas}（未操作真实集群）\n`]
    case "cordon":
    case "uncordon":
      return [`[演示] node/${name} ${args.operation}ed（未操作真实集群）\n`]
    case "delete-pod":
      return [`[演示] pod "${name}" deleted（未操作真实集群）\n`]
    default:
      return ["(演示模式) Kubernetes 操作已模拟执行\n"]
  }
}

export async function demoCallTool(
  opts: { cluster?: string; instance?: string; tool: string; arguments: Record<string, unknown>; signal?: AbortSignal },
  onEvent: (ev: RpcEvent) => void,
): Promise<void> {
  const { tool, arguments: args, signal } = opts

  if (tool === "doops_bg" && args.detach === true) {
    const cluster = opts.cluster || "prod-cn"
    const instance = opts.instance || "web-01"
    const command = String(args.command || args.cmd || "sleep 60")
    const session = String(args.session_id || "console-demo")
    const created = demoCreateBackgroundTask({ cluster, instance, session, command })
    onEvent({ type: "open" })
    onEvent({ type: "background_task", audit_id: created.audit_id, operation_id: created.operation_id })
    onEvent({
      type: "capabilities",
      capabilities: { gatewayProtocols: { detachedBackground: { schemaVersion: "doops.sh/detached-background/v1" } } },
    })
    await emitChunks([`Task submitted.\nTaskID: ${created.task_id}\nPID: 4213\n`, "running…\n"], onEvent, signal, 120)
    onEvent({
      type: "result",
      result: { content: [{ type: "text", text: `Task complete.\nTaskID: ${created.task_id}\nExitCode: 0` }] },
    })
    onEvent({ type: "done" })
    return
  }

  if (tool === "doops_shell") {
    const cmd = String(args.command || args.cmd || "")
    await emitChunks(shellOutput(cmd), onEvent, signal, 90)
    onEvent({ type: "result", result: { content: [{ type: "text", text: "exit code: 0" }] } })
    onEvent({ type: "done" })
    return
  }

  if (tool === "doops_ssh_sftp") {
    onEvent({ type: "open" })
    const op = String(args.op || "list")
    if (op === "read") {
      const data = await demoReadMachineSFTPFile(String(args.path || "/"))
      onEvent({ type: "result", result: { structuredContent: data } })
    } else {
      const data = await demoListMachineSFTP(String(args.path || "/"))
      onEvent({ type: "result", result: { structuredContent: data } })
    }
    onEvent({ type: "done" })
    return
  }

  if (tool === "doops_node_info") {
    if (args.section === "admission") {
      onEvent({ type: "open" })
      await sleep(80)
      const busy = opts.instance === "web-02"
      const current = {
        limit: 4,
        inUse: busy ? 4 : 1,
        available: busy ? 0 : 3,
        holders: busy
          ? [{ sessionId: "console-aa11bb22", turnId: "turn-01" }, { sessionId: "deploy-zz99", turnId: "turn-02" }]
          : [{ sessionId: "console-a1b2c3d4", turnId: "turn-09" }],
        queues: busy ? [{ sessionId: "release-wait-03", queued: 1 }] : [],
      }
      onEvent({ type: "result", result: { content: [{ type: "text", text: JSON.stringify(current, null, 2) }] } })
      onEvent({ type: "done" })
      return
    }
    await emitChunks(
      [
        "Linux web-01 6.8.0-49-generic #49-Ubuntu SMP x86_64 GNU/Linux\n",
        "uptime: 18 days, 03:12, load average: 0.18, 0.22, 0.19\n",
        "free -m: total 15872 MiB, used 5530 MiB, available 9820 MiB\n",
        "df -h /: /dev/vda1 80G 28G 49G 37% /\n",
        "df -h /data/doops: /dev/vdb1 100G 24G 76G 24% /data/doops (ext4 persistent)\n",
        "kubectl: OK v1.30.4\n",
        "helm: OK v3.16.2\n",
        "container-runtime: docker 27.3.1\n",
        "skopeo: OK 1.16\n",
        "kubeconfig: OK\n",
      ],
      onEvent,
      signal,
      80,
    )
    onEvent({ type: "result", result: { content: [{ type: "text", text: "Operation complete." }] } })
    onEvent({ type: "done" })
    return
  }

  if (tool === "doops_database_inventory") {
    const { cluster, instance } = opts
    if (!cluster || !instance) throw new Error("数据库发现需要指定目标")
    const candidates = [
      { service: "orders-postgres", engine: "postgres", port: 5432, database_name: "cloud_core" },
      { service: "billing-mysql", engine: "mysql", port: 3306, database_name: "settlement" },
      { service: "audit-mongodb", engine: "mongodb", port: 27017 },
    ].map((row) => ({
      ...row,
      cluster,
      instance,
      namespace: "data",
      source: "StatefulSet",
      host: `${row.service}.data.svc`,
      database_asset_id: `dbscan_${cluster}_${instance}_data_${row.service}_${row.engine}`,
      status: row.database_name ? "candidate" : "needs_database_name_or_credential",
    }))
    onEvent({ type: "result", result: { content: [{ type: "text", text: JSON.stringify({ status: "discovered", candidates }) }] } })
    onEvent({ type: "done" })
    return
  }

  if (tool === "doops_k8s") {
    await emitChunks(k8sOutput(args), onEvent, signal, 80)
    onEvent({ type: "result", result: { content: [{ type: "text", text: "Kubernetes operation complete." }] } })
    onEvent({ type: "done" })
    return
  }

  if (tool === "doops_agent_prompt") {
    if (args.mode === "metadata") {
      onEvent({
        type: "result",
        result: { content: [{ type: "text", text: JSON.stringify({ status: "connected", model: JSON.parse(DEMO_SETTINGS_JSON).model }) }] },
      })
      onEvent({ type: "done" })
      return
    }
    if (args.operation === "apply") {
      await emitChunks(
        ["[演示] 已核验目标授权与受管凭据元数据引用。\n", "[演示工具] mcp_doops_helm upgrade-install (trusted_result_attestation=true)\n"],
        onEvent,
        signal,
        140,
      )
      onEvent({ type: "output", kind: "assistant_delta", data: demoApplyReply() })
      onEvent({ type: "result", result: { content: [{ type: "text", text: "Operation complete." }] } })
      onEvent({ type: "done" })
      return
    }
    const prompt = String(args.instruction || args.prompt || args.task || "")
    const p = prompt.toLowerCase()
    if (p.includes("asset-inventory") || p.includes("资产编目") || p.includes("资产需求")) {
      const plan = {
        intent: "change",
        scope: "prod-cn/web-01",
        status: "previewed",
        plan_id: "demo-asset-plan-1",
        requires_confirmation: true,
        assets: [{ endpoint: "catalog", kind: "database", name: "订单核心主库", environment: "生产" }],
        changes: [
          {
            endpoint: "catalog",
            operation: "create",
            kind: "database",
            name: "订单核心主库",
            environment: "生产",
            details: { engine: "PostgreSQL", host: "orders-db.data.svc", port: "5432", database: "cloud_core" },
          },
        ],
        checks: ["目标范围已解析", "资产字段已脱敏", "等待用户明确确认"],
        errors: [],
      }
      onEvent({ type: "result", result: { content: [{ type: "text", text: JSON.stringify(plan) }] } })
      onEvent({ type: "done" })
      return
    }
    const summary = demoAssistantReply(prompt)
    const chunks = [
      `[plan] 收到任务：${prompt.slice(0, 80)}\n`,
      "[step 1/2] 读取会话工作区 target.json 与关联受管资源状态…\n",
      "[step 2/2] 汇总只读证据与可执行建议…\n",
    ]
    await emitChunks(chunks, onEvent, signal, 160)
    onEvent({ type: "output", kind: "assistant_delta", data: summary })
    onEvent({ type: "result", result: { content: [{ type: "text", text: "Operation complete." }] } })
    onEvent({ type: "done" })
    return
  }

  if (tool === "doops_file_read") {
    const path = String(args.path || "")
    onEvent({ type: "open" })
    await sleep(90)
    onEvent({
      type: "result",
      result: { content: [{ type: "text", text: demoFileContent(path) }] },
    })
    onEvent({ type: "done" })
    return
  }

  if (tool === "doops_workspace_read") {
    const operation = String(args.operation || "")
    const path = String(args.path || "")
    const result =
      operation === "list"
        ? {
            entries: [
              { name: "artifacts", path: "artifacts", type: "directory" },
              { name: "README.md", path: "README.md", type: "file" },
              { name: "output.md", path: "output.md", type: "file" },
            ],
          }
        : operation === "changes"
          ? {
              gitStatus: "ready",
              gitAvailable: true,
              changes: [
                { name: "output.md", path: "output.md", status: "modified" },
                { name: "result.md", path: "artifacts/result.md", status: "created" },
              ],
            }
          : operation === "search"
            ? {
                entries: [
                  { name: "output.md", path: "output.md", type: "file" },
                  { name: "result.md", path: "artifacts/result.md", type: "file" },
                ],
                truncated: false,
              }
            : operation === "diff"
              ? {
                  path,
                  baseline: "0123456789abcdef0123456789abcdef01234567",
                  gitStatus: "ready",
                  stale: false,
                  before: {
                    present: true,
                    content: "# Previous result\n\nThe previous workspace result is available here.\n",
                    encoding: "utf-8",
                    truncated: false,
                  },
                  after: { present: true, content: demoFileContent(path), encoding: "utf-8", truncated: false },
                }
              : operation === "git-summary"
                ? { branch: "main", clean: false, detached: false, head: "0123456789abcdef0123456789abcdef01234567", refs: [], status: "ready" }
                : operation === "git-log"
                  ? {
                      commits: [
                        {
                          oid: "0123456789abcdef0123456789abcdef01234567",
                          authoredAt: "2026-10-11T08:00:00Z",
                          author: "doops",
                          subject: "Create workspace result",
                          parents: [],
                        },
                      ],
                      cursor: null,
                      ref: String(args.ref || "HEAD"),
                      truncated: false,
                    }
                  : {
                      path,
                      content: demoFileContent(path),
                      encoding: "utf-8",
                      contentType: "text/markdown",
                      bytes: demoFileContent(path).length,
                      truncated: false,
                      binary: false,
                    }
    onEvent({ type: "result", result: { content: [{ type: "text", text: JSON.stringify(result) }] } })
    onEvent({ type: "done" })
    return
  }

  if (tool === "doops_file_write") {
    onEvent({ type: "open" })
    await sleep(100)
    const rawPath = String(args.path || "").trim()
    const content = String(args.content ?? "")
    if (rawPath) {
      const fullPath = rawPath.startsWith("/")
        ? rawPath
        : args.session_id
          ? `/root/ws/${String(args.session_id)}/${rawPath}`
          : `${DEFAULT_FILE_LIBRARY_ROOT}/${rawPath}`
      demoWriteFile(fullPath, content)
    }
    onEvent({
      type: "result",
      result: { content: [{ type: "text", text: "写入成功（已保存在演示会话内存中）" }] },
    })
    onEvent({ type: "done" })
    return
  }

  if (tool === "doops_clean_workspace") {
    onEvent({ type: "open" })
    await sleep(120)
    signal?.throwIfAborted()
    const workspace = String(args.workspace || "").trim()
    if (!workspace || workspace === "." || workspace.includes("..") || /[\\/]/.test(workspace)) {
      demoToolError(onEvent, `unsafe session id: ${JSON.stringify(workspace)}`)
    }
    demoDeletePath(`/root/ws/${workspace}`)
    onEvent({ type: "result", result: { content: [{ type: "text", text: `Cleaned workspace and bare repo: ${workspace}` }] } })
    onEvent({ type: "done" })
    return
  }

  onEvent({ type: "open" })
  await sleep(90)
  onEvent({ type: "result", result: { content: [{ type: "text", text: "(演示模式) 已执行" }] } })
  onEvent({ type: "done" })
}
