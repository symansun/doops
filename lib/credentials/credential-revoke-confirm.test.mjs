import assert from "node:assert/strict"
import test from "node:test"
import { readFileSync } from "node:fs"

const panel = readFileSync(new URL("../../components/credentials/credential-panel.tsx", import.meta.url), "utf8")

test("Given the credential panel, When a destructive button is clicked, Then it opens a confirmation instead of revoking directly", () => {
  // Revoking a credential is terminal and cleans target materializations; unbinding cuts a
  // target off. Neither may run on a single click.
  assert.doesNotMatch(panel, /onClick=\{\(\) => revoke\(/, "revoke must go through the confirm modal")
  assert.doesNotMatch(panel, /onRevoke=\{\(binding\) => revokeBinding\(/, "unbind must go through the confirm modal")
  assert.match(panel, /setAction\(\{ kind: "revoke", credential: resource \}\)/)
  assert.match(panel, /setAction\(\{ kind: "revokeBinding", credential: resource, binding \}\)/)
})

test("Given the revoke confirmations, When confirmed, Then the real mutation runs once after the modal closes", () => {
  assert.match(panel, /data-testid="credential-revoke-confirm"/)
  assert.match(panel, /data-testid="credential-binding-revoke-confirm"/)
  // The executors are still the only place the API is called.
  assert.equal((panel.match(/await revokeCredential\(/g) ?? []).length, 1)
  assert.equal((panel.match(/await revokeCredentialBinding\(/g) ?? []).length, 1)
  assert.match(panel, /void revoke\(resource\)/)
  assert.match(panel, /void revokeBinding\(credential, binding\)/)
})
