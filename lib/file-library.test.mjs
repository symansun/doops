import assert from "node:assert/strict"
import test from "node:test"
import { DEFAULT_FILE_LIBRARY_ROOT, FL_PROBE_BEGIN, FL_PROBE_END, absolutePathUnderRoot, buildAskAiWithFilePrompt, isImageFile, isMarkdownFile, isPdfFile, isTextEditableFile, isVulnReportCandidate, joinPathUnderRoot, joinWorkspacePath, parentPathUnderRoot, parseFileLibraryProbeOutput, relativePathUnderRoot, workspaceAbsolutePath, workspaceRelativePath, workspaceRootPath } from "./file-library.ts"

test("Given file library root paths, When joining and resolving relative paths, Then traversal is rejected and nested paths resolve cleanly", () => {
  assert.equal(relativePathUnderRoot("/data/doops/files", "/data/doops/files"), "")
  assert.equal(
    relativePathUnderRoot("/data/doops/files", "/data/doops/files/security-reports/web/report.pdf"),
    "security-reports/web/report.pdf",
  )
  assert.equal(relativePathUnderRoot("/data/doops/files", "/etc/passwd"), null)
  assert.equal(relativePathUnderRoot("/data/doops/files", "/data/doops/files/../secret"), null)

  assert.equal(
    joinPathUnderRoot("/data/doops/files", "/data/doops/files/knowledge", "runbooks/nginx.md"),
    "/data/doops/files/knowledge/runbooks/nginx.md",
  )
  assert.equal(joinPathUnderRoot("/data/doops/files", "/data/doops/files/knowledge", "../etc/passwd"), null)
  assert.equal(
    parentPathUnderRoot("/data/doops/files", "/data/doops/files/knowledge/runbooks"),
    "/data/doops/files/knowledge",
  )
  assert.equal(parentPathUnderRoot("/data/doops/files", "/data/doops/files"), "/data/doops/files")
  assert.equal(absolutePathUnderRoot("/data/doops/files", "shared/test.txt"), "/data/doops/files/shared/test.txt")
})

test("Given probe output from an Agent, When parsing mount status, Then persistent PVC vs overlay is reported honestly", () => {
  const pvcOut = [
    "noise",
    FL_PROBE_BEGIN,
    "ROOT=/data/doops/files",
    "FSTYPE=ext4",
    "TOTAL=21474836480",
    "FREE=19327352832",
    "MOUNT=/data/doops",
    FL_PROBE_END,
  ].join("\n")
  const pvc = parseFileLibraryProbeOutput(pvcOut)
  assert.equal(pvc.probed, true)
  assert.equal(pvc.persistent, true)
  assert.equal(pvc.root, "/data/doops/files")
  assert.equal(pvc.fstype, "ext4")
  assert.equal(pvc.freeBytes, 19327352832)

  const overlayOut = [
    FL_PROBE_BEGIN,
    "ROOT=/data/doops/files",
    "FSTYPE=overlay",
    "TOTAL=107374182400",
    "FREE=53687091200",
    "MOUNT=/",
    FL_PROBE_END,
  ].join("\n")
  const overlay = parseFileLibraryProbeOutput(overlayOut)
  assert.equal(overlay.probed, true)
  assert.equal(overlay.persistent, false)
  assert.equal(overlay.fstype, "overlay")

  const empty = parseFileLibraryProbeOutput("nothing here")
  assert.equal(empty.probed, false)
  assert.equal(empty.root, DEFAULT_FILE_LIBRARY_ROOT)
})

test("Given file paths, When classifying file types and building AI prompts, Then markdown/pdf/image/reports are recognized", () => {
  assert.equal(isMarkdownFile("/data/doops/files/knowledge/sop.md"), true)
  assert.equal(isPdfFile("/data/doops/files/security-reports/web/audit.pdf"), true)
  assert.equal(isImageFile("/data/doops/files/shared/shot.png"), true)
  assert.equal(isTextEditableFile("/data/doops/files/shared/config.yaml"), true)
  assert.equal(isTextEditableFile("/data/doops/files/security-reports/web/audit.pdf"), false)
  assert.equal(isVulnReportCandidate("/data/doops/files/security-reports/host/scan.docx"), true)

  const prompt = buildAskAiWithFilePrompt({
    filePath: "/data/doops/files/knowledge/sop.md",
    relativePath: "knowledge/sop.md",
    target: { key: "prod-east/admin", cluster: "prod-east", instance: "admin", status: "online" },
    scope: "library",
  })
  assert.match(prompt, /持久化文件库/)
  assert.match(prompt, /\/data\/doops\/files\/knowledge\/sop\.md/)
})

// Consolidated from lib/workspace-path.test.mjs
{
  test("workspace file paths use relative Agent paths inside the session root", () => {
    assert.equal(workspaceRootPath("session-a"), "/root/ws/session-a")
    assert.equal(
      workspaceRelativePath("session-a", "/root/ws/session-a/src/main.ts"),
      "src/main.ts",
    )
    assert.equal(
      workspaceAbsolutePath("session-a", "src/main.ts"),
      "/root/ws/session-a/src/main.ts",
    )
  })

  test("workspace paths reject absolute, traversal, sibling, and invalid session paths", () => {
    assert.equal(workspaceRelativePath("session-a", "/root/ws/session-b/secret.txt"), null)
    assert.equal(workspaceRelativePath("session-a", "/root/ws/session-a/../secret.txt"), null)
    assert.equal(workspaceAbsolutePath("session-a", "/etc/passwd"), null)
    assert.equal(workspaceAbsolutePath("session-a", "../secret.txt"), null)
    assert.equal(workspaceRootPath("../session-a"), null)
    assert.equal(workspaceRootPath("session/a"), null)
  })

  test("new and uploaded files remain under the current workspace directory", () => {
    assert.equal(
      joinWorkspacePath("session-a", "/root/ws/session-a/src", "nested/file.ts"),
      "/root/ws/session-a/src/nested/file.ts",
    )
    assert.equal(
      joinWorkspacePath("session-a", "/root/ws/session-a/src", "../outside.ts"),
      null,
    )
    assert.equal(
      joinWorkspacePath("session-a", "/root/ws/session-a/src", "/tmp/outside.ts"),
      null,
    )
  })

  test("literal file names are not silently rewritten or interpreted as shell", () => {
    for (const name of ["folder name/file.txt", "prefix$(printf marker)", "quote'file", "a\\b"]) {
      assert.equal(workspaceAbsolutePath("session-a", name), `/root/ws/session-a/${name}`)
      assert.equal(workspaceRelativePath("session-a", `/root/ws/session-a/${name}`), name)
    }
    assert.equal(workspaceAbsolutePath("session-a", " file.txt"), null)
    assert.equal(workspaceAbsolutePath("session-a", "file.txt "), null)
  })
}
