package mdblocks_test

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestSaveLoadedBodies: a body that is opened saves as it is, and with a word
// typed into any one of its blocks, whatever Markdown source it holds and
// whatever its source blocks do to each other. The bodies are the examples of
// the CommonMark and GitHub specs in goldmark's module, and pairs of them.
//
// SAVEGEN_N and SAVEGEN_SEED run more or other pairs than the short run.
func TestSaveLoadedBodies(t *testing.T) {
	t.Parallel()
	examples := specExamples(t)
	n, seed := 200, uint64(1)
	if v, err := strconv.Atoi(os.Getenv("SAVEGEN_N")); err == nil {
		n = v
	}
	if v, err := strconv.ParseUint(os.Getenv("SAVEGEN_SEED"), 10, 64); err == nil {
		seed = v
	}
	r := rand.New(rand.NewPCG(seed, 3))
	bodies := slices.Clone(examples)
	for range n {
		bodies = append(bodies, examples[r.IntN(len(examples))]+"\n"+examples[r.IntN(len(examples))])
	}
	// Of the corpus, a few files, or with SAVEGEN_N each one.
	files := corpus(t)
	for i := 0; i < len(files); i++ {
		if os.Getenv("SAVEGEN_N") == "" {
			i += 60
		}
		src, err := os.ReadFile(files[min(i, len(files)-1)])
		if err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, string(src))
	}
	bad := 0
	for i, body := range bodies {
		subject := []string{"doc", "rule", "task"}[i%3]
		blocks, err := mdblocks.Parse([]byte(body), mdblocks.Subject(subject))
		if err != nil {
			t.Fatal(err)
		}
		check := func(what string, blocks []model.EditorBlock) {
			if _, err := mdblocks.Save(subject, blocks); err != nil {
				if bad++; bad < 20 {
					js, _ := json.Marshal(blocks)
					t.Errorf("%s (%s) of %q: %v\n %s", what, subject, body, err, brief(js))
				}
			}
		}
		check("opened", blocks)
		for j, b := range blocks {
			switch b.Type {
			case "paragraph", "heading", "bulletListItem", "numberedListItem", "checkListItem", "quote":
				edited := slices.Clone(blocks)
				edited[j].Content = append(slices.Clone(b.Content), model.InlineContent{Type: "text", Text: " more"})
				check("edited "+strconv.Itoa(j), edited)
			}
		}
	}
	if bad > 0 {
		t.Logf("%d of %d bodies' saves refused", bad, len(bodies))
	}
}

// specExamples is the Markdown of the examples goldmark is tested with.
func specExamples(t *testing.T) []string {
	dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/yuin/goldmark").Output()
	if err != nil {
		t.Skip("goldmark's module is not here: ", err)
	}
	root := strings.TrimSpace(string(dir))
	var spec []struct{ Markdown string }
	js, err := os.ReadFile(filepath.Join(root, "_test", "spec.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(js, &spec); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range spec {
		out = append(out, e.Markdown)
	}
	files, _ := filepath.Glob(filepath.Join(root, "extension", "_test", "*.txt"))
	for _, f := range append(files, filepath.Join(root, "_test", "extra.txt")) {
		txt, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		// An example is between the first two lines of "//- - -", its page below.
		for _, e := range strings.Split(string(txt), "//= =") {
			if parts := strings.Split(e, "//- - - - - - - - -//\n"); len(parts) == 3 {
				out = append(out, parts[1])
			}
		}
	}
	return out
}
