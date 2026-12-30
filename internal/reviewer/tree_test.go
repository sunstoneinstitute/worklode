package reviewer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTreeTools: the tools read the tree, and nothing outside it, whatever path
// or symbolic link they are given.
func TestTreeTools(t *testing.T) {
	outside := t.TempDir()
	dir := filepath.Join(outside, "tree")
	for name, text := range map[string]string{
		"secret":              "TOKEN=hunter2\n",
		"tree/a.go":           "package a\n\nfunc F() {}\n",
		"tree/web/src/b.tsx":  "one\ntwo needle\nthree\nfour needle\n",
		"tree/web/c.ts":       "needle\n",
		"tree/bin":            "needle\x00",
		"tree/wide.js":        strings.Repeat("y", maxToolBytes+5000) + "\n",
		"tree/long.txt":       strings.Repeat("x", 5000) + "\n",
		"tree/big/many.txt":   strings.Repeat("hit\n", 500),
		"tree/dir/.hidden.go": "needle\n",
	} {
		p := filepath.Join(outside, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{"out": "../secret", "abs": filepath.Join(outside, "secret"), "up": "..", "in": "a.go"} {
		if err := os.Symlink(to, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, tc := range []struct {
		name, tool, args, want string
	}{
		{"read", "read_file", `{"path":"a.go"}`, "1\tpackage a\n2\t\n3\tfunc F() {}\n"},
		{"read from the root", "read_file", `{"path":"/a.go","offset":3}`, "3\tfunc F() {}\n"},
		{"read a part", "read_file", `{"path":"./web/src/b.tsx","offset":2,"limit":1}`, "2\ttwo needle\n[more from line 3]\n"},
		{"read past the end", "read_file", `{"path":"a.go","offset":9}`, "[a.go has 3 lines]"},
		{"read through a link inside", "read_file", `{"path":"in","limit":1}`, "1\tpackage a\n[more from line 2]\n"},
		{"search", "search", `{"pattern":"needle$","glob":"*.tsx"}`, "web/src/b.tsx:2:two needle\nweb/src/b.tsx:4:four needle\n"},
		{"search around", "search", `{"pattern":"needle","path":"web/src","context":1}`,
			"web/src/b.tsx:1:one\nweb/src/b.tsx:2:two needle\nweb/src/b.tsx:3:three\nweb/src/b.tsx:4:four needle\nweb/src/b.tsx:5:\n"},
		{"search skips binaries", "search", `{"pattern":"needle","glob":"bin"}`, "[no matches]"},
		{"search does not follow links", "search", `{"pattern":"hunter2"}`, "[no matches]"},
		{"list", "list_files", `{"glob":"web/**/*.{ts,tsx}"}`, "web/c.ts\nweb/src/b.tsx\n"},
		{"list by name", "list_files", `{"glob":"*.go"}`, "a.go\ndir/.hidden.go\n"},
		{"list nothing", "list_files", `{"glob":"*.rs"}`, "[no files match]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := callTreeTool(root, tc.tool, []byte(tc.args)); got != tc.want {
				t.Errorf("got %q\nwant %q", got, tc.want)
			}
		})
	}
	for _, args := range []string{`{"path":"../secret"}`, `{"path":"out"}`, `{"path":"abs"}`, `{"path":"up/secret"}`, `{"path":"/etc/passwd"}`, `{"path":"web"}`, `{`} {
		if got := callTreeTool(root, "read_file", []byte(args)); !strings.HasPrefix(got, "error: ") || strings.Contains(got, "hunter2") {
			t.Errorf("read_file %s = %q, want a refusal", args, got)
		}
	}
	for _, bad := range [][2]string{{"search", `{"pattern":"("}`}, {"search", `{"pattern":"x","path":"nowhere"}`}, {"run", `{}`}} {
		if got := callTreeTool(root, bad[0], []byte(bad[1])); !strings.HasPrefix(got, "error: ") {
			t.Errorf("%s %s = %q, want an error", bad[0], bad[1], got)
		}
	}
	if got := callTreeTool(root, "read_file", []byte(`{"path":"long.txt"}`)); len(got) > maxLineBytes+50 || !strings.Contains(got, "[line cut]") {
		t.Errorf("a long line came back whole: %d bytes", len(got))
	}
	if got := callTreeTool(root, "read_file", []byte(`{"path":"long.txt","limit":1}`)); !strings.Contains(got, strings.Repeat("x", 5000)) {
		t.Errorf("a long line read alone is cut to %d bytes", len(got))
	}
	if got := callTreeTool(root, "read_file", []byte(`{"path":"wide.js","limit":1}`)); !strings.Contains(got, strings.Repeat("y", maxToolBytes-100)) || !strings.Contains(got, "[line cut]") {
		t.Errorf("a line longer than one answer shows %d bytes", len(got))
	}
	if got := callTreeTool(root, "search", []byte(`{"pattern":"hit"}`)); strings.Count(got, "many.txt") != maxMatches || !strings.Contains(got, "[more matches") {
		t.Errorf("a search with 500 matches gave %d", strings.Count(got, "many.txt"))
	}
}
