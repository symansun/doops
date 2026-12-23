import assert from "node:assert/strict"
import test from "node:test"
import {
  buildIntentSuggestions,
  buildResourceOptionsFromSnapshot,
  composeResourceTaskPrompt,
  extractCatalogEnvironments,
  extractReferencedSkillSlugs,
  planAgentIntentDispatch,
  rankAgentResourceOptions,
  resolveDispatchTargets,
  toComposerReference,
} from "./agent-resource-mentions.ts"

const CURRENT_TARGET = { cluster: "prod-cn", instance: "web-01" }

test("buildResourceOptionsFromSnapshot builds zero-secret @resource options across all asset types and deduplicates manifest overlap", () => {
  const options = buildResourceOptionsFromSnapshot({
    currentTarget: CURRENT_TARGET,
    catalog: [
      {
        id: "repo-1",
        kind: "repository",
        name: "教务门户源码",
        environment: "生产",
        cluster: "prod-cn",
        instance: "web-01",
        details: {
          provider: "CNB",
          url: "https://cnb.cool/edu/edu-portal",
          default_branch: "main",
          credential_ref: "git-cnb-edu",
        },
      },
      {
        id: "db-1",
        kind: "database",
        name: "核心业务库",
        environment: "生产",
        cluster: "staging",
        instance: "db-01",
        details: {
          engine: "PostgreSQL",
          host: "secret-internal-pg.svc.local",
          port: "5432",
          database: "orders",
        },
      },
      {
        id: "img-1",
        kind: "image",
        name: "门户镜像",
        cluster: "prod-cn",
        instance: "web-01",
        details: { registry: "docker.cnb.cool", repository: "edu/portal", version: "1.2.3" },
      },
    ],
    machines: [
      { asset_id: "vm-web-01", name: "应用节点 01", address: "10.0.1.11", cpu_count: 8, memory_gib: 16, cluster: "prod-cn", instance: "web-01", tags: ["role=web"] },
    ],
    systems: [
      {
        asset_id: "sys-edu",
        name: "教务系统",
        owner: "张敏",
        deployments: [
          { cluster: "prod-cn", instance: "web-01", namespace: "edu", application: "edu-portal", database: "orders" },
          { cluster: "staging", instance: "db-01", namespace: "db", application: "pg-main" },
        ],
        websites: [
          { name: "教务门户", scheme: "https", domain: "portal.edu.example", path: "/", cluster: "prod-cn", instance: "web-01" },
        ],
      },
    ],
    clusters: [
      { asset_id: "k8s-prod", name: "生产集群", sources: [{ cluster: "prod-cn", instance: "web-01" }], namespaces: [{ name: "edu" }, { name: "ops" }] },
    ],
    credentials: [
      {
        id: "cred_1",
        name: "git-cnb-edu",
        type: "gitToken",
        scope: "platform",
        state: "active",
        bindings: [{ id: "b1", state: "active", scope: { cluster: "prod-cn", instance: "web-01", use: "gitCheckout" } }],
      },
    ],
    skills: [
      {
        slug: "inspect-host",
        name: "主机性能体检",
        description: "检查主机负载与磁盘",
        scope: "system",
        category: "inspection",
        enabled: true,
        file_count: 2,
        sha256: "abc",
        owner_id: "sys",
        owner_name: "sys",
        created_at_ms: 0,
        updated_at_ms: 0,
        run_count: 0,
        can_edit: false,
        can_delete: false,
        target_mode: "all",
      },
      {
        slug: "private-other-node",
        name: "未挂载技能",
        description: "不应对当前目标出现",
        scope: "custom",
        category: "ops",
        enabled: true,
        file_count: 1,
        sha256: "def",
        owner_id: "u1",
        owner_name: "u1",
        created_at_ms: 0,
        updated_at_ms: 0,
        run_count: 0,
        can_edit: true,
        can_delete: true,
        target_mode: "targets",
        target_bindings: [{ cluster: "other", instance: "node-9" }],
      },
    ],
    manifest: [
      { ref: "repository:repo-1", kind: "repository", name: "教务门户源码", state: "verified", source: ["catalog"] },
      { ref: "deployment:edu/edu-portal", kind: "deployment", name: "edu/edu-portal", state: "discovered", source: ["live"], attributes: { namespace: "edu" } },
    ],
  })

  // Unmounted skill is filtered out; overlapping manifest repository is deduplicated while live deployment stays.
  assert.ok(!options.some((o) => o.skillSlug === "private-other-node"))
  assert.equal(options.filter((o) => o.name === "教务门户源码").length, 1)
  assert.ok(options.some((o) => o.id === "manifest:deployment:edu/edu-portal"))

  // RES-01: Database modelText and description must NEVER expose raw host/port.
  const db = options.find((o) => o.id === "asset:database:db-1")
  assert.ok(db)
  assert.doesNotMatch(db.modelText, /secret-internal-pg\.svc\.local|5432/)
  assert.doesNotMatch(db.description, /secret-internal-pg\.svc\.local/)
  assert.match(db.modelText, /引擎=PostgreSQL/)
  assert.match(db.modelText, /库名=orders/)
  assert.equal(db.sourceLabel, "staging/db-01")
  assert.equal(db.onCurrentTarget, false)

  // Repository includes URL, branch, credential_ref without secrets.
  const repo = options.find((o) => o.id === "asset:repository:repo-1")
  assert.ok(repo)
  assert.match(repo.modelText, /https:\/\/cnb\.cool\/edu\/edu-portal/)
  assert.match(repo.modelText, /关联凭据=git-cnb-edu/)
  assert.equal(repo.sourceLabel, "当前目标")

  // Composer reference mapping preserves modelText & sourceLabel.
  const ref = toComposerReference(repo)
  assert.equal(ref.modelText, repo.modelText)
  assert.equal(ref.sourceLabel, "当前目标")
})

test("rankAgentResourceOptions boosts current-target items and matches Chinese aliases and coordinates", () => {
  const options = buildResourceOptionsFromSnapshot({
    currentTarget: CURRENT_TARGET,
    catalog: [
      { id: "r1", kind: "repository", name: "portal-remote", cluster: "other", instance: "node-2", details: { provider: "GitHub", url: "https://github.com/org/portal", default_branch: "main" } },
      { id: "r2", kind: "repository", name: "portal-local", cluster: "prod-cn", instance: "web-01", details: { provider: "CNB", url: "https://cnb.cool/org/portal", default_branch: "main" } },
    ],
  })
  const hits = rankAgentResourceOptions(options, "仓库 portal")
  assert.equal(hits.length, 2)
  assert.equal(hits[0].id, "asset:repository:r2")
})

test("resolveDispatchTargets and composeResourceTaskPrompt infer multi-target online Agents, offline warnings, skills, and bounded prompt", () => {
  const options = buildResourceOptionsFromSnapshot({
    currentTarget: CURRENT_TARGET,
    catalog: [
      { id: "r1", kind: "repository", name: "教务源码", cluster: "prod-cn", instance: "web-01", details: { provider: "CNB", url: "https://cnb.cool/edu/app", default_branch: "main" } },
      { id: "db1", kind: "database", name: "离线库", cluster: "staging", instance: "db-off", details: { engine: "MySQL", database: "edu" } },
    ],
    systems: [
      {
        asset_id: "sys-pending",
        name: "待接入业务",
        deployments: [{ cluster: "prod-cn", instance: "web-01", namespace: "apps", application: "web" }],
        websites: [
          { name: "待接入站", scheme: "https", domain: "pending.example", path: "/" },
        ],
      },
    ],
    skills: [
      {
        slug: "inspect-host",
        name: "主机体检",
        description: "检查主机",
        scope: "system",
        category: "inspection",
        enabled: true,
        file_count: 1,
        sha256: "x",
        owner_id: "sys",
        owner_name: "sys",
        created_at_ms: 0,
        updated_at_ms: 0,
        run_count: 0,
        can_edit: false,
        can_delete: false,
        target_mode: "all",
      },
    ],
  })

  const targets = [
    { key: "prod-cn/web-01", cluster: "prod-cn", instance: "web-01", status: "online" },
    { key: "staging/db-off", cluster: "staging", instance: "db-off", status: "offline" },
  ]
  const resolved = resolveDispatchTargets(options, targets, targets[0])
  assert.deepEqual(resolved.matchedOnline.map((t) => t.key), ["prod-cn/web-01"])
  assert.deepEqual(resolved.matchedOffline.map((t) => t.key), ["staging/db-off"])
  assert.equal(resolved.unboundResources.length, 1)
  assert.equal(resolved.unboundResources[0].resourceKind, "website")
  assert.equal(resolved.unboundResources[0].name, "待接入站")

  assert.deepEqual(extractReferencedSkillSlugs(options), ["inspect-host"])

  const prompt = composeResourceTaskPrompt([options[0]], "请核对当前分支并只读巡检状态")
  assert.match(prompt, /^\[引用资产:代码仓库\]/)
  assert.match(prompt, /请核对当前分支并只读巡检状态$/)

  const truncated = composeResourceTaskPrompt([options[0]], "A".repeat(9000), { maxChars: 200 })
  assert.ok(truncated.length <= 200)
  assert.ok(truncated.endsWith("…"))
})

test("@resource includes control-plane and nested knowledge-base documents while rejecting traversal", () => {
  const options = buildResourceOptionsFromSnapshot({
    currentTarget: CURRENT_TARGET,
    knowledgeDocuments: [
      "runbook.md",
      "../secret",
      "a/b/too-deep.md",
      {
        id: "kb_postmortem_1",
        path: "postmortems/2026-12-23-redis-oom.md",
        title: "Redis OOM 复盘",
        scope: "global",
        category: "postmortem",
        summary: "缓存未设置 TTL",
        tags: ["redis"],
      },
    ],
  })
  assert.equal(options.length, 2)
  assert.equal(options[0].resourceKind, "knowledge")
  assert.equal(options[0].mentionKind, "knowledge")
  assert.equal(options[0].name, "runbook.md")
  assert.match(options[0].modelText, /\[引用知识库\] 文档=runbook\.md.*mcp_doops_kb_read/)
  assert.equal(options[1].id, "kb:kb_postmortem_1")
  assert.match(options[1].modelText, /ID=kb_postmortem_1 \| 文档=postmortems\/2026-12-23-redis-oom\.md.*mcp_doops_kb_read/)
  const ranked = rankAgentResourceOptions(options, "知识库 runbook")
  assert.equal(ranked[0]?.id, "kb:runbook.md")
})

test("global skills do not drag currentTarget into cross-target dispatch and unbound machines route to ssh_machines", () => {
  const options = buildResourceOptionsFromSnapshot({
    currentTarget: CURRENT_TARGET,
    systems: [
      {
        asset_id: "sys-remote",
        name: "对外服务系统",
        websites: [
          { name: "远端站点", environment: "对外公开访问", scheme: "https", domain: "remote.example", path: "/", cluster: "staging", instance: "web-02" },
        ],
      },
    ],
    machines: [
      { asset_id: "vm-ssh-only", name: "无Agent堡垒机", address: "10.0.9.9", tags: ["ssh"] },
    ],
    skills: [
      {
        slug: "inspect-app-web",
        name: "网站可用性与证书巡检",
        description: "检查站点 HTTP 与 TLS 证书",
        scope: "system",
        category: "inspection",
        enabled: true,
        file_count: 1,
        sha256: "a",
        owner_id: "sys",
        owner_name: "sys",
        created_at_ms: 0,
        updated_at_ms: 0,
        run_count: 0,
        can_edit: false,
        can_delete: false,
        target_mode: "all",
      },
      {
        slug: "attack-surface-scan",
        name: "攻击面与安全头扫描",
        description: "扫描对外站点安全头与暴露面",
        scope: "system",
        category: "security",
        enabled: true,
        file_count: 1,
        sha256: "b",
        owner_id: "sys",
        owner_name: "sys",
        created_at_ms: 0,
        updated_at_ms: 0,
        run_count: 0,
        can_edit: false,
        can_delete: false,
        target_mode: "all",
      },
    ],
  })

  const targets = [
    { key: "prod-cn/web-01", cluster: "prod-cn", instance: "web-01", status: "online", mode: "host" },
    { key: "staging/web-02", cluster: "staging", instance: "web-02", status: "online", mode: "cluster" },
  ]

  // Global skill + remote website should route ONLY to staging/web-02, not currentTarget prod-cn/web-01.
  const webPlan = planAgentIntentDispatch({
    intent: "核查对外公开访问站点的 TLS 证书和安全头风险",
    catalog: options,
    targets,
    currentTarget: targets[0],
  })
  assert.equal(webPlan.route, "single_target_chat")
  assert.deepEqual(webPlan.activeTargets.map((t) => t.key), ["staging/web-02"])
  assert.deepEqual(webPlan.activeSkillSlugs.sort(), ["attack-surface-scan", "inspect-app-web"])

  // Unbound machine should route to ssh_batch with sshMachineIds rather than currentTarget.
  const sshPlan = planAgentIntentDispatch({
    intent: "巡检无Agent堡垒机的主机磁盘与负载",
    catalog: options,
    targets,
    currentTarget: targets[0],
  })
  assert.equal(sshPlan.route, "ssh_batch")
  assert.deepEqual(sshPlan.sshMachineIds, ["vm-ssh-only"])
  assert.deepEqual(sshPlan.activeTargets, [])

  assert.deepEqual(extractCatalogEnvironments(options), ["对外公开访问"])
  assert.ok(buildIntentSuggestions(options).length >= 2)
})

test("planAgentIntentDispatch expands business systems, warns on host-mode k8s mismatch and cross-target credentials", () => {
  const options = buildResourceOptionsFromSnapshot({
    currentTarget: CURRENT_TARGET,
    catalog: [
      { id: "db-orders", kind: "database", name: "orders", cluster: "staging", instance: "db-01", details: { engine: "PostgreSQL", database: "orders" } },
    ],
    systems: [
      {
        asset_id: "sys-edu",
        name: "教务系统",
        deployments: [
          { cluster: "prod-cn", instance: "web-01", namespace: "edu", application: "edu-portal", database: "orders" },
          { cluster: "staging", instance: "db-01", namespace: "db", application: "pg-main" },
        ],
      },
    ],
    clusters: [
      { asset_id: "k8s-prod", name: "生产集群", sources: [{ cluster: "prod-cn", instance: "web-01" }], namespaces: [{ name: "edu" }] },
    ],
    credentials: [
      {
        id: "cred-1",
        name: "git-prod",
        type: "gitToken",
        scope: "platform",
        state: "active",
        bindings: [{ id: "b1", state: "active", scope: { cluster: "prod-cn", instance: "web-01", use: "gitCheckout" } }],
      },
    ],
  })

  const targets = [
    { key: "prod-cn/web-01", cluster: "prod-cn", instance: "web-01", status: "online", mode: "host" },
    { key: "staging/db-01", cluster: "staging", instance: "db-01", status: "online", mode: "cluster" },
  ]

  const plan = planAgentIntentDispatch({
    intent: "排查教务系统异常",
    catalog: options,
    targets,
    currentTarget: targets[0],
    addedResourceIds: ["credential:git-prod"],
  })

  assert.equal(plan.route, "multi_target_run")
  assert.ok(plan.matchedResources.some((m) => m.option.id === "asset:cluster:k8s-prod" && m.reason === "业务系统关联集群"))
  assert.ok(plan.matchedResources.some((m) => m.option.id === "asset:database:db-orders" && m.reason === "业务系统关联数据库"))
  assert.ok(plan.warnings.some((w) => w.includes("主机模式 Agent")))
  assert.ok(plan.warnings.some((w) => w.includes("不会跨目标传递")))
})

test("D-13b: read-only cluster and database inspection never auto-selects high-risk remediation or mail governance skills", () => {
  const options = buildResourceOptionsFromSnapshot({
    currentTarget: { cluster: "prod-east", instance: "main", mode: "kubernetes" },
    clusters: [
      { asset_id: "cls-main", name: "华东主集群", sources: [{ cluster: "prod-east", instance: "main" }] },
    ],
    catalog: [
      { id: "db-ac", kind: "database", name: "agentcloud-mysql", cluster: "prod-east", instance: "main", details: { engine: "MySQL" } },
    ],
    skills: [
      { slug: "inspect-k8s-cluster", name: "Kubernetes 集群巡检 Skill", description: "k8s 集群节点与工作负载只读巡检", target_mode: "all", enabled: true },
      { slug: "inspect-database", name: "数据库健康巡检 Skill", description: "MySQL / Postgres 数据库连通性与慢查询巡检", target_mode: "all", enabled: true },
      { slug: "remediate-miner-cleanup", name: "挖矿与入侵残留应急止血、全节点并行清理与验收 Skill", description: "k8s 集群挖矿清理与应急止血", target_mode: "all", enabled: true },
      { slug: "doemail-governance", name: "邮件服务与域治理 Skill", description: "k8s 集群邮件服务与 SMTP/DKIM 域治理", target_mode: "all", enabled: true },
    ],
  })

  const targets = [
    { key: "prod-east/main", cluster: "prod-east", instance: "main", status: "online", mode: "kubernetes" },
  ]

  const plan = planAgentIntentDispatch({
    intent: "巡检华东主集群与 agentcloud-mysql 数据库连接健康状态",
    catalog: options,
    targets,
    currentTarget: targets[0],
  })

  const slugs = plan.recommendedSkills.map((s) => s.slug)
  assert.ok(slugs.includes("inspect-k8s-cluster"))
  assert.ok(slugs.includes("inspect-database"))
  assert.equal(slugs.includes("remediate-miner-cleanup"), false, "high-risk remediation skill must not auto-select for read-only check")
  assert.equal(slugs.includes("doemail-governance"), false, "mail/DNS governance skill must not auto-select for cluster/DB check")
})
