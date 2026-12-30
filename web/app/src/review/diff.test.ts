import { describe, expect, it } from "vitest"
import { isGenerated, lineCount, parseDiff } from "./diff"

const one = (diff: string) => {
  const files = parseDiff(diff)
  expect(files).toHaveLength(1)
  return files[0]
}

describe("parseDiff", () => {
  it("numbers the lines of several hunks", () => {
    const file = one(`diff --git a/x.go b/x.go
index 1111111..2222222 100644
--- a/x.go
+++ b/x.go
@@ -1,3 +1,4 @@
 package x
+// A comment
 
 import "fmt"
@@ -40,2 +41 @@ func f() {
-	a := 1
 	return
`)
    expect(file).toMatchObject({ path: "x.go", status: "modified", additions: 1, deletions: 1, oldBlob: "1111111", newBlob: "2222222" })
    expect(file.oldPath).toBeUndefined()
    expect(file.rows).toEqual([
      { kind: "hunk", text: "", old: 1, new: 1 },
      { kind: "context", text: "package x", old: 1, new: 1 },
      { kind: "addition", text: "// A comment", new: 2 },
      { kind: "context", text: "", old: 2, new: 3 },
      { kind: "context", text: 'import "fmt"', old: 3, new: 4 },
      { kind: "hunk", text: "func f() {", old: 40, new: 41 },
      { kind: "deletion", text: "\ta := 1", old: 40 },
      { kind: "context", text: "\treturn", old: 41, new: 41 },
    ])
    expect(lineCount(file)).toBe(6)
  })

  it("keeps lines that look like file headers inside a hunk", () => {
    const files = parseDiff(`diff --git a/q.sql b/q.sql
--- a/q.sql
+++ b/q.sql
@@ -1,3 +1,3 @@
--- drop the old index
+++ i;
 diff --git a/fake b/fake
-@@ -1 +1 @@
+x
diff --git a/next b/next
--- a/next
+++ b/next
@@ -1 +1 @@
-a
+b
`)
    expect(files.map((f) => f.path)).toEqual(["q.sql", "next"])
    expect(files[0].rows.slice(1)).toEqual([
      { kind: "deletion", text: "-- drop the old index", old: 1 },
      { kind: "addition", text: "++ i;", new: 1 },
      { kind: "context", text: "diff --git a/fake b/fake", old: 2, new: 2 },
      { kind: "deletion", text: "@@ -1 +1 @@", old: 3 },
      { kind: "addition", text: "x", new: 3 },
    ])
  })

  it("reads a rename, with and without edits", () => {
    const files = parseDiff(`diff --git a/old/name.go b/new/name.go
similarity index 100%
rename from old/name.go
rename to new/name.go
diff --git a/a.go b/b.go
similarity index 90%
rename from a.go
rename to b.go
index 1111111..2222222 100644
--- a/a.go
+++ b/b.go
@@ -1 +1 @@
-x
+y
diff --git a/c.go b/d.go
similarity index 100%
copy from c.go
copy to d.go
`)
    expect(files.map(({ path, oldPath, status, rows }) => ({ path, oldPath, status, rows: rows.length }))).toEqual([
      { path: "new/name.go", oldPath: "old/name.go", status: "renamed", rows: 0 },
      { path: "b.go", oldPath: "a.go", status: "renamed", rows: 3 },
      { path: "d.go", oldPath: "c.go", status: "copied", rows: 0 },
    ])
  })

  it("reads new, deleted, empty, binary and mode-only files", () => {
    const files = parseDiff(`diff --git a/new.txt b/new.txt
new file mode 100644
index 0000000..2222222
--- /dev/null
+++ b/new.txt
@@ -0,0 +1 @@
+hi
diff --git a/gone.txt b/gone.txt
deleted file mode 100644
index 1111111..0000000
--- a/gone.txt
+++ /dev/null
@@ -1 +0,0 @@
-bye
diff --git a/empty b/empty
new file mode 100644
index 0000000..e69de29
diff --git a/logo with space.png b/logo with space.png
index 1111111..2222222 100644
Binary files a/logo with space.png and b/logo with space.png differ
diff --git a/patch.bin b/patch.bin
index 1111111..2222222 100644
GIT binary patch
literal 4
LcmZQzWMT#Y01f~L

literal 0
HcmV?d00001

diff --git a/run.sh b/run.sh
old mode 100644
new mode 100755
`)
    expect(files.map(({ path, status, binary, additions, deletions }) => [path, status, binary, additions, deletions])).toEqual([
      ["new.txt", "added", false, 1, 0],
      ["gone.txt", "deleted", false, 0, 1],
      ["empty", "added", false, 0, 0],
      ["logo with space.png", "modified", true, 0, 0],
      ["patch.bin", "modified", true, 0, 0],
      ["run.sh", "modified", false, 0, 0],
    ])
    expect(files[5]).toMatchObject({ oldMode: "100644", newMode: "100755" })
  })

  it("marks a missing newline at the end of either side", () => {
    const file = one(`diff --git a/x b/x
--- a/x
+++ b/x
@@ -1 +1 @@
-a
\\ No newline at end of file
+b
\\ No newline at end of file
`)
    expect(file.rows.map((r) => r.kind)).toEqual(["hunk", "deletion", "remark", "addition", "remark"])
    expect(file.rows[2].text).toBe("No newline at end of file")
    expect(file).toMatchObject({ additions: 1, deletions: 1 })
  })

  it("unquotes paths and drops the tab git adds after a space", () => {
    const files = parseDiff(`diff --git "a/docs/na\\303\\257ve \\"q\\".md" "b/docs/na\\303\\257ve \\"q\\".md"
--- "a/docs/na\\303\\257ve \\"q\\".md"
+++ "b/docs/na\\303\\257ve \\"q\\".md"
@@ -1 +1 @@
-a
+b
diff --git "a/t\\tb" "b/t\\tb"
old mode 100644
new mode 100755
diff --git a/my file.txt b/my file.txt
--- a/my file.txt\t
+++ b/my file.txt\t
@@ -1 +1 @@
-a
+b
diff --git a/x b/y.txt b/x b/y.txt
old mode 100644
new mode 100755
`)
    expect(files.map((f) => f.path)).toEqual(['docs/naïve "q".md', "t\tb", "my file.txt", "x b/y.txt"])
    expect(files.every((f) => f.oldPath === undefined)).toBe(true)
  })

  it("keeps a carriage return and a line separator in the text", () => {
    const file = one("diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -0,0 +1,2 @@\n+a\r\n+b\u2028c\n")
    expect(file.rows.slice(1).map((r) => r.text)).toEqual(["a\r", "b\u2028c"])
  })

  it("survives a hunk that is cut short, and text that is no diff", () => {
    const files = parseDiff(`diff --git a/x b/x
--- a/x
+++ b/x
@@ -1,9 +1,9 @@
-a
diff --git a/y b/y
old mode 100644
new mode 100755
`)
    expect(files.map((f) => f.path)).toEqual(["x", "y"])
    expect(files[0].rows).toHaveLength(2)
    expect(parseDiff("")).toEqual([])
    expect(parseDiff("Not Found\n")).toEqual([])
  })
})

describe("isGenerated", () => {
  const file = (path: string, first = "package x") => parseDiff(`diff --git a/${path} b/${path}
--- a/${path}
+++ b/${path}
@@ -1 +1,2 @@
 ${first}
+x
`)[0]
  it("goes by path and by the generator's header", () => {
    expect(isGenerated(file("web/app/pnpm-lock.yaml"))).toBe(true)
    expect(isGenerated(file("internal/ui/x_templ.go"))).toBe(true)
    expect(isGenerated(file("internal/ns/gen.go", "// Code generated by nsgen. DO NOT EDIT."))).toBe(true)
    expect(isGenerated(file("internal/generator/x.go"))).toBe(false)
  })
})
