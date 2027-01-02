import assert from "node:assert/strict"
import test from "node:test"
import { buildLiveNamespaceProjects, parseK8sResourceList } from "./k8s-overview.ts"

test("parses nodes and exposes readiness", () => {
  const resources = parseK8sResourceList(JSON.stringify({ items: [
    { metadata: { name: "node-a" }, status: { conditions: [{ type: "Ready", status: "True" }] } },
    { metadata: { name: "node-b" }, status: { conditions: [{ type: "Ready", status: "False" }] } },
  ] }), "nodes")
  assert.deepEqual(resources.map(({ name, status }) => ({ name, status })), [
    { name: "node-a", status: "Ready" },
    { name: "node-b", status: "NotReady" },
  ])
})

test("parses deployments and pods into compact operator fields", () => {
  const deployments = parseK8sResourceList(JSON.stringify({ items: [
    { metadata: { name: "api", namespace: "apps" }, spec: { replicas: 2 }, status: { readyReplicas: 1, availableReplicas: 1 } },
  ] }), "deployments")
  const pods = parseK8sResourceList(JSON.stringify({ items: [
    { metadata: { name: "api-0", namespace: "apps" }, status: { phase: "Running", containerStatuses: [{ ready: true }, { ready: false }] } },
  ] }), "pods")
  assert.equal(deployments[0].ready, "1/2")
  assert.equal(deployments[0].status, "Progressing")
  assert.equal(pods[0].status, "Running")
  assert.equal(pods[0].ready, "1/2")
})

test("parses every workload resource category", () => {
  const statefulsets = parseK8sResourceList(JSON.stringify({ items: [
    { metadata: { name: "db", namespace: "data" }, spec: { replicas: 2 }, status: { readyReplicas: 2 } },
  ] }), "statefulsets")
  const daemonsets = parseK8sResourceList(JSON.stringify({ items: [
    { metadata: { name: "agent", namespace: "infra" }, status: { desiredNumberScheduled: 3, numberReady: 2 } },
  ] }), "daemonsets")
  const jobs = parseK8sResourceList(JSON.stringify({ items: [
    { metadata: { name: "migrate", namespace: "data" }, spec: { completions: 1 }, status: { succeeded: 1 } },
  ] }), "jobs")
  const cronjobs = parseK8sResourceList(JSON.stringify({ items: [
    { metadata: { name: "cleanup", namespace: "ops" }, spec: { suspend: false }, status: { active: [{}] } },
  ] }), "cronjobs")
  assert.equal(statefulsets[0].status, "Ready")
  assert.equal(daemonsets[0].ready, "2/3")
  assert.equal(daemonsets[0].status, "Progressing")
  assert.equal(jobs[0].status, "Complete")
  assert.equal(cronjobs[0].ready, "1 active")
})

test("surfaces malformed resource output instead of hiding it", () => {
  assert.throws(() => parseK8sResourceList("not-json", "pods"), /Pod 返回了无法解析的 JSON/)
})

test("parses services, ingresses, and pvcs and aggregates live namespace projects", () => {
  const services = parseK8sResourceList(JSON.stringify({ items: [
    { metadata: { name: "web-svc", namespace: "zhiyong" }, spec: { type: "ClusterIP", clusterIP: "10.96.0.10", ports: [{ port: 80 }] } },
  ] }), "services")
  const ingresses = parseK8sResourceList(JSON.stringify({ items: [
    { metadata: { name: "web-ing", namespace: "zhiyong" }, spec: { tls: [{}], rules: [{ host: "edu.example.edu" }] } },
  ] }), "ingresses")
  const pvcs = parseK8sResourceList(JSON.stringify({ items: [
    { metadata: { name: "data", namespace: "zhiyong" }, spec: { storageClassName: "csi" }, status: { phase: "Bound", capacity: { storage: "20Gi" } } },
  ] }), "pvcs")

  assert.equal(services[0].status, "ClusterIP")
  assert.equal(services[0].ready, "80")
  assert.equal(ingresses[0].status, "HTTPS")
  assert.deepEqual(ingresses[0].hosts, ["edu.example.edu"])
  assert.equal(pvcs[0].status, "Bound")
  assert.equal(pvcs[0].ready, "20Gi")

  const projects = buildLiveNamespaceProjects({
    fetchedAt: "2026-12-13T00:00:00Z",
    namespaces: { items: [{ name: "zhiyong", status: "Active" }, { name: "broken", status: "Active" }] },
    deployments: { items: [{ name: "web", namespace: "zhiyong", status: "Ready", ready: "2/2" }, { name: "api", namespace: "broken", status: "Unavailable", ready: "0/1" }] },
    pods: { items: [{ name: "web-0", namespace: "zhiyong", status: "Running", ready: "1/1" }, { name: "api-0", namespace: "broken", status: "Pending", ready: "0/1" }] },
    services: { items: services },
    ingresses: { items: ingresses },
    pvcs: { items: pvcs },
  })
  assert.equal(projects[0].namespace, "broken")
  assert.equal(projects[0].abnormalPods, 1)
  assert.equal(projects[0].unreadyWorkloads, 1)
  assert.equal(projects[1].namespace, "zhiyong")
  assert.deepEqual(projects[1].hosts, ["edu.example.edu"])
  assert.equal(projects[1].pvcs, 1)
})
