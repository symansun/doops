// The console image is built from one repository revision, so the changelog
// that revision carries is exactly the release log the console should show.
// Reading it while the page renders keeps the dialog a build artifact: no
// Gateway call, no network feed, and nothing to fetch at runtime.
//
// The file is optional. A checkout without CHANGELOG.md (or a vendor build
// that strips it) still renders the console; the dialog has no notes and its
// entry stays disabled instead of failing the page.

import { existsSync } from "node:fs"
import { readFile } from "node:fs/promises"
import { join } from "node:path"

import { parseChangelog, type ChangelogRelease } from "../console/changelog.ts"

export const CHANGELOG_FILENAME = "CHANGELOG.md"

export async function loadChangelogMarkdown(root?: string): Promise<string | null> {
  const base = root ?? process.cwd()
  const direct = join(base, CHANGELOG_FILENAME)
  const target =
    (root === undefined || root === process.cwd()) && !existsSync(direct) && existsSync(join(base, "..", CHANGELOG_FILENAME))
      ? join(base, "..", CHANGELOG_FILENAME)
      : direct
  try {
    return await readFile(target, "utf8")
  } catch {
    return null
  }
}

export async function loadChangelogReleases(root?: string): Promise<ChangelogRelease[]> {
  const markdown = await loadChangelogMarkdown(root)
  if (!markdown) return []
  return parseChangelog(markdown).releases
}
