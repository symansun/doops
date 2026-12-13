import assert from "node:assert/strict"
import test from "node:test"
import { parsePortalBooleanFlag, readPortalPublicConfig } from "./portal-config.ts"
import { rewriteDocLinks } from "./docs-catalog.ts"

test("readPortalPublicConfig defaults showGitHubLinks to true and respects runtime env toggles", () => {
  assert.equal(readPortalPublicConfig({}).showGitHubLinks, true)
  assert.equal(readPortalPublicConfig({ DOOPS_SHOW_GITHUB_LINKS: "" }).showGitHubLinks, true)
  assert.equal(readPortalPublicConfig({ DOOPS_SHOW_GITHUB_LINKS: "false" }).showGitHubLinks, false)
  assert.equal(readPortalPublicConfig({ DOOPS_SHOW_GITHUB_LINKS: "0" }).showGitHubLinks, false)
  assert.equal(readPortalPublicConfig({ DOOPS_SHOW_GITHUB_LINKS: "off" }).showGitHubLinks, false)
  assert.equal(readPortalPublicConfig({ DOOPS_SHOW_GITHUB_LINKS: "no" }).showGitHubLinks, false)
  assert.equal(readPortalPublicConfig({ DOOPS_SHOW_GITHUB_LINKS: "true" }).showGitHubLinks, true)
  assert.equal(readPortalPublicConfig({ DOOPS_SHOW_GITHUB_LINKS: "1" }).showGitHubLinks, true)
  assert.equal(readPortalPublicConfig({ DOOPS_CONSOLE_SHOW_GITHUB_LINKS: "false" }).showGitHubLinks, false)
  assert.equal(parsePortalBooleanFlag("invalid-value", true), true)
  assert.equal(parsePortalBooleanFlag("invalid-value", false), false)
})

test("readPortalPublicConfig defaults hideTimeFields to false and respects runtime env toggles", () => {
  assert.equal(readPortalPublicConfig({}).hideTimeFields, false)
  assert.equal(readPortalPublicConfig({ DOOPS_HIDE_TIME_FIELDS: "" }).hideTimeFields, false)
  assert.equal(readPortalPublicConfig({ DOOPS_HIDE_TIME_FIELDS: "true" }).hideTimeFields, true)
  assert.equal(readPortalPublicConfig({ DOOPS_HIDE_TIME_FIELDS: "1" }).hideTimeFields, true)
  assert.equal(readPortalPublicConfig({ DOOPS_HIDE_TIME_FIELDS: "on" }).hideTimeFields, true)
  assert.equal(readPortalPublicConfig({ DOOPS_HIDE_TIME_FIELDS: "false" }).hideTimeFields, false)
  assert.equal(readPortalPublicConfig({ DOOPS_CONSOLE_HIDE_TIME_FIELDS: "true" }).hideTimeFields, true)
})

test("rewriteDocLinks omits external GitHub URLs when showGitHubLinks is false while preserving internal /docs links", () => {
  const md = "详见 [用户手册](USER_MANUAL.md) 与 [安装脚本](../scripts/install.sh) 和 [未收录文档](OTHER.md)。"
  const withGh = rewriteDocLinks(md, "CLUSTER_INSTALL_GUIDE.md", { showGitHubLinks: true })
  assert.match(withGh, /\/docs\/user-manual/)
  assert.match(withGh, /https:\/\/github\.com\/symansun\/doops\/blob\/main\/backend\/scripts\/install\.sh/)
  assert.match(withGh, /https:\/\/github\.com\/symansun\/doops\/blob\/main\/backend\/docs\/OTHER\.md/)

  const withoutGh = rewriteDocLinks(md, "CLUSTER_INSTALL_GUIDE.md", { showGitHubLinks: false })
  assert.match(withoutGh, /\/docs\/user-manual/)
  assert.doesNotMatch(withoutGh, /github\.com/)
  assert.match(withoutGh, /安装脚本/)
  assert.match(withoutGh, /未收录文档/)
})
