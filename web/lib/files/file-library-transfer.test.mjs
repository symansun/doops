import assert from "node:assert/strict"
import test from "node:test"
import { EMPTY_MAINTENANCE_LOG, MAX_TRANSFER_BYTES, TRANSFER_CHUNK_BYTES, assembleReadChunkCommand, assembleStatCommand, assembleUploadCommand, cleanErrorText, cleanResultText, cleanWorkspaceRequest, decodeBase64, encodeBase64Chunk, listDirectoryCommand, maintenanceFailure, maintenanceOutput, parseDirectoryListing, parseSentinelBlock, parseStatBlock, parseUploadReceipt, partFileName, planUploadParts, shq } from "./file-library-transfer.ts"
import { demoCallTool } from "../demo/demo.ts"
import { callTool } from "../core/client.ts"

test("Given byte lengths at chunk and transfer boundaries, When planning parts, Then counts and rejection match", () => {
  assert.equal(planUploadParts(0), 1, "empty file still writes one empty part")
  assert.equal(planUploadParts(1), 1)
  assert.equal(planUploadParts(TRANSFER_CHUNK_BYTES), 1)
  assert.equal(planUploadParts(TRANSFER_CHUNK_BYTES + 1), 2)
  assert.equal(planUploadParts(MAX_TRANSFER_BYTES), Math.ceil(MAX_TRANSFER_BYTES / TRANSFER_CHUNK_BYTES))
  assert.throws(() => planUploadParts(MAX_TRANSFER_BYTES + 1), /64 MiB/)
  assert.throws(() => planUploadParts(-1), /无效/)
})

test("Given random bytes, When encoded per chunk and decoded, Then data round-trips", () => {
  const bytes = new Uint8Array(TRANSFER_CHUNK_BYTES + 123)
  for (let i = 0; i < bytes.length; i++) bytes[i] = (i * 31 + 7) & 0xff
  let assembled = ""
  for (let i = 0; i < bytes.length; i += TRANSFER_CHUNK_BYTES) {
    assembled += encodeBase64Chunk(bytes.subarray(i, i + TRANSFER_CHUNK_BYTES))
  }
  assert.deepEqual(decodeBase64(assembled), bytes)
  assert.equal(partFileName(0), "00000.b64")
  assert.equal(partFileName(42), "00042.b64")
})

test("Given paths with spaces and single quotes, When assembling the upload command, Then quoting, sha check and trap cleanup are present", () => {
  const cmd = assembleUploadCommand({
    root: "/root/ws/console-x",
    partsDir: "/root/ws/console-x/.doops-upload/ab12cd34ef56",
    target: "/root/ws/console-x/dir with space/it's.bin",
    sha256: "a".repeat(64),
  })
  assert.match(cmd, /set -e/)
  assert.match(cmd, /trap cleanup EXIT/)
  assert.match(cmd, /rm -rf -- '\/root\/ws\/console-x\/\.doops-upload\/ab12cd34ef56'/)
  assert.match(cmd, /rmdir -- "\$\(dirname -- '\/root\/ws\/console-x\/\.doops-upload\/ab12cd34ef56'\)" 2>\/dev\/null \|\| true/)
  assert.match(cmd, /'\/root\/ws\/console-x\/dir with space\/it'\\''s\.bin\.doops-tmp'/)
  assert.match(cmd, /cat '\/root\/ws\/console-x\/\.doops-upload\/ab12cd34ef56'\/\*\.b64 \| base64 -d/)
  assert.match(cmd, /sha256sum .* \| cut -d' ' -f1/)
  assert.match(cmd, new RegExp(`\\[ "\\$actual" != "${"a".repeat(64)}" \\]`))
  assert.match(cmd, /mv -f -- .*\.doops-tmp' '/)
  assert.match(cmd, new RegExp(`DOOPS_UPLOAD_OK ${"a".repeat(64)}`))
})

test("Given shell outputs, When parsing the upload receipt, Then ok, mismatch and missing sentinel are distinguished", () => {
  const sha = "b".repeat(64)
  assert.deepEqual(parseUploadReceipt(`noise\nDOOPS_UPLOAD_OK ${sha}\n`, sha), { ok: true, error: "" })
  assert.equal(parseUploadReceipt("partial\nsha256 mismatch\n", sha).ok, false)
  assert.match(parseUploadReceipt("partial\nsha256 mismatch\n", sha).error, /SHA-256/)
  assert.equal(parseUploadReceipt("nothing useful\n", sha).ok, false)
  assert.match(parseUploadReceipt("nothing useful\n", sha).error, /回执/)
  assert.equal(parseUploadReceipt(`DOOPS_UPLOAD_OK ${"c".repeat(64)}`, sha).ok, false, "receipt for a different sha does not count")
})

test("Given noisy shell output, When parsing sentinel blocks, Then inner content is returned or null", () => {
  const stat = assembleStatCommand("/root/ws/console-x/f.bin")
  assert.match(stat, /stat -c %s '\/root\/ws\/console-x\/f\.bin'/)
  assert.match(stat, /sha256sum/)
  const output = `\rheartbeat\n__DOOPS_STAT_BEGIN__\n12345\n${"d".repeat(64)}\n__DOOPS_STAT_END__\ntrailing\n`
  assert.deepEqual(parseStatBlock(output), { size: 12345, sha256: "d".repeat(64) })
  assert.equal(parseStatBlock("no markers"), null)
  assert.equal(parseStatBlock(`__DOOPS_STAT_BEGIN__\nabc\n${"d".repeat(64)}\n__DOOPS_STAT_END__`), null)

  const chunk = assembleReadChunkCommand("/root/ws/console-x/f.bin", 3 * TRANSFER_CHUNK_BYTES, TRANSFER_CHUNK_BYTES)
  assert.match(chunk, /tail -c \+9437185 .* \| head -c 3145728 \| base64 -w0/)
  const b64 = parseSentinelBlock(`x\n__DOOPS_B64_BEGIN__\nQUJD\n__DOOPS_B64_END__\ny`, "__DOOPS_B64_BEGIN__", "__DOOPS_B64_END__")
  assert.equal(b64, "QUJD")
  assert.equal(parseSentinelBlock("missing", "__DOOPS_B64_BEGIN__", "__DOOPS_B64_END__"), null)
  assert.deepEqual(decodeBase64(b64), new Uint8Array([65, 66, 67]))
})

test("Given shell quoting inputs, When quoting, Then embedded single quotes are escaped", () => {
  assert.equal(shq("plain"), "'plain'")
  assert.equal(shq("a'b"), "'a'\\''b'")
})

// Consolidated from lib/files-listing.test.mjs
{
  const root = "/root/ws/console-6lacl52e"

  async function demoShell(command) {
    let output = ""
    await demoCallTool({ tool: "doops_shell", arguments: { session_id: "console-6lacl52e", command } }, (ev) => {
      if (ev.type === "output") output += ev.data
    })
    return output
  }

  test("listing the workspace root creates it first so a new session lists as empty", () => {
    assert.equal(listDirectoryCommand(root, root), `mkdir -p '${root}'; ls -1Ap '${root}'`)
    assert.deepEqual(parseDirectoryListing(""), { entries: [], error: "" })
  })

  test("listing a subdirectory never creates it and reports a missing one as an error", () => {
    const sub = `${root}/releases`
    assert.equal(listDirectoryCommand(root, sub), `ls -1Ap '${sub}'`)
    for (const output of [
      `ls: cannot access '${sub}': No such file or directory\n`,
      `ls: 无法访问 '${sub}': 没有那个文件或目录\n`,
    ]) {
      const parsed = parseDirectoryListing(output)
      assert.deepEqual(parsed.entries, [])
      assert.equal(parsed.error, output.trim())
    }
  })

  test("listing quotes the path and sorts directories before files", () => {
    assert.equal(listDirectoryCommand(root, `${root}/it's`), `ls -1Ap '${root}/it'\\''s'`)
    assert.deepEqual(parseDirectoryListing("b.txt\nz/\na.md\nc/\n").entries, [
      { name: "c", isDir: true },
      { name: "z", isDir: true },
      { name: "a.md", isDir: false },
      { name: "b.txt", isDir: false },
    ])
  })

  test("demo mode recognizes the mkdir-then-ls root listing command", async () => {
    const output = await demoShell(listDirectoryCommand(root, root))
    const parsed = parseDirectoryListing(output)
    assert.equal(parsed.error, "")
    assert.ok(parsed.entries.length > 0)
    assert.ok(parsed.entries.some((e) => e.isDir))
  })

  test("demo mode still reports a missing subdirectory", async () => {
    const output = await demoShell(listDirectoryCommand(root, `${root}/missing`))
    const parsed = parseDirectoryListing(output)
    assert.deepEqual(parsed.entries, [])
    assert.match(parsed.error, /没有那个文件或目录/)
  })
}

// Consolidated from lib/files-maintenance.test.mjs
{
  const sessionId = "console-6lacl52e"

  // Mirrors FilesPanel.cleanWorkspace: every event and the thrown error go through the same reducers.
  async function runLikePanel(call) {
    let log = EMPTY_MAINTENANCE_LOG
    try {
      await call((ev) => {
        if (ev.type === "output") log = maintenanceOutput(log, ev.data)
        else if (ev.type === "result") log = maintenanceOutput(log, cleanResultText(ev.result.content[0].text))
        else if (ev.type === "error") log = maintenanceFailure(log, ev.error)
      })
    } catch (err) {
      log = maintenanceFailure(log, err.message)
    }
    return log
  }

  test("clean workspace sends both session_id and workspace for the current session", () => {
    assert.deepEqual(cleanWorkspaceRequest(sessionId), { session_id: sessionId, workspace: sessionId })
    for (const bad of ["", " console-a", "../console-a", "console/a", "console\\a", ".hidden", "a..b"]) {
      assert.throws(() => cleanWorkspaceRequest(bad), { message: /^当前会话无效，无法清理工作区$/ }, JSON.stringify(bad))
    }
  })

  test("Agent errors and results are shown in Chinese; unknown text is kept", () => {
    for (const [raw, expected] of [
      ['unsafe session id: ""', '工作区会话无效：""'],
      ["invalid clean workspace params: workspace", "清理参数格式无效：workspace"],
      ["Gateway authentication rejected", "Gateway authentication rejected"],
    ]) {
      assert.equal(cleanErrorText(raw), expected, raw)
    }
    assert.equal(cleanResultText(`Cleaned workspace and bare repo: ${sessionId}`), `已删除工作区和 Git 裸仓库：${sessionId}`)
  })

  test("the same failure is recorded once; distinct failures are all kept", () => {
    for (const [name, raws, expected] of [
      ["event then throw", ['unsafe session id: ""', 'unsafe session id: ""'], ['工作区会话无效：""']],
      ["two different", ["连接错误: reset", "连接已结束，未收到工具执行结果"], ["连接错误: reset", "连接已结束，未收到工具执行结果"]],
      ["empty message", [""], ["执行失败"]],
    ]) {
      const log = raws.reduce((acc, raw) => maintenanceFailure(acc, raw), EMPTY_MAINTENANCE_LOG)
      assert.deepEqual(log.errors, expected, name)
    }
  })

  test("a Gateway tool error reaches the panel log once, with the clean arguments on the wire", async (t) => {
    const bodies = []
    t.mock.method(globalThis, "fetch", async (_url, request) => {
      bodies.push(JSON.parse(request.body))
      return new Response(JSON.stringify({ type: "result", result: { isError: true, content: [{ type: "text", text: 'unsafe session id: ""' }] } }) + "\n")
    })
    const session = { gateway: "https://gateway.example.test", token: "synthetic-token" }
    const log = await runLikePanel((onEvent) =>
      callTool(session, { cluster: "test", instance: "node", tool: "doops_clean_workspace", arguments: cleanWorkspaceRequest(sessionId) }, onEvent),
    )
    assert.deepEqual(bodies[0].arguments, { session_id: sessionId, workspace: sessionId })
    assert.deepEqual(log.errors, ['工作区会话无效：""'])
  })

  test("demo mode answers with the Agent contract for the clean tool", async () => {
    for (const [name, args, lines, errors] of [
      ["clean ok", cleanWorkspaceRequest(sessionId), [`已删除工作区和 Git 裸仓库：${sessionId}`], []],
      ["clean session only", { session_id: sessionId }, [], ['工作区会话无效：""']],
    ]) {
      const log = await runLikePanel((onEvent) => demoCallTool({ tool: "doops_clean_workspace", arguments: args }, onEvent))
      assert.deepEqual(log, { lines, errors }, name)
    }
  })
}
