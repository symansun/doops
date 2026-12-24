import assert from "node:assert/strict"
import test from "node:test"
import {
  aggregateImageProjects,
  aggregateImageRepositories,
  canonicalImageProjectKey,
  canonicalImageRepoKey,
  filterImageProjects,
  filterImageRepositories,
  formatImageBytes,
  formatImageRef,
  formatScanInterval,
  imageProjectKey,
  shortDigest,
  validateImageRegistryDraft,
} from "./image-ledger.ts"

test("validateImageRegistryDraft rejects inline credentials and invalid endpoints", () => {
  const base = {
    id: "",
    cluster: "demo-cluster",
    instance: "node-239",
    registry: "registry.example.com",
    name: "示例 Harbor",
    endpoint_url: "http://harbor-core.harbor-system.svc",
    provider: "harbor",
    credential_name: "demo-harbor-registry",
    tls_insecure: true,
    enabled: true,
    expected_revision: 0,
  }
  assert.equal(validateImageRegistryDraft(base), null)
  assert.match(validateImageRegistryDraft({ ...base, cluster: "" }) ?? "", /归属 Agent/)
  assert.match(validateImageRegistryDraft({ ...base, registry: "https://registry.example.com" }) ?? "", /仓库地址/)
  assert.match(validateImageRegistryDraft({ ...base, endpoint_url: "https://admin:pass@registry.example.com" }) ?? "", /不能包含用户名/)
  assert.match(validateImageRegistryDraft({ ...base, credential_name: "user:pass with space" }) ?? "", /托管凭据名称/)
})

test("project and repository filters group accurately by project, running state, vulnerabilities and search", () => {
  const projects = [
    { cluster: "demo-cluster", instance: "node-239", registry: "registry.example.com", project: "k8s-deploy", public: true, source_kind: "harbor", repository_count: 10, tag_count: 30, running_count: 4, vuln_critical: 1, vuln_high: 2, latest_pushed_at: "" },
    { cluster: "demo-cluster", instance: "node-239", registry: "198.51.100.10", project: "authx-platform", public: false, source_kind: "harbor", repository_count: 3, tag_count: 8, running_count: 0, vuln_critical: 0, vuln_high: 0, latest_pushed_at: "" },
  ]
  const repos = [
    { id: "r1", cluster: "demo-cluster", instance: "node-239", registry: "registry.example.com", project: "k8s-deploy", repository: "k8s-deploy/edu-api", image_name: "edu-api", project_public: true, source_kind: "harbor", latest_tag: "v2.1.0", latest_digest: "", latest_pushed_at: "", tag_count: 5, artifact_count: 5, pull_count: 10, total_size_bytes: 0, running_count: 2, vuln_critical: 1, vuln_high: 0, vuln_medium: 0, vuln_low: 0, vuln_status: "scanned", first_seen_at: "", last_seen_at: "", stale: false, updated_at: "" },
    { id: "r2", cluster: "demo-cluster", instance: "node-239", registry: "198.51.100.10", project: "authx-platform", repository: "authx-platform/sso", image_name: "sso", project_public: false, source_kind: "harbor", latest_tag: "1.0.0", latest_digest: "", latest_pushed_at: "", tag_count: 2, artifact_count: 2, pull_count: 4, total_size_bytes: 0, running_count: 0, vuln_critical: 0, vuln_high: 0, vuln_medium: 0, vuln_low: 0, vuln_status: "unscanned", first_seen_at: "", last_seen_at: "", stale: false, updated_at: "" },
  ]

  assert.equal(filterImageProjects(projects, { targetKey: "", registry: "", sourceKind: "", onlyRunning: true, onlyVulnerable: false }).length, 1)
  assert.equal(filterImageProjects(projects, { targetKey: "", registry: "198.51.100.10", sourceKind: "", onlyRunning: false, onlyVulnerable: false }).length, 1)

  const pk = imageProjectKey(projects[0])
  assert.deepEqual(
    filterImageRepositories(repos, { targetKey: "", registry: "", projectKey: pk, sourceKind: "", onlyRunning: false, onlyVulnerable: false, query: "" }).map((r) => r.id),
    ["r1"],
  )
  assert.deepEqual(
    filterImageRepositories(repos, { targetKey: "", registry: "", projectKey: "", sourceKind: "", onlyRunning: false, onlyVulnerable: true, query: "" }).map((r) => r.id),
    ["r1"],
  )
  assert.deepEqual(
    filterImageRepositories(repos, { targetKey: "", registry: "", projectKey: "", sourceKind: "", onlyRunning: false, onlyVulnerable: false, query: "authx" }).map((r) => r.id),
    ["r2"],
  )
})

test("format helpers render image refs, byte sizes, intervals, and digests cleanly", () => {
  assert.equal(formatImageRef("registry.example.com", "k8s-deploy/api", "v1.2.3"), "registry.example.com/k8s-deploy/api:v1.2.3")
  assert.equal(formatImageRef("registry.example.com", "k8s-deploy/api", "sha256:abcd"), "registry.example.com/k8s-deploy/api@sha256:abcd")
  assert.equal(formatImageBytes(1024 * 1024 * 64), "64.0 MB")
  assert.equal(formatScanInterval(21600), "每 6 小时")
  assert.equal(shortDigest("sha256:1234567890abcdef1234567890"), "sha256:1234567890ab…")
})

test("aggregateImageProjects and aggregateImageRepositories deduplicate multi-agent Harbor scans", () => {
  const projects = [
    { cluster: "c1", instance: "a1", registry: "198.51.100.10", project: "core", public: true, source_kind: "harbor", repository_count: 1, tag_count: 4, running_count: 2, vuln_critical: 0, vuln_high: 0, latest_pushed_at: "2026-12-10T00:00:00Z" },
    { cluster: "c1", instance: "a2", registry: "198.51.100.10", project: "core", public: false, source_kind: "harbor", repository_count: 1, tag_count: 5, running_count: 1, vuln_critical: 0, vuln_high: 2, latest_pushed_at: "2026-12-12T00:00:00Z" },
  ]
  const repos = [
    { id: "r1", cluster: "c1", instance: "a1", registry: "198.51.100.10", project: "core", repository: "core/api", image_name: "api", project_public: true, source_kind: "harbor", latest_tag: "v1.0", latest_digest: "", latest_pushed_at: "2026-12-10T00:00:00Z", tag_count: 4, artifact_count: 4, pull_count: 10, total_size_bytes: 0, running_count: 1, vuln_critical: 0, vuln_high: 2, vuln_medium: 0, vuln_low: 0, vuln_status: "scanned", workloads: [{ namespace: "ns", kind: "Deployment", name: "api", tag: "v1.0" }], first_seen_at: "", last_seen_at: "", stale: false, updated_at: "2026-12-11T00:00:00Z" },
    { id: "r2", cluster: "c1", instance: "a2", registry: "198.51.100.10", project: "core", repository: "core/api", image_name: "api", project_public: false, source_kind: "runtime", latest_tag: "v1.1", latest_digest: "", latest_pushed_at: "2026-12-12T00:00:00Z", tag_count: 5, artifact_count: 5, pull_count: 2, total_size_bytes: 0, running_count: 1, vuln_critical: 0, vuln_high: 0, vuln_medium: 0, vuln_low: 0, vuln_status: "unscanned", workloads: [{ namespace: "ns2", kind: "Deployment", name: "api", tag: "v1.1" }], first_seen_at: "", last_seen_at: "", stale: false, updated_at: "2026-12-12T00:00:00Z" },
  ]
  assert.equal(canonicalImageProjectKey(projects[0]), "198.51.100.10|core")
  assert.equal(canonicalImageRepoKey(repos[0]), "198.51.100.10|core/api")

  const aggProjects = aggregateImageProjects(projects, repos)
  assert.equal(aggProjects.length, 1)
  assert.equal(aggProjects[0].sources.length, 2)
  assert.equal(aggProjects[0].public, false)
  assert.equal(aggProjects[0].repository_count, 1)

  const aggRepos = aggregateImageRepositories(repos)
  assert.equal(aggRepos.length, 1)
  assert.equal(aggRepos[0].sources.length, 2)
  assert.equal(aggRepos[0].latest_tag, "v1.1")
  assert.equal(aggRepos[0].running_count, 2)
  assert.equal(aggRepos[0].vuln_status, "scanned")
  assert.equal(aggRepos[0].vuln_high, 2)
  assert.equal(aggRepos[0].scanned_by, "c1/a1")
  assert.equal(aggRepos[0].source_kind, "harbor")
  assert.equal(aggRepos[0].project_public, false)
})
