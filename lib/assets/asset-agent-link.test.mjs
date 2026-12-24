import assert from "node:assert/strict"
import test from "node:test"
import {
  buildBusinessDeploymentPrompt,
  buildBusinessWebsitePrompt,
  buildCatalogAssetPrompt,
  buildMachineAssetPrompt,
  buildManifestResourcePrompt,
  formatBusinessWebsiteUrl,
  formatCatalogAssetAddress,
  formatManifestAttributes,
} from "./asset-agent-link.ts"

test("formatCatalogAssetAddress and formatBusinessWebsiteUrl format assets without leaking secrets", () => {
  assert.equal(
    formatCatalogAssetAddress({
      kind: "repository",
      name: "doops",
      details: {
        provider: "CNB",
        url: "https://cnb.cool/l8ai/ai/doops.sh",
        default_branch: "main",
        credential_ref: "git-cnb",
      },
    }),
    "CNB · https://cnb.cool/l8ai/ai/doops.sh (main) · 凭据 git-cnb",
  )
  assert.equal(
    formatCatalogAssetAddress({
      kind: "repository",
      name: "public-repo",
      details: {
        provider: "GitHub",
        url: "https://github.com/symansun/doops",
        default_branch: "main",
        credential_ref: "",
      },
    }),
    "GitHub · https://github.com/symansun/doops (main)",
  )
  assert.equal(
    formatCatalogAssetAddress({
      kind: "image",
      name: "web",
      details: {
        registry: "docker.cnb.cool",
        repository: "l8ai/ai/doops.sh/web",
        version: "sha256:" + "a".repeat(64),
      },
    }),
    `docker.cnb.cool/l8ai/ai/doops.sh/web@sha256:${"a".repeat(64)}`,
  )
})

test("asset prompt builders embed structured non-secret coordinates for AI assistant prefill", () => {
  const repoPrompt = buildCatalogAssetPrompt({
    kind: "repository",
    name: "doops",
    environment: "prod",
    details: {
      provider: "CNB",
      url: "https://cnb.cool/l8ai/ai/doops.sh",
      default_branch: "main",
      credential_ref: "git-cnb",
    },
  })
  assert.match(repoPrompt, /代码仓库「doops」/)
  assert.match(repoPrompt, /https:\/\/cnb\.cool\/l8ai\/ai\/doops\.sh/)
  assert.match(repoPrompt, /git-cnb/)
  assert.doesNotMatch(repoPrompt, /target\.json|gitCheckout/)

  const sysPrompt = buildBusinessDeploymentPrompt(
    { asset_id: "sys-edu", name: "教务系统" },
    { cluster: "prod", instance: "edu-01", namespace: "edu", application: "portal", database: "edu_db" },
  )
  assert.match(sysPrompt, /教务系统/)
  assert.match(sysPrompt, /edu/)
  assert.match(sysPrompt, /portal/)
  assert.match(sysPrompt, /edu_db/)
  assert.doesNotMatch(sysPrompt, /编号/)

  const machPrompt = buildMachineAssetPrompt({ asset_id: "vm-1", name: "应用节点", address: "10.0.1.11" })
  assert.match(machPrompt, /应用节点/)
  assert.match(machPrompt, /10\.0\.1\.11/)
  assert.doesNotMatch(machPrompt, /编号/)

  const webUrl = formatBusinessWebsiteUrl({ scheme: "https", domain: "portal.edu.example", path: "app" })
  assert.equal(webUrl, "https://portal.edu.example/app")
  const webPrompt = buildBusinessWebsitePrompt(
    { asset_id: "sys-edu", name: "教务系统" },
    { name: "门户首页", environment: "生产", scheme: "https", domain: "portal.edu.example", path: "/", cluster: "prod", instance: "web-01" },
  )
  assert.match(webPrompt, /门户首页/)
  assert.match(webPrompt, /https:\/\/portal\.edu\.example\//)

  const manifestPrompt = buildManifestResourcePrompt({
    ref: "repository/repo-1",
    kind: "repository",
    name: "doops",
    state: "unverified",
    source: ["declared"],
    attributes: { provider: "CNB", url: "https://cnb.cool/l8ai/ai/doops.sh", default_branch: "main" },
  })
  assert.match(manifestPrompt, /代码仓库「doops」/)
  assert.match(manifestPrompt, /repository\/repo-1/)
  assert.match(manifestPrompt, /地址: https:\/\/cnb\.cool\/l8ai\/ai\/doops\.sh/)
  assert.equal(formatManifestAttributes({ active: "true", owner: "alice" }), "负责人: alice")
})
