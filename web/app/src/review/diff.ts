/**
 * A pure parser for the unified diff GitHub and `git diff` write. Hunk line
 * counts, not line prefixes, say where a hunk ends, so a removed line that
 * reads `-- a/x` (shown as `--- a/x`) stays a line.
 */

/** A row as the page shows it. A thread anchors to a row by side and line number. */
export type DiffRow =
  /** `text` is git's section heading, the function the hunk sits in */
  | { kind: "hunk"; text: string; old: number; new: number }
  | { kind: "context"; text: string; old: number; new: number }
  | { kind: "addition"; text: string; new: number }
  | { kind: "deletion"; text: string; old: number }
  /** Git's own remark on the row above, "No newline at end of file" */
  | { kind: "remark"; text: string }

export type DiffFile = {
  /** The new path, or the old one of a deleted file */
  path: string
  /** Set when the file was renamed or copied */
  oldPath?: string
  status: "modified" | "added" | "deleted" | "renamed" | "copied"
  binary: boolean
  oldMode?: string
  newMode?: string
  /** Blob ids from the `index` line, abbreviated as git wrote them */
  oldBlob?: string
  newBlob?: string
  additions: number
  deletions: number
  rows: DiffRow[]
}

const HUNK = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@ ?(.*)$/
const INDEX = /^index ([0-9a-f]+)\.\.([0-9a-f]+)/
const ESCAPES: Record<string, number> = { a: 7, b: 8, t: 9, n: 10, v: 11, f: 12, r: 13, '"': 34, "\\": 92 }

/** Reads a path git quoted: C escapes, with non-ASCII bytes in octal */
function unquote(quoted: string): string {
  const bytes: number[] = []
  const body = quoted.slice(1, -1)
  for (let i = 0; i < body.length; i++) {
    if (body[i] !== "\\") {
      bytes.push(...new TextEncoder().encode(body[i]))
      continue
    }
    const octal = /^[0-7]{3}/.exec(body.slice(i + 1, i + 4))
    if (octal) {
      bytes.push(parseInt(octal[0], 8))
      i += 3
    } else {
      i++
      bytes.push(ESCAPES[body[i]] ?? body.charCodeAt(i))
    }
  }
  return new TextDecoder().decode(new Uint8Array(bytes))
}

/** A path as a header line writes it. Git ends one that holds a space with a tab. */
function readPath(raw: string): string {
  const path = raw.replace(/\t$/, "")
  return path.startsWith('"') && path.endsWith('"') ? unquote(path) : path
}

/** The path of a `---` or `+++` line without its a/ or b/, or undefined for /dev/null */
function sidePath(line: string): string | undefined {
  const path = readPath(line.slice(4))
  return path === "/dev/null" ? undefined : path.replace(/^[ab]\//, "")
}

/** The two paths of a `diff --git` line, which are all a mode change or a binary file has */
function gitPaths(rest: string): [string, string] {
  const half = (rest.length - 1) / 2
  // An unquoted path may hold " b/", so prefer the split where both sides agree
  if (rest.startsWith("a/") && rest[half] === " " && rest.slice(2, half) === rest.slice(half + 3)) return [rest.slice(2, half), rest.slice(half + 3)]
  const m = /^("(?:[^"\\]|\\.)*"|a\/.*?) ("(?:[^"\\]|\\.)*"|b\/.*)$/.exec(rest)
  if (!m) return [rest, rest]
  return [readPath(m[1]).replace(/^a\//, ""), readPath(m[2]).replace(/^b\//, "")]
}

export function parseDiff(diff: string): DiffFile[] {
  const files: DiffFile[] = []
  // Only \n ends a line: a \r or a U+2028 belongs to the text
  const lines = diff.split("\n")
  if (lines.at(-1) === "") lines.pop()

  let file: DiffFile | undefined
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]
    if (line.startsWith("diff --git ")) {
      const [from, to] = gitPaths(line.slice("diff --git ".length))
      file = { path: to, status: "modified", binary: false, additions: 0, deletions: 0, rows: [] }
      if (from !== to) file.oldPath = from
      files.push(file)
      continue
    }
    if (!file) continue

    const hunk = HUNK.exec(line)
    if (hunk) {
      i = readHunk(file, hunk, lines, i)
      continue
    }
    const after = (prefix: string) => (line.startsWith(prefix) ? line.slice(prefix.length) : undefined)
    const index = INDEX.exec(line)
    if (index) [file.oldBlob, file.newBlob] = [index[1], index[2]]
    else if (after("old mode ")) file.oldMode = after("old mode ")
    else if (after("new mode ")) file.newMode = after("new mode ")
    else if (after("new file mode ")) {
      file.status = "added"
      file.newMode = after("new file mode ")
    } else if (after("deleted file mode ")) {
      file.status = "deleted"
      file.oldMode = after("deleted file mode ")
    } else if (after("rename from ") || after("copy from ")) {
      file.status = line.startsWith("copy") ? "copied" : "renamed"
      file.oldPath = readPath(line.slice(line.indexOf(" from ") + 6))
    } else if (after("rename to ") || after("copy to ")) file.path = readPath(line.slice(line.indexOf(" to ") + 4))
    else if (line.startsWith("Binary files ") || line === "GIT binary patch") file.binary = true
    else if (line.startsWith("--- ")) {
      if (file.status === "deleted") file.path = sidePath(line) ?? file.path
    } else if (line.startsWith("+++ ")) file.path = sidePath(line) ?? file.path
  }
  return files
}

/** Reads the hunk whose header is lines[at] and returns the index of its last line */
function readHunk(file: DiffFile, header: RegExpExecArray, lines: string[], at: number): number {
  let old = Number(header[1])
  let now = Number(header[3])
  let oldLeft = Number(header[2] ?? 1)
  let newLeft = Number(header[4] ?? 1)
  file.rows.push({ kind: "hunk", text: header[5], old, new: now })
  let i = at + 1
  for (; i < lines.length; i++) {
    const line = lines[i]
    if (line.startsWith("\\")) {
      file.rows.push({ kind: "remark", text: line.slice(1).trim() })
      continue
    }
    if (oldLeft <= 0 && newLeft <= 0) break
    const text = line.slice(1)
    if (line[0] === "+") {
      file.rows.push({ kind: "addition", text, new: now++ })
      file.additions++
      newLeft--
    } else if (line[0] === "-") {
      file.rows.push({ kind: "deletion", text, old: old++ })
      file.deletions++
      oldLeft--
    } else if (line[0] === " " || line === "") {
      // An empty line is a blank context line whose space a tool trimmed
      file.rows.push({ kind: "context", text, old: old++, new: now++ })
      oldLeft--
      newLeft--
    } else break // a hunk cut short
  }
  return i - 1
}

/** The lines a file's diff shows, hunk headings and remarks left out */
export function lineCount(file: DiffFile): number {
  return file.rows.reduce((n, r) => n + (r.kind === "hunk" || r.kind === "remark" ? 0 : 1), 0)
}

const LOCKFILES = new Set(["go.sum", "package-lock.json", "pnpm-lock.yaml", "yarn.lock", "Cargo.lock", "poetry.lock", "uv.lock", "Gemfile.lock"])
const GENERATED_PATH = /_templ\.go$|\.pb\.go$|(^|\/)(gen|generated|vendor|third_party|node_modules|__snapshots__)\//
const GENERATED_HEADER = /Code generated .* DO NOT EDIT|auto-generated by/

/** Whether a tool wrote the file: the paths and header of review.Mechanical (internal/review/guide.go) */
export function isGenerated(file: DiffFile): boolean {
  if (LOCKFILES.has(file.path.split("/").at(-1) ?? "") || GENERATED_PATH.test(file.path)) return true
  return file.rows.slice(1, 6).some((r) => GENERATED_HEADER.test(r.text))
}
