// Server-side documentation loader for `/docs/[slug]`.
// Reads authoritative Markdown directly from `backend/docs/` (copied into the
// Docker image by Dockerfile.web) so the web portal never drifts from repo truth.

import { existsSync } from "node:fs"
import { readFile } from "node:fs/promises"
import { join } from "node:path"

import { readingMinutes } from "./blog-format.ts"
import {
  DOCS_CATALOG,
  adjacentDocs,
  findDocBySlug,
  rewriteDocLinks,
  type DocEntry,
  type DocSearchEntry,
} from "./docs-catalog.ts"
import { extractMarkdownToc, type MarkdownTocItem } from "../core/markdown-render.ts"

export interface LoadedDoc {
  entry: DocEntry
  /** Clean Markdown body with YAML frontmatter and redundant leading H1 stripped. */
  body: string
  /** Heading title extracted from the source H1 (falls back to catalog title). */
  headingTitle: string
  toc: MarkdownTocItem[]
  readingMinutes: number
  prev: DocEntry | null
  next: DocEntry | null
}

const FRONT_MATTER_OPEN = /^---[ \t]*\r?\n/
const FRONT_MATTER_CLOSE = /^---[ \t]*(?:\r?\n|$)/m

export function docsRoot(root?: string): string {
  const base = root ?? process.cwd()
  const direct = join(base, "backend", "docs")
  if ((root === undefined || root === process.cwd()) && !existsSync(direct) && existsSync(join(base, "..", "backend", "docs"))) {
    return join(base, "..", "backend", "docs")
  }
  return direct
}

function stripFrontMatter(markdown: string): string {
  const text = markdown.replace(/^\uFEFF/, "")
  const open = FRONT_MATTER_OPEN.exec(text)
  if (!open) return text
  const rest = text.slice(open[0].length)
  const close = FRONT_MATTER_CLOSE.exec(rest)
  if (!close || close.index === undefined) return text
  return rest.slice(close.index + close[0].length).replace(/^\r?\n+/, "")
}

function stripLeadingHeading(markdown: string): { heading: string | null; body: string } {
  const lines = markdown.replace(/\r\n/g, "\n").split("\n")
  let idx = 0
  while (idx < lines.length && lines[idx].trim() === "") idx += 1
  if (idx >= lines.length) return { heading: null, body: markdown }
  const match = /^#\s+(.+?)\s*$/.exec(lines[idx].trim())
  if (!match) return { heading: null, body: markdown }
  const remaining = lines.slice(idx + 1).join("\n").replace(/^\n+/, "")
  return { heading: match[1].trim(), body: remaining }
}

export async function loadDocBySlug(
  slug: string,
  root?: string,
  options?: { showGitHubLinks?: boolean },
): Promise<LoadedDoc | null> {
  const entry = findDocBySlug(slug)
  if (!entry || !entry.sourcePath) return null

  const fullPath = join(docsRoot(root), entry.sourcePath)
  const raw = await readFile(fullPath, "utf8").catch(() => null)
  if (raw === null) return null

  const withoutFm = stripFrontMatter(raw)
  const { heading, body: withoutH1 } = stripLeadingHeading(withoutFm)
  const rewritten = rewriteDocLinks(withoutH1, entry.sourcePath, options)
  const toc = extractMarkdownToc(rewritten).filter((item) => item.level >= 2 && item.level <= 3)
  const { prev, next } = adjacentDocs(slug)

  return {
    entry,
    body: rewritten,
    headingTitle: heading || entry.title,
    toc,
    readingMinutes: readingMinutes(rewritten),
    prev,
    next,
  }
}

export function allCatalogDocs(): DocEntry[] {
  return DOCS_CATALOG
}

function toPlainSearchText(markdown: string): string {
  return markdown
    .replace(/```[\s\S]*?```/g, " ")
    .replace(/`([^`]+)`/g, "$1")
    .replace(/!\[[^\]]*\]\([^)]*\)/g, " ")
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
    .replace(/^#{1,6}\s+/gm, "")
    .replace(/[>*_|~]/g, " ")
    .replace(/\s+/g, " ")
    .trim()
    .slice(0, 6000)
}

const searchIndexCache = new Map<string, Promise<DocSearchEntry[]>>()

export function buildDocsSearchIndex(root?: string): Promise<DocSearchEntry[]> {
  const cacheKey = root ?? process.cwd()
  const cached = searchIndexCache.get(cacheKey)
  if (cached) return cached

  const pending = Promise.all(
    DOCS_CATALOG.map(async (entry): Promise<DocSearchEntry> => {
      if (!entry.sourcePath) {
        return { slug: entry.slug, headings: [], bodyText: "" }
      }
      const raw = await readFile(join(docsRoot(root), entry.sourcePath), "utf8").catch(() => null)
      if (raw === null) {
        return { slug: entry.slug, headings: [], bodyText: "" }
      }
      const withoutFm = stripFrontMatter(raw)
      const { body } = stripLeadingHeading(withoutFm)
      const headings = extractMarkdownToc(body)
        .filter((item) => item.level >= 2 && item.level <= 3)
        .map((item) => item.text)
      return {
        slug: entry.slug,
        headings,
        bodyText: toPlainSearchText(body),
      }
    }),
  )
  searchIndexCache.set(cacheKey, pending)
  return pending
}
