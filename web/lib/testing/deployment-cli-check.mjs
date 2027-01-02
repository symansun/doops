// node lib/testing/deployment-cli-check.mjs  (Node 24, kubectl and Docker CLI; no cluster or daemon needed)
import { readCapacity } from "../deploy/application-resources.ts"
import assert from "node:assert/strict"
import { execFile } from "node:child_process"
import { mkdtemp, rm } from "node:fs/promises"
import { createServer } from "node:http"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { promisify } from "node:util"
import { readDeployment } from "../assets/deployment-evidence.ts"
import { TOOLS } from "../core/gateway.ts"

const execute = promisify(execFile)
const scope = { cluster: "local", instance: "mock", namespace: "teaching", application: "courses" }
const image = "registry.test/courses:2.4.1"
const digest = "sha256:" + "a".repeat(64)
const start = "2026-01-01T00:00:00Z"
const labels = { "com.docker.compose.project.working_dir": "/srv/courses", "com.docker.compose.project": "teaching", "com.docker.compose.service": "courses" }
const id = "c".repeat(64)
const apps = { groupVersion: "apps/v1", version: "v1" }
const resource = (name, kind) => ({ name, kind, namespaced: true, verbs: ["get", "list"] })
const owner = uid => [{ uid, controller: true }]
const deployment = {
  apiVersion: "apps/v1", kind: "Deployment", metadata: { name: "course-api", uid: "dep-a", generation: 3 },
  spec: { replicas: 1, template: { spec: { containers: [{ name: "api", image }] } } },
  status: { observedGeneration: 3, updatedReplicas: 1, readyReplicas: 1 },
}
function pod(name, parent) {
  return {
    metadata: { name, ownerReferences: owner(parent) },
    status: {
      phase: "Running", conditions: [{ type: "Initialized", status: "False" }, { type: "Ready", status: "True" }],
      containerStatuses: [{ name: "api", image, imageID: digest, ready: true, state: { running: { startedAt: start } } }],
    },
  }
}
const live = pod("courses-1", "rs-a")
const unrelated = pod("unrelated", "rs-b")
unrelated.metadata.ownerReferences.unshift({ uid: "rs-a", controller: false })
const deleted = pod("deleting", "rs-a")
deleted.metadata.deletionTimestamp = start
const container = {
  Id: id, Name: "/courses-1", Image: digest, Config: { Labels: labels, Image: image },
  State: { Status: "running", Running: true, StartedAt: start, Health: { Status: "healthy" } },
}

function reply({ method, url, headers }) {
  assert.ok(method === "GET" || method === "HEAD")
  assert.equal(headers.authorization, undefined)
  const { pathname, searchParams } = new URL(url, "http://127.0.0.1")
  switch (pathname) {
    case "/api": return { kind: "APIVersions", versions: ["v1"] }
    case "/apis": return { kind: "APIGroupList", groups: [{ name: "apps", versions: [apps], preferredVersion: apps }] }
    case "/api/v1": return { kind: "APIResourceList", groupVersion: "v1", resources: [resource("pods", "Pod"), resource("resourcequotas", "ResourceQuota")] }
    case "/apis/apps/v1": return { kind: "APIResourceList", groupVersion: "apps/v1", resources: [
      resource("deployments", "Deployment"), resource("replicasets", "ReplicaSet"),
    ] }
    case "/apis/apps/v1/namespaces/teaching/deployments/course-api": return deployment
    case "/apis/apps/v1/namespaces/teaching/replicasets": return { apiVersion: "apps/v1", kind: "ReplicaSetList",
      items: ["a", "b"].map(n => ({ metadata: { uid: "rs-" + n, ownerReferences: owner("dep-" + n) } })) }
    case "/api/v1/namespaces/teaching/resourcequotas": return { apiVersion: "v1", kind: "ResourceQuotaList", items: [
      { metadata: { name: "team" }, status: { hard: { "requests.cpu": "2", "requests.memory": "4Gi", pods: "10" },
        used: { "requests.cpu": "1800m", "requests.memory": "2Gi", pods: "4" } } },
    ] }
    case "/api/v1/namespaces/teaching/pods": return { apiVersion: "v1", kind: "PodList",
      items: [unrelated, { metadata: { name: "unmanaged" } }, deleted, live] }
    case "/_ping": return "OK"
    case "/v1.46/containers/json":
      assert.equal(searchParams.get("all"), "1")
      assert.deepEqual(JSON.parse(searchParams.get("filters")), { label: {
        "com.docker.compose.project=teaching": true, "com.docker.compose.service=courses": true,
      } })
      return [{ Id: id, Names: [container.Name], Image: image, Labels: labels }]
    case "/v1.46/containers/" + id + "/json": return container
    default: throw new Error("Unexpected CLI request " + url)
  }
}

const server = createServer((req, res) => {
  try {
    const data = reply(req)
    res.writeHead(200, { "Content-Type": "application/json", "API-Version": "1.46" })
    res.end(typeof data === "string" ? data : JSON.stringify(data))
  } catch (error) {
    console.error(error)
    res.writeHead(500).end()
  }
})
const original = globalThis.fetch
const temp = await mkdtemp(join(tmpdir(), "doops-cli-"))
try {
  await new Promise((resolve, reject) => server.once("error", reject).listen(0, "127.0.0.1", resolve))
  const address = "127.0.0.1:" + server.address().port
  // Never inherit a user profile, proxy, Docker context, kubeconfig or credentials.
  const env = {
    PATH: "/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin", HOME: temp, DOCKER_CONFIG: temp,
    DOCKER_HOST: "tcp://" + address, DOCKER_API_VERSION: "1.46",
  }
  globalThis.fetch = async (path, init) => {
    if (path === "/api/assets/topology") return Response.json({ runtime: [{
      ...scope, status: "online", bindings: [{ application: "courses", uid: "dep-a" }],
      workloads: [{ name: "course-api", kind: "Deployment", uid: "dep-a" }],
    }] })
    if (path === "/api/audit?cluster=local&instance=mock&limit=100") return Response.json({ events: [{
      ...scope, id: 42, status: "success", command_summary: "doops_k8s scale namespace=teaching resource=deployment/course-api",
    }] })
    assert.equal(path, "/api/rpc")
    const { tool, arguments: a } = JSON.parse(init.body)
    const kube = tool === TOOLS.k8s
    const opts = { env, cwd: temp, timeout: 10000 }
    let output
    if (kube) {
      assert.equal(a.operation, "get")
      assert.equal(a.namespace, scope.namespace)
      assert.ok(["deployments", "replicasets", "pods", "resourcequotas"].includes(a.kind))
      assert.equal(a.name, a.kind === "deployments" ? "course-api" : undefined)
      assert.match(a.output, /^jsonpath=/)
      assert.ok(a.output.length <= 1024)
      output = await execute("kubectl", ["--kubeconfig=/dev/null", "--server=http://" + address, "--cache-dir=" + temp,
        "get", a.kind, ...(a.name ? [a.name] : []), "-n", a.namespace, "-o", a.output], opts)
    } else {
      assert.equal(tool, TOOLS.shell)
      assert.match(a.command, /^set -e\nids=\$\(docker container ls -aq --no-trunc (?:--filter 'label=[\w.=-]+' ?){2}\)\necho version-begin\nfor id in \$ids; do docker container inspect --format '[^']+' "\$id"; done\necho\necho version-end$/)
      output = await execute("/bin/sh", ["-c", a.command], opts)
    }
    const result = kube ? "Kubernetes operation complete." : "Operation complete."
    return new Response([JSON.stringify({ type: "output", kind: "progress", data: "still running" }), JSON.stringify({ type: "output", data: output.stdout + (kube ? "Warning: local kubectl diagnostic\n" : "") }), JSON.stringify({ type: "result", result })].join("\n"))
  }

  const read = (mode, confirm = mode !== "kubernetes", available) => readDeployment({ gateway: "http://" + address }, scope, { ...scope, mode, status: "online", kubernetes_available: available }, new AbortController().signal, confirm)
  const k8s = await read("kubernetes")
  assert.equal(k8s.consistent, true)
  assert.equal(k8s.warnings, 4)
  await assert.rejects(read("linux", false, false), /target unavailable/)
  assert.equal((await read("linux", false, true)).resource, "Deployment · course-api")
  assert.equal((await read("linux", true, true)).resource, "Compose · teaching / courses")
  assert.deepEqual(k8s.expected, ["api · " + image])
  assert.deepEqual(k8s.images, ["api · " + image + " · " + digest])
  assert.deepEqual(k8s.instances, ["courses-1 · 就绪"])
  assert.match(k8s.change, /#42 · scale/)
  const checkPlan = (mode, release, version) => readDeployment({ gateway: "http://" + address },
    { ...scope, application: mode === "kubernetes" ? "course-api" : "courses" },
    { ...scope, mode, status: "online" }, new AbortController().signal, mode !== "kubernetes", { release, version })
  await assert.rejects(checkPlan("kubernetes", "courses", image), /binding/)
  deployment.metadata.annotations = { "meta.helm.sh/release-name": "courses", "meta.helm.sh/release-namespace": "teaching" }
  deployment.spec.strategy = { type: "RollingUpdate", rollingUpdate: { maxSurge: "25%" } }
  deployment.spec.template.spec.containers[0].resources = { requests: { cpu: "500m", memory: "512Mi" }, limits: { cpu: "1", memory: "1Gi" } }
  const capacity = await readCapacity({ gateway: "http://" + address }, scope,
    { runtime: "helm", namespace: "teaching", workload: "course-api", release: "courses" }, new AbortController().signal)
  assert.deepEqual(capacity.warnings, ["team · CPU 请求需增加 500m，配额余量 200m。请先释放配额或复核滚动策略。"])
  assert.ok(capacity.lines.some(line => line.includes("内存请求需增加 512Mi，配额余量 2048Mi")))
  assert.equal(capacity.gaps.length, 1)
  assert.match(capacity.gaps[0], /警告/)
  const discover = mode => readDeployment({ gateway: "http://" + address }, scope,
    { ...scope, mode, status: "online" }, new AbortController().signal, mode !== "kubernetes", "discover")
  const facts = await discover("kubernetes")
  assert.equal(facts.release, "courses")
  assert.equal(facts.workload, "course-api")
  assert.equal((await discover("docker")).directory, "/srv/courses")
  assert.equal((await checkPlan("kubernetes", "courses", image)).consistent, true)
  await assert.rejects(checkPlan("kubernetes", "different", image), /binding/)
  assert.equal((await checkPlan("kubernetes", "courses", image + "0")).consistent, false)
  live.status.containerStatuses[0].imageID = "invalid"
  assert.equal((await read("kubernetes")).consistent, false)
  live.status = { phase: "Pending" }
  const pending = await read("kubernetes")
  assert.equal(pending.consistent, false)
  assert.deepEqual(pending.instances, ["courses-1 · 未就绪"])
  assert.deepEqual(pending.images, [])
  deployment.metadata.uid = "recreated"
  await assert.rejects(read("kubernetes"), /binding/)
  await assert.rejects(discover("kubernetes"), /binding/)

  assert.equal((await checkPlan("docker", "", image)).consistent, true)
  assert.equal((await checkPlan("docker", "", image + "0")).consistent, false)
  const compose = await read("docker")
  assert.equal(compose.consistent, true)
  assert.deepEqual(compose.images, [image + " · " + digest])
  assert.equal(compose.instances.length, 1)
  assert.match(compose.instances[0], /^courses-1 · running \/ healthy · /)
  container.State.Health.Status = "unhealthy"
  assert.equal((await read("linux")).consistent, false)
  container.Config.Labels = { ...labels, "com.docker.compose.service": "another" }
  await assert.rejects(read("docker"), /unmatched/)
  console.log("PASS · kubectl JSONPath, ownership, invalid digest, recreated UID, Compose labels, health and image identity")
} finally {
  globalThis.fetch = original
  server.close()
  await rm(temp, { recursive: true, force: true })
}
