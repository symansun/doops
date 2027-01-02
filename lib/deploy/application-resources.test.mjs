import test from "node:test"
import assert from "node:assert/strict"
import { rollingCapacity, readCapacity } from "./application-resources.ts"

const plan = { runtime: "helm", namespace: "teaching", release: "courses", workload: "api" }
const spec = ["courses", "teaching", "5", "RollingUpdate", "25%", "", "", "0.5|512Mi|1|1Gi;20m|128Mi|200m|256Mi;"]
const quota = ["team", "", "2", "1800m", "4Gi", "2Gi", "3", "1", "3Gi", "1Gi", "10", "9", "", "", "", ""]
const calc = (pod = spec, limits = quota) => rollingCapacity(plan, pod.join("\t"), limits.join("\t"))

test("rounds surge up and sums sidecar resources without mixing requests and limits", () => {
  const report = calc()
  assert.deepEqual(report.gaps, [])
  assert.match(report.lines.join(" "), /新增 2 个 Pod.*内存请求需增加 1280Mi，配额余量 2048Mi/)
  assert.equal(report.warnings.length, 4)
  assert.match(report.warnings.join(" "), /CPU 请求需增加 1040m，配额余量 200m.*CPU 上限需增加 2400m.*内存上限需增加 2560Mi.*Pod 数需增加 2，配额余量 1/)
})

test("one replacement cannot create three new replicas for a one replica workload", () => {
  const result = calc(spec.with(2, "1").with(4, "3"), quota.with(3, "1480m"))
  assert.match(result.lines.join(" "), /新增 1 个 Pod.*CPU 请求需增加 520m/)
  assert.deepEqual(result.warnings, [])
})

test("separate applicable quotas, aliases, exact fit and unknown quantities", () => {
  const limits = ["shared", "", ...Array(10).fill(""), "1", "480m", "1G", "500M"]
  const result = calc(spec.with(4, "1"), limits)
  assert.equal(result.warnings.length, 1)
  assert.match(result.warnings[0], /内存请求需增加 640Mi/)
  assert.match(result.lines.join(" "), /CPU 请求需增加 520m，配额余量 520m/)
  const partial = calc(spec.with(7, "|12Mi|1|1Gi;"), quota.with(5, ""))
  assert.match(partial.gaps.join(" "), /CPU 请求缺失.*内存请求余量未知/)
  assert.ok(!partial.warnings.some(item => item.includes("CPU 请求")))
  const limited = rollingCapacity(plan, spec.join("\t"), quota.with(1, "BestEffort").join("\t") + "\n" + limits.join("\t"))
  assert.ok(limited.gaps[0].includes("生效范围"))
  assert.ok(limited.warnings[0].includes("shared"))
})

test("missing quota, unsupported Pod accounting, truncated responses and wrong release never pass silently", () => {
  for (const [i, value] of [[0, "other"], [1, "elsewhere"], [2, "0"], [3, "Recreate"], [4, "0%"], [4, "?"], [5, "init"], [6, "50m"], [7, "123"]]) {
    const r = calc(spec.with(i, value))
    assert.ok(r.gaps.length)
    assert.deepEqual(r.warnings, [])
  }
  assert.match(calc(spec, []).gaps[0], /没有可比较/)
  assert.match(calc(spec, quota.slice(0, -1)).gaps[0], /不完整/)
})

test("no Deployment does not trigger tool calls, incomplete result has an explicit gap", async () => {
  const original = globalThis.fetch
  const requests = []
  try {
    globalThis.fetch = async (_, init) => {
      requests.push(JSON.parse(init.body).arguments)
      return new Response('{"type":"output","data":"capacity-begin\\npartial"}\n{"type":"result","result":"Kubernetes operation complete."}')
    }
    const read = workload => readCapacity({ gateway: "http://localhost" }, { cluster: "my", instance: "node" },
      { ...plan, workload }, new AbortController().signal)
    assert.match((await read("")).gaps[0], /未指定 Deployment/)
    assert.equal(requests.length, 0)
    assert.match((await read("api")).gaps[0], /无法读取/)
    assert.deepEqual(requests.map(a => a.kind).sort(), ["deployments", "resourcequotas"])
    for (const a of requests) {
      assert.equal(a.operation, "get")
      assert.equal(a.namespace, plan.namespace)
      assert.doesNotMatch(a.output, /env|secret|configMap/i)
      assert.ok(a.output.length <= 1024)
    }
  } finally { globalThis.fetch = original }
})

test("blue-green reserves the full candidate alongside the active release and blocks unknown specs", () => {
  const pod = spec.with(7, "500m|512Mi|1|1Gi;").join("\t")
  const quota = ["team", "", "3", "1000m", ...Array(12).fill("")]
  const blue = rollingCapacity(plan, pod, quota.join("\t"), true)
  assert.equal(blue.insufficient, true)
  assert.equal(blue.spec, "5|500m|512Mi|1|1Gi;")
  assert.match(blue.warnings.join(" "), /CPU 请求需增加 2500m，配额余量 2000m/)
  assert.deepEqual(rollingCapacity(plan, pod, quota.join("\t")).warnings, [])
  assert.equal(rollingCapacity(plan, pod, quota.with(3, "500m").join("\t"), true).insufficient, false)
  assert.equal(rollingCapacity(plan, pod.replace("512Mi", ""), "", true).insufficient, true)
  assert.match(rollingCapacity(plan, pod, "", true).gaps.join(" "), /没有可比较/)
})
