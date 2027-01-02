import assert from "node:assert/strict"
import test from "node:test"
import { resolveAssetImpactRadius } from "./impact-analysis.ts"

test("resolveAssetImpactRadius maps machine/target to impacted systems, websites and databases", () => {
  const impact = resolveAssetImpactRadius({
    cluster: "prod-east",
    instance: "admin",
    assetId: "mach-01",
    hostIp: "198.51.100.247",
    systems: [
      {
        id: "sys-1",
        name: "融合门户",
        cluster: "prod-east",
        instance: "admin",
        machine_ids: ["mach-01"],
        websites: [{ name: "门户首页", url: "https://portal.campus.example.edu" }],
      },
      {
        id: "sys-inactive",
        name: "已下线系统",
        cluster: "prod-east",
        active: false,
        websites: [{ name: "旧站", url: "https://old.campus.example.edu" }],
      },
      {
        id: "sys-other",
        name: "核心考试系统",
        cluster: "doops-hdu-exam",
        instance: "node-121",
      },
    ],
    catalog: [
      { id: "db-1", kind: "database", name: "portal-mysql", host: "198.51.100.247:3306" },
      { id: "db-2", kind: "database", name: "other-pg", cluster: "other", host: "10.0.0.5:5432" },
    ],
  })

  assert.equal(impact.systems.length, 1)
  assert.equal(impact.systems[0].name, "融合门户")
  assert.equal(impact.websites.length, 1)
  assert.equal(impact.websites[0].url, "https://portal.campus.example.edu")
  assert.equal(impact.databases.length, 1)
  assert.equal(impact.databases[0].name, "portal-mysql")
  assert.equal(impact.totalCount, 3)
})
