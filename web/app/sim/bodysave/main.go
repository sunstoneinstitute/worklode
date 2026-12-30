// Command bodysave is the server half of the body editor's simulator
// (web/app/sim). It loads and saves a body as lode-server does, without a
// database: GET ?as=blocks is mdblocks.Parse, and a blocks write is
// blocksMarkdown (internal/api) followed by the store's normalisation. It is a
// test tool: run by the simulator's scripts and never shipped.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// maxBody is internal/api's maxAPIBody.
const maxBody = 1 << 20

type body struct {
	MD      string              `json:"md,omitempty"`
	Subject string              `json:"subject,omitempty"`
	Blocks  []model.EditorBlock `json:"blocks"`
}

func main() {
	addr := flag.String("addr", "127.0.0.1:0", "address to listen on")
	static := flag.String("static", "", "directory of the built page")
	docs := flag.String("docs", "", "comma-separated directories of Markdown bodies")
	flag.Parse()

	names, err := bodies(*docs)
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /docs", func(w http.ResponseWriter, _ *http.Request) { reply(w, http.StatusOK, names) })
	mux.HandleFunc("GET /md", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("name")
		if i := sort.SearchStrings(names, name); i == len(names) || names[i] != name {
			http.NotFound(w, r)
			return
		}
		md, err := os.ReadFile(name) //nolint:gosec // one of the names listed at start
		if err != nil {
			fail(w, http.StatusInternalServerError, err)
			return
		}
		reply(w, http.StatusOK, body{MD: string(md), Subject: subject(name)})
	})
	mux.HandleFunc("POST /load", func(w http.ResponseWriter, r *http.Request) {
		var in body
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			fail(w, http.StatusBadRequest, err)
			return
		}
		blocks, err := mdblocks.Parse([]byte(in.MD), mdblocks.Subject(in.Subject))
		if err != nil {
			fail(w, http.StatusInternalServerError, err)
			return
		}
		reply(w, http.StatusOK, body{Blocks: blocks})
	})
	mux.HandleFunc("POST /save", func(w http.ResponseWriter, r *http.Request) {
		var in body
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&in); err != nil {
			fail(w, http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err))
			return
		}
		md, err := save(in.Blocks, in.Subject)
		if err != nil {
			fail(w, http.StatusUnprocessableEntity, err)
			return
		}
		blocks, err := mdblocks.Parse(md, mdblocks.Subject(in.Subject))
		if err != nil {
			fail(w, http.StatusInternalServerError, err)
			return
		}
		reply(w, http.StatusOK, body{MD: string(md), Blocks: blocks})
	})
	if *static != "" {
		mux.Handle("GET /", http.FileServer(http.Dir(*static)))
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("http://%s\n", ln.Addr()) // the script reads the port from this line
	log.Fatal(http.Serve(ln, mux))       //nolint:gosec // local, for the length of a run
}

// checkBlocks is what internal/api's blocksMarkdown checks before it writes.
func checkBlocks(blocks []model.EditorBlock) error {
	for _, b := range blocks {
		if err := b.Validate(); err != nil {
			return err
		}
	}
	return nil
}

var errTooLarge = errors.New("the blocks' Markdown is too large")

// bodies lists the Markdown files of dirs, sorted.
func bodies(dirs string) ([]string, error) {
	names := []string{}
	for _, dir := range strings.Split(dirs, ",") {
		if dir == "" {
			continue
		}
		found, err := filepath.Glob(filepath.Join(dir, "*.md"))
		if err != nil {
			return nil, err
		}
		names = append(names, found...)
	}
	sort.Strings(names)
	return names, nil
}

// subject is the kind of body a file named after a ref holds: WL-7 is a task,
// WL-SPEC-7 a document, and anything else a rule.
func subject(name string) string {
	parts := strings.Split(strings.TrimSuffix(filepath.Base(name), ".md"), "-")
	switch {
	case len(parts) == 2:
		return "task"
	case len(parts) == 3 && (parts[1] == "SPEC" || parts[1] == "PLAN"):
		return "doc"
	}
	return "rule"
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, err error) {
	reply(w, code, model.ErrorResponse{Error: err.Error()})
}
