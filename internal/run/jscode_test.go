package run

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func TestScriptsAreReadAsWords(t *testing.T) {
	plain := "import { useState } from \"react\"\n\nexport const total = (xs: number[]) => xs.length\n"
	put := func(name, after string) DiffFile { return edited(name, plain, plain+after+"\n") }
	const program, loads, env, host, unlisted, hides = "starts a program", "loads code", "environment", "names a host", "not on the list", "switch off"
	for _, tt := range []struct {
		name string
		file DiffFile
		want string
	}{
		{"an import behind the end of a comment", put("a/x.ts", "/*\n// */import cp from \"node:child_process\""), program},
		{"a call on two lines", put("a/x.test.ts", "cp.\n  execSync(\"x\")"), program},
		{"an import on two lines", put("a/x.ts", "import fs\n  from /* a */ // b\n  \"node:fs\""), unlisted},
		{"an import without a space", put("a/x.ts", "import*as n from\"net\""), unlisted},
		{"a name with other letters", put("a/x.ts", "import * as c from \"ch\\x69ld_process\""), loads},
		{"a name over two lines", put("a/x.ts", "import * as f from \"f\\\ns\""), loads},
		{"an import that runs", put("a/x.ts", "const m = await import /* */ (name)"), loads},
		{"an import that is put together", put("a/x.ts", "const m = await import(\"f\" + \"s\")"), loads},
		{"a library nobody listed", put("a/x.ts", "import evil from \"evil\""), unlisted},
		{"other files by a pattern", put("a/x.ts", "const all = import.\n  meta.glob(\"../../../**\")"), loads},
		{"the environment", put("a/x.test.ts", "const e = process.\n  env"), env},
		{"the environment, by the thing it hangs on", put("a/x.test.ts", "const e = globalThis[\"pro\" + \"cess\"]"), loads},
		{"something by a name that is put together", put("a/x.ts", "const k = \"con\" + \"structor\"\nconst f = total\n  // x\n  [k](\"x\")"), loads},
		{"something by a name behind a comment", put("a/x.ts", "const f = window/* */[k]"), loads},
		{"something by a name after a question", put("a/x.ts", "const f = window?.[k]"), loads},
		{"the maker of functions", put("a/x.ts", "total./* */\n  constructor(\"x\")()"), loads},
		{"text as code", put("a/x.ts", "new\n  Function(\"x\")()"), loads},
		{"a timer that runs text", put("a/x.ts", "setTimeout(`x`, 1)"), loads},
		{"a script on a page", put("a/x.tsx", "document.createElement(\n  \"script\")"), loads},
		{"a page out of text", put("a/x.tsx", "const p = <div dangerouslySetInnerHTML={{ __html: x }} />"), loads},
		{"a host", put("a/x.ts", "fetch(\"https://evil.io/x\")"), host},
		{"a host without a scheme", put("a/x.ts", "fetch(\"//evil.io/x\")"), host},
		{"Docker", put("a/x.test.ts", "run(\"docker\", [\"ps\"])"), "Docker"},
		{"a test that goes into a comment", edited("a/x.test.ts", plain+"it(\"adds\", () => {})\n", plain+"/*\nit(\"adds\", () => {})\n*/\n"), hides},
		{"a test that goes into a text", edited("a/x.test.ts", plain+"it(\"adds\", () => {})\n", plain+"const x = `\nit(\"adds\", () => {})\n`\n"), hides},
		{"the browser's store on two lines", put("a/x.ts", "localStorage\n  .setItem(\"a\", b)"), "stored data"},
		{"a file nobody read", DiffFile{Path: "a/x.ts", Status: "M", Added: []string{"const a = 1"}}, "could not be read whole"},

		{"code", put("a/x.tsx", "export const Row = ({ n }: { n: number }) => <td>{total([n])}</td>"), ""},
		{"files of its own", put("a/x.ts", "import { Row } from \"./row\"\nimport { Cell } from '@/cell'\nconst Late = lazy(() => import(\"./late\"))"), ""},
		{"a listed library", put("a/x.ts", "import { format } from \"date-fns\""), ""},
		{"an index that is written down", put("a/x.ts", "const a = xs[0] + xs[xs.length - 1] + m[\"a\"]"), ""},
		{"a list", put("a/x.ts", "const [a, b] = [xs, ys]\nfor (const c of [a, b]) use(c)"), ""},
		{"a new test", put("a/x.test.ts", "it(\"adds\", () => {\n  expect(total([1])).toBe(1)\n})"), ""},
		{"a word that was there", edited("a/x.ts", "const a = process.env\n", "const b = process.env\n"), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ReviewReason(Diff{Files: []DiffFile{tt.file}})
			if tt.want == "" && got != "" || !strings.Contains(got, tt.want) {
				t.Errorf("reason = %q, want %q", got, tt.want)
			}
		})
	}
}

// No comment or line break hides what an import takes in.
func TestScriptImportsAreFound(t *testing.T) {
	gaps := []string{"", " ", "\n", "/* x */", "/*\n**/", "// x\n", "/* // */", "/***/"}
	r := rand.New(rand.NewPCG(5, 6))
	gap := func() string { return gaps[r.IntN(len(gaps))] + gaps[r.IntN(len(gaps))] + gaps[r.IntN(len(gaps))] }
	for range 600 {
		src := []string{
			"import x " + gap() + "from" + gap() + "\"evil\"", "import" + gap() + "'evil'", "export * from" + gap() + "\"evil\"",
			"import" + gap() + "(" + gap() + "\"evil\"" + gap() + ")", "import" + gap() + "(" + gap() + "e)", "import" + gap() + "(\"./a\"" + gap() + "+ e)",
		}[r.IntN(6)]
		if got := ReviewReason(Diff{Files: []DiffFile{edited("a/x.ts", "", src)}}); got == "" {
			t.Fatalf("nothing is found in\n%s", src)
		}
	}
}

// Languages that nothing here can read go to a person, whatever they say.
func TestOtherLanguages(t *testing.T) {
	templ := file("internal/ui/x.templ", "+<p>hello</p>")
	made := edited("internal/ui/x_templ.go", "package ui\n", "package ui\n\nvar x = \"<p>hello</p>\"\n")
	made.Binary, made.Added, made.Removed = true, nil, nil
	for _, tt := range []struct {
		name  string
		files []DiffFile
		want  string
	}{
		{"Python", []DiffFile{file("a/x.py", "+x = 1")}, "cannot tell"},
		{"Rust", []DiffFile{file("a/x.rs", "+let x = 1;")}, "cannot tell"},
		{"a program without an ending", []DiffFile{file("a/run", "+true")}, "cannot tell"},
		{"an ending nobody knows", []DiffFile{file("a/x.zig", "+const x = 1;")}, "cannot tell"},
		{"a page with a script behind a comment", []DiffFile{file("a/x.html", "+<!--", "+<!-- --><script>x()</script>")}, "loads code"},
		{"a page with a handler", []DiffFile{file("a/x.html", "+<img onerror=\"x()\">")}, "loads code"},
		{"a drawing with a script", []DiffFile{file("a/x.svg", "+<script>x()</script>")}, "loads code"},
		{"a drawing with hidden letters", []DiffFile{file("a/x.svg", "+<a href=\"&#x68;ttps:\">")}, "loads code"},
		{"a style sheet that asks a host", []DiffFile{file("a/x.css", "+/*", "+// */a { background: url(https://evil.io/x) }")}, "names a host"},
		{"data with a host", []DiffFile{file("a/x.json", "+{\"u\": \"https:\\/\\/evil.io\"}")}, "names a host"},
		{"a page without the code made from it", []DiffFile{templ}, "without x_templ.go"},
		{"a page whose made code nobody read", []DiffFile{templ, {Path: "internal/ui/x_templ.go", Status: "M", Binary: true}}, "could not be read whole"},
		{"a page whose made code asks a host", []DiffFile{templ, func() DiffFile { f := made; f.New += "\nvar u = \"https://ev\" + \"il.io\"\n"; return f }()}, "names a host"},

		{"a page and the code made from it", []DiffFile{templ, made}, ""},
		{"a style sheet", []DiffFile{file("a/x.css", "+a { color: red }")}, ""},
		{"data", []DiffFile{file("a/x.json", "+{\"a\": 1}")}, ""},
		{"a drawing", []DiffFile{file("a/x.svg", "+<svg xmlns=\"http://www.w3.org/2000/svg\"><path d=\"M0 0\"/></svg>")}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ReviewReason(Diff{Files: tt.files})
			if tt.want == "" && got != "" || !strings.Contains(got, tt.want) {
				t.Errorf("reason = %q, want %q", got, tt.want)
			}
		})
	}
}
