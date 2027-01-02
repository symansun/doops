import assert from "node:assert/strict"
import { mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import test, { after } from "node:test"
import { fileURLToPath, pathToFileURL } from "node:url"
import TypeScript from "typescript"

const root = fileURLToPath(new URL("../../", import.meta.url))
const fixture = mkdtempSync(join(tmpdir(), "doops-amp-auth-route-test-"))
symlinkSync(join(root, "node_modules"), join(fixture, "node_modules"), "dir")
const compiled = new Map()
after(() => rmSync(fixture, { recursive: true, force: true }))

function sourceModule(filename) {
  filename = resolve(filename)
  if (compiled.has(filename)) return compiled.get(filename)
  const output = join(fixture, `${compiled.size}.mjs`)
  const url = pathToFileURL(output).href
  compiled.set(filename, url)
  let javascript = TypeScript.transpile(readFileSync(filename, "utf8"), {
    module: TypeScript.ModuleKind.ESNext,
    target: TypeScript.ScriptTarget.ES2022,
  }, filename)
  const parsed = TypeScript.createSourceFile(filename, javascript, TypeScript.ScriptTarget.ES2022, true, TypeScript.ScriptKind.JS)
  for (const statement of parsed.statements.filter((statement) =>
    (TypeScript.isImportDeclaration(statement) || TypeScript.isExportDeclaration(statement)) && statement.moduleSpecifier,
  ).reverse()) {
    const specifier = statement.moduleSpecifier
    const name = specifier.text
    if (!name.startsWith(".") && !name.startsWith("@/")) continue
    const source = name.startsWith("@/") ? join(root, name.slice(2)) : name
    const resolved = TypeScript.resolveModuleName(source, filename, {
      moduleResolution: TypeScript.ModuleResolutionKind.Bundler,
      module: TypeScript.ModuleKind.ESNext,
    }, TypeScript.sys).resolvedModule
    assert.ok(resolved && resolved.resolvedFileName.startsWith(root) && resolved.resolvedFileName.endsWith(".ts"))
    javascript = javascript.slice(0, specifier.getStart(parsed)) +
      JSON.stringify(sourceModule(resolved.resolvedFileName)) +
      javascript.slice(specifier.end)
  }
  writeFileSync(output, javascript)
  return url
}

const configRoute = await import(sourceModule(join(root, "app/api/auth/amp/config/route.ts")))
const loginRoute = await import(sourceModule(join(root, "app/api/auth/amp/login/route.ts")))
const gateway = "http://127.0.0.1:18080"
const TOKEN = "doops-synthetic-amp-token-9f2a"

test("GET /api/auth/amp/config forwards Gateway AMP config and sets no-store", async (t) => {
  const prevAllowed = process.env.DOOPS_ALLOWED_GATEWAYS
  process.env.DOOPS_ALLOWED_GATEWAYS = gateway
  t.after(() => { process.env.DOOPS_ALLOWED_GATEWAYS = prevAllowed })

  t.mock.method(globalThis, "fetch", async (url) => {
    assert.equal(String(url), `${gateway}/v1/auth/amp/config`)
    return Response.json({
      enabled: true,
      display_name: "AMP 统一登录",
      app_code: "DOOPS",
      tenant_id: "8",
      local_login_mode: "admin_only",
      target_grant_mode: "amp_sync",
    })
  })

  const res = await configRoute.GET(new Request(`http://console.test/api/auth/amp/config?gateway=${encodeURIComponent(gateway)}`))
  assert.equal(res.status, 200)
  assert.equal(res.headers.get("cache-control"), "no-store")
  const body = await res.json()
  assert.equal(body.enabled, true)
  assert.equal(body.local_login_mode, "admin_only")
  assert.equal(body.target_grant_mode, "amp_sync")
})

test("POST /api/auth/amp/login exchanges AMP credentials, sets HttpOnly session cookie, and rejects cross-origin", async (t) => {
  const prevAllowed = process.env.DOOPS_ALLOWED_GATEWAYS
  process.env.DOOPS_ALLOWED_GATEWAYS = gateway
  t.after(() => { process.env.DOOPS_ALLOWED_GATEWAYS = prevAllowed })

  // Cross-origin mutation must be rejected before calling Gateway.
  const crossRes = await loginRoute.POST(new Request("http://console.test/api/auth/amp/login", {
    method: "POST",
    headers: { "Content-Type": "application/json", Origin: "https://evil.example.test" },
    body: JSON.stringify({ gateway, username: "alice", password: "synthetic-password" }),
  }))
  assert.equal(crossRes.status, 403)

  const calls = []
  t.mock.method(globalThis, "fetch", async (url, init = {}) => {
    calls.push({ url: String(url), init })
    if (String(url) === `${gateway}/v1/auth/amp/login`) {
      const payload = JSON.parse(String(init.body || "{}"))
      assert.equal(payload.username, "alice")
      assert.equal(payload.password, "synthetic-password")
      return Response.json({ token: TOKEN })
    }
    if (String(url) === `${gateway}/v1/auth/me`) {
      return Response.json({
        user_id: "usr_amp_alice",
        username: "amp:u-alice-01",
        is_admin: true,
        token_id: "tok_amp_01",
        issued_at: "2027-01-02T00:00:00Z",
        expires_at: new Date(Date.now() + 3600 * 1000).toISOString(),
      })
    }
    throw new Error(`unexpected fetch: ${url}`)
  })

  const res = await loginRoute.POST(new Request("http://console.test/api/auth/amp/login", {
    method: "POST",
    headers: { "Content-Type": "application/json", Origin: "http://console.test" },
    body: JSON.stringify({ gateway, username: "alice", password: "synthetic-password" }),
  }))
  assert.equal(res.status, 200)
  assert.equal(res.headers.get("cache-control"), "no-store")
  const setCookie = res.headers.get("set-cookie") || ""
  assert.ok(setCookie.includes("HttpOnly"), "expected HttpOnly session cookie")
  assert.ok(!setCookie.includes("synthetic-password"), "password must never appear in cookies")
  const body = await res.json()
  assert.equal(body.authenticated, true)
  assert.equal(body.username, "amp:u-alice-01")
  assert.equal(body.isAdmin, true)
  assert.equal(calls.length, 2)
})
