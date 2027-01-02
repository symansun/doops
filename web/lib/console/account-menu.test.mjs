import assert from "node:assert/strict"
import { existsSync, readFileSync } from "node:fs"
import { test } from "node:test"

const root = new URL("../../", import.meta.url)
const read = (path) => readFileSync(new URL(path, root), "utf8")

test("AccountMenu exposes self-service account controls through the standard UI primitives", () => {
  const menu = read("components/console/account-menu.tsx")
  const shell = read("components/console/console-shell.tsx")
  const accountClient = read("lib/console/account.ts")
  const accountRoute = read("app/api/account/[[...path]]/route.ts")

  assert.equal(existsSync(new URL("app/api/account/route.ts", root)), false)
  assert.equal(existsSync(new URL("app/api/account/[...path]/route.ts", root)), false)
  assert.match(menu, /DropdownMenuTrigger/)
  assert.match(menu, /账号设置/)
  assert.match(menu, /退出登录/)
  assert.match(menu, /DialogContent/)
  assert.match(menu, /停用账号/)
  assert.match(menu, /删除账号/)
  assert.doesNotMatch(menu, /window\.confirm/)
  assert.match(shell, /<AccountMenu session=\{session\}/)
  assert.match(accountClient, /\/api\/account\/\$\{path\}/)
  assert.match(accountClient, /\/api\/account"/)
  assert.match(accountRoute, /\/v1\/account\$\{suffix\}/)
  assert.match(accountRoute, /"\/password", "\/disable"/)
  assert.match(accountRoute, /allowedSubpaths: \[""\]/)
})
