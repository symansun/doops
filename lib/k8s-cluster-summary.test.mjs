import assert from "node:assert/strict"
import test from "node:test"
import {
  buildClusterProjectOverview,
  classifyK8sNamespaceCategory,
  extractIPv4FromNodeName,
  extractK8sClusterArtifact,
  findK8sClusterSkillSlug,
  formatMillicores,
} from "./k8s-cluster-summary.ts"

test("classifyK8sNamespaceCategory distinguishes project, system, and empty namespaces", () => {
  assert.equal(classifyK8sNamespaceCategory("zhiyong", true), "project")
  assert.equal(classifyK8sNamespaceCategory("zhiyong", false), "empty")
  assert.equal(classifyK8sNamespaceCategory("kube-system", true), "system")
  assert.equal(classifyK8sNamespaceCategory("caas-system", true), "system")
  assert.equal(classifyK8sNamespaceCategory("cloudservice-unified-platform", false), "system")
  assert.equal(classifyK8sNamespaceCategory("logging", true), "system")
  assert.equal(extractIPv4FromNodeName("cluster-master0001.198.51.100.79"), "198.51.100.79")
  assert.equal(extractIPv4FromNodeName("docker11"), "")
  assert.equal(formatMillicores(2500), "2.50 核")
  assert.equal(formatMillicores(350), "350m")
})

test("findK8sClusterSkillSlug discovers the K8s cluster inspection skill from manifest metadata without hardcoding", () => {
  const slug = findK8sClusterSkillSlug([
    { slug: "custom-host", ui_manifest_json: JSON.stringify({ capabilities: { target_modes: ["linux"] }, ui: { views: [] } }) },
    {
      slug: "k8s-health",
      ui_manifest_json: JSON.stringify({
        capabilities: { target_modes: ["kubernetes"] },
        ui: { views: [{ type: "resource_table", source_key: "namespace_usage" }] },
      }),
    },
  ])
  assert.equal(slug, "k8s-health")
})

test("buildClusterProjectOverview aggregates full namespace_inventory, links business systems via Ingress, links machines via Node IP, and maps scoped Agents", () => {
  const source = {
    asset_id: "k-main",
    name: "主集群",
    cluster: "campus",
    instance: "admin",
    verified_at: "2026-12-10T13:00:00Z",
    namespaces: [
      { name: "zhiyong", scope: "list_namespaces", verified_at: "2026-12-10T13:00:00Z" },
      { name: "zlm", scope: "list_namespaces", verified_at: "2026-12-10T13:00:00Z" },
      { name: "kube-system", scope: "list_namespaces", verified_at: "2026-12-10T13:00:00Z" },
      { name: "idle-ns", scope: "list_namespaces", verified_at: "2026-12-10T13:00:00Z" },
    ],
  }

  const runDetail = {
    run: { id: "run_k8s_1" },
    items: [
      {
        cluster: "campus",
        instance: "admin",
        status: "warning",
        artifact_json: {
          status: "warning",
          summary: "K8s 集群：2 节点（0 异常），15 Pod（1 异常）",
          collected_at: "2026-12-13T12:00:00Z",
          metrics: [
            { key: "k8s_nodes_total", value: 2 },
            { key: "node_bad", value: 0 },
            { key: "k8s_pods_total", value: 15 },
            { key: "pod_bad", value: 1 },
            { key: "ctl_total", value: 5 },
            { key: "ctl_bad", value: 1 },
            { key: "k8s_node_cpu_millicores", value: 4000 },
            { key: "node_cpu_pct", value: 25 },
            { key: "k8s_node_memory_bytes", value: 8 * 1024 ** 3 },
            { key: "node_mem_pct", value: 50 },
          ],
          asset_inventory: {
            namespaces: 5,
            services: 12,
            ingresses: 2,
            pvcs: 4,
            bound_pvcs: 4,
            allocatable: { cpu_millicores: 16000, memory_bytes: 16 * 1024 ** 3, pods: 220 },
          },
          node_inventory: [
            {
              name: "master-1",
              ip: "10.0.0.10",
              roles: ["control-plane"],
              ready: true,
              schedulable: true,
              pressures: [],
              pod_count: 10,
              cpu_millicores: 2000,
              cpu_percent: 25,
              memory_bytes: 7 * 1024 ** 3,
              memory_percent: 95,
            },
            {
              name: "worker-2",
              ip: "10.0.0.11",
              roles: [],
              ready: true,
              schedulable: false,
              pressures: [],
              pod_count: 5,
              cpu_millicores: 2000,
              cpu_percent: 25,
              memory_bytes: 1 * 1024 ** 3,
              memory_percent: 12,
            },
          ],
          namespace_inventory: [
            {
              namespace: "zhiyong",
              category: "project",
              status: "pass",
              deployments: 3,
              statefulsets: 0,
              daemonsets: 0,
              pod_count: 5,
              ready_pod_count: 5,
              abnormal_pod_count: 0,
              restart_count: 0,
              service_count: 3,
              ingress_count: 1,
              ingress_hosts: ["edu.example.edu.cn"],
              pvc_count: 2,
              unbound_pvc_count: 0,
              cpu_millicores: 800,
              memory_bytes: 2 * 1024 ** 3,
              cpu_percent_of_allocatable: 5,
              memory_percent_of_allocatable: 12.5,
            },
            {
              namespace: "zlm",
              category: "project",
              status: "critical",
              deployments: 2,
              statefulsets: 1,
              daemonsets: 0,
              unready_workloads: 1,
              pod_count: 6,
              ready_pod_count: 5,
              abnormal_pod_count: 1,
              restart_count: 12,
              service_count: 4,
              ingress_count: 0,
              ingress_hosts: [],
              pvc_count: 2,
              unbound_pvc_count: 0,
              cpu_millicores: 2400,
              memory_bytes: 4 * 1024 ** 3,
              has_doops_agent: true,
            },
            {
              namespace: "new-proj",
              category: "project",
              status: "pass",
              deployments: 1,
              pod_count: 1,
              ready_pod_count: 1,
              service_count: 1,
              ingress_count: 0,
              ingress_hosts: [],
              pvc_count: 0,
            },
            {
              namespace: "kube-system",
              category: "system",
              status: "pass",
              daemonsets: 2,
              pod_count: 3,
              ready_pod_count: 3,
              service_count: 4,
              ingress_count: 0,
              ingress_hosts: [],
              pvc_count: 0,
            },
            {
              namespace: "idle-ns",
              category: "empty",
              status: "empty",
              pod_count: 0,
              service_count: 0,
              ingress_count: 0,
              ingress_hosts: [],
              pvc_count: 0,
            },
          ],
          abnormal_pods: [{ namespace: "zlm", pod: "api-0", phase: "Running", restarts: 12, reason: "CrashLoopBackOff", status: "critical" }],
          unready_workloads: [{ kind: "Deployment", namespace: "zlm", name: "api", ready: "0/1", status: "warning" }],
        },
      },
    ],
  }

  const artifact = extractK8sClusterArtifact(runDetail, "campus", "admin")
  assert.ok(artifact)

  const overview = buildClusterProjectOverview({
    source,
    artifact,
    systems: [
      { asset_id: "sys-edu", name: "教学平台", websites: [{ domain: "edu.example.edu.cn" }] },
    ],
    machines: [
      { asset_id: "m-10", name: "K8s 主节点 1", address: "10.0.0.10" },
    ],
    targets: [
      { key: "campus/admin", cluster: "campus", instance: "admin", kubernetes_available: true, manifest_cluster_available: true },
      { key: "campus/zlm", cluster: "campus", instance: "zlm", kubernetes_available: true, manifest_cluster_available: false },
    ],
  })

  assert.equal(overview.hasTelemetry, true)
  assert.equal(overview.kpis.nodesTotal, 2)
  assert.equal(overview.kpis.nodesUnschedulable, 1)
  assert.equal(overview.kpis.projectCount, 3)
  assert.equal(overview.kpis.systemCount, 1)
  assert.equal(overview.kpis.emptyCount, 1)
  assert.equal(overview.kpis.abnormalNamespaceCount, 1)

  // Critical project sorts first.
  assert.equal(overview.projects[0].namespace, "zlm")
  assert.equal(overview.projects[0].scopedAgent?.key, "campus/zlm")

  const zhiyong = overview.projects.find((p) => p.namespace === "zhiyong")
  assert.equal(zhiyong?.linkedSystems[0]?.name, "教学平台")
  assert.equal(zhiyong?.linkedSystems[0]?.matchedBy, "ingress")

  const newProj = overview.projects.find((p) => p.namespace === "new-proj")
  assert.equal(newProj?.inInventory, false)

  // Node auto-links to machine via IP and sorts high-memory node first.
  assert.equal(overview.nodes[0].name, "master-1")
  assert.equal(overview.nodes[0].linkedMachine?.assetId, "m-10")
  assert.equal(overview.nodes[1].schedulable, false)
})

test("buildClusterProjectOverview synthesizes project and node summaries from legacy inspect-k8s-cluster artifacts", () => {
  const source = {
    asset_id: "k-legacy",
    name: "旧格式集群",
    cluster: "campus",
    instance: "admin",
    verified_at: "2026-12-10T13:00:00Z",
    namespaces: [
      { name: "app-a", scope: "list_namespaces" },
      { name: "unused-b", scope: "list_namespaces" },
    ],
  }
  const overview = buildClusterProjectOverview({
    source,
    artifact: {
      status: "pass",
      collected_at: "2026-12-13T10:00:00Z",
      workload_inventory: [{ kind: "Deployment", namespace: "app-a", name: "web", desired: 2, ready: 2, status: "healthy" }],
      namespace_usage: [{ namespace: "app-a", pod_count: 2, abnormal_pod_count: 0, restart_count: 0, cpu_millicores: 300, memory_bytes: 512 * 1024 ** 2 }],
      node_usage: [{ node: "cluster-node01.198.51.100.79", cpu_millicores: 500, cpu_percent: 10, memory_bytes: 2 * 1024 ** 3, memory_percent: 40 }],
    },
    machines: [{ asset_id: "m-79", name: "宿主机79", address: "198.51.100.79" }],
  })
  assert.equal(overview.kpis.projectCount, 1)
  assert.equal(overview.kpis.emptyCount, 1)
  assert.equal(overview.projects[0].namespace, "app-a")
  assert.equal(overview.projects[0].deployments, 1)
  assert.equal(overview.nodes[0].ip, "198.51.100.79")
  assert.equal(overview.nodes[0].linkedMachine?.assetId, "m-79")
})

test("buildClusterProjectOverview maps node local disk metrics and surfaces critical disk nodes first", () => {
  const overview = buildClusterProjectOverview({
    source: { asset_id: "k-disk", name: "磁盘集群", cluster: "cluster-a", instance: "admin", namespaces: [] },
    artifact: {
      status: "warning",
      node_inventory: [
        { name: "worker-1", ip: "10.0.1.1", ready: true, schedulable: true, cpu_percent: 15, memory_percent: 40, root_fs_percent: 3.0, image_fs_percent: 42.5, disk_max_percent: 42.5, disk_used_bytes: 1500 * 1024 ** 3, disk_capacity_bytes: 3500 * 1024 ** 3 },
        { name: "worker-2", ip: "10.0.1.2", ready: true, schedulable: true, cpu_percent: 5, memory_percent: 12, root_fs_percent: 4.0, image_fs_percent: 91.5, disk_max_percent: 91.5, disk_used_bytes: 3200 * 1024 ** 3, disk_capacity_bytes: 3500 * 1024 ** 3 },
      ],
    },
  })
  assert.equal(overview.nodes[0].name, "worker-2")
  assert.equal(overview.nodes[0].diskMaxPercent, 91.5)
  assert.equal(overview.nodes[0].imageFsPercent, 91.5)
  assert.equal(overview.nodes[0].rootFsPercent, 4.0)
  assert.equal(overview.nodes[1].name, "worker-1")
  assert.equal(overview.nodes[1].diskMaxPercent, 42.5)
})
