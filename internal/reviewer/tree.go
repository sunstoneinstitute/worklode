package reviewer

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
)

// The file tools an API model gets. They see one directory through os.Root, so
// neither ".." nor a symbolic link in the change leads out of it, and they only
// read.

const (
	maxToolBytes  = 60_000    // of one tool answer
	maxReadLines  = 2000      // of one read
	maxLineBytes  = 1000      // of one line shown
	maxMatches    = 200       // of one search or list
	maxSearchSize = 2_000_000 // of a file that is searched
)

// tool is a function the model can call.
type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

var treeTools = []tool{
	{"read_file", "Read a text file, with line numbers. Long lines are cut; read one line alone, with limit 1, to see it whole.", json.RawMessage(`{"type":"object","properties":{` +
		`"path":{"type":"string","description":"from the repository root"},` +
		`"offset":{"type":"integer","description":"first line, from 1"},` +
		`"limit":{"type":"integer","description":"how many lines, at most 2000"}},"required":["path"]}`)},
	{"search", "Search file contents with a regular expression (RE2). Answers path:line:text.", json.RawMessage(`{"type":"object","properties":{` +
		`"pattern":{"type":"string"},` +
		`"path":{"type":"string","description":"file or directory to search, default everything"},` +
		`"glob":{"type":"string","description":"only files that match, such as *.go or web/**/*.tsx"},` +
		`"context":{"type":"integer","description":"lines to show around each match, at most 10"}},"required":["pattern"]}`)},
	{"list_files", "List the files that match a glob, such as internal/**/*_test.go.", json.RawMessage(`{"type":"object","properties":{` +
		`"glob":{"type":"string"}},"required":["glob"]}`)},
}

// callTreeTool runs one file tool. A mistake of the model's comes back as text it
// can act on.
func callTreeTool(root *os.Root, name string, args []byte) string {
	var in struct {
		Path, Pattern, Glob    string
		Offset, Limit, Context int
	}
	if err := json.Unmarshal(args, &in); err != nil {
		return "error: the arguments are not valid JSON: " + err.Error()
	}
	var out string
	var err error
	switch name {
	case "read_file":
		out, err = readLines(root, in.Path, in.Offset, in.Limit)
	case "search":
		out, err = searchTree(root, in.Pattern, in.Path, in.Glob, min(max(in.Context, 0), 10))
	case "list_files":
		out, err = listTree(root, in.Glob)
	default:
		err = fmt.Errorf("there is no tool %q", name)
	}
	if err != nil {
		return "error: " + err.Error()
	}
	return clip(out, maxToolBytes, "[cut here: ask for less at a time]")
}

func cleanPath(p string) string {
	return strings.TrimPrefix(path.Clean("/"+strings.TrimPrefix(p, "./")), "/")
}

func shownLine(s string, most int) string {
	s = strings.TrimRight(s, "\r\n")
	if len(s) > most {
		s = strings.ToValidUTF8(s[:most], "") + " [line cut]"
	}
	return s
}

func readLines(root *os.Root, name string, offset, limit int) (string, error) {
	f, err := root.Open(cleanPath(name))
	if err != nil {
		return "", err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return "", err
	} else if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a file", name)
	}
	offset = max(offset, 1)
	if limit <= 0 || limit > maxReadLines {
		limit = maxReadLines
	}
	most := maxLineBytes
	if limit == 1 {
		most = maxToolBytes - 100 // room for the number and the note
	}
	var b strings.Builder
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, err := r.ReadString('\n')
		if line == "" && err != nil {
			if !errors.Is(err, io.EOF) {
				return "", err
			}
			if b.Len() == 0 {
				return fmt.Sprintf("[%s has %d lines]", name, n-1), nil
			}
			return b.String(), nil
		}
		if n < offset {
			continue
		}
		if n >= offset+limit || b.Len() > maxToolBytes {
			fmt.Fprintf(&b, "[more from line %d]\n", n)
			return b.String(), nil
		}
		fmt.Fprintf(&b, "%d\t%s\n", n, shownLine(line, most))
	}
}

// globRE turns a glob into a regular expression over slash-separated paths. A glob
// without a slash matches the file name alone.
func globRE(glob string) (*regexp.Regexp, error) {
	glob = strings.TrimPrefix(strings.TrimPrefix(glob, "./"), "/")
	var b strings.Builder
	b.WriteString("^")
	if !strings.Contains(glob, "/") {
		b.WriteString("(?:.*/)?")
	}
	depth := 0
	for i := 0; i < len(glob); i++ {
		switch c := glob[i]; {
		case strings.HasPrefix(glob[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(glob[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '{':
			b.WriteString("(?:")
			depth++
		case c == '}' && depth > 0:
			b.WriteString(")")
			depth--
		case c == ',' && depth > 0:
			b.WriteString("|")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, fmt.Errorf("the glob %q does not work: %w", glob, err)
	}
	return re, nil
}

// errEnough stops a walk that has filled its answer.
var errEnough = errors.New("enough")

func walkTree(root *os.Root, dir, glob string, visit func(name string) error) error {
	match := func(string) bool { return true }
	if glob != "" {
		re, err := globRE(glob)
		if err != nil {
			return err
		}
		match = re.MatchString
	}
	dir = cleanPath(dir)
	if dir == "" {
		dir = "."
	}
	err := fs.WalkDir(root.FS(), dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			if name == dir {
				return err
			}
			return nil // one unreadable entry hides nothing else
		}
		if !d.Type().IsRegular() || !match(name) {
			return nil
		}
		return visit(name)
	})
	if errors.Is(err, errEnough) {
		return nil
	}
	return err
}

func listTree(root *os.Root, glob string) (string, error) {
	var b strings.Builder
	n := 0
	err := walkTree(root, "", glob, func(name string) error {
		if n++; n > maxMatches {
			fmt.Fprintf(&b, "[more than %d files: narrow the glob]\n", maxMatches)
			return errEnough
		}
		b.WriteString(name + "\n")
		return nil
	})
	if err == nil && n == 0 {
		return "[no files match]", nil
	}
	return b.String(), err
}

func searchTree(root *os.Root, pattern, dir, glob string, around int) (string, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", fmt.Errorf("the pattern does not work: %w", err)
	}
	// The same pattern over a whole file, to pass over most files quickly.
	quick, err := regexp.Compile("(?m:" + pattern + ")")
	if err != nil {
		return "", fmt.Errorf("the pattern does not work: %w", err)
	}
	var b strings.Builder
	n := 0
	err = walkTree(root, dir, glob, func(name string) error {
		st, err := root.Stat(name)
		if err != nil || st.Size() > maxSearchSize {
			return nil
		}
		text, err := root.ReadFile(name)
		if err != nil || bytes.IndexByte(text[:min(len(text), 8000)], 0) >= 0 || !quick.Match(text) {
			return nil
		}
		lines := strings.Split(string(text), "\n")
		shown := 0 // lines of this file already written
		for i, line := range lines {
			if !re.MatchString(line) {
				continue
			}
			if n++; n > maxMatches || b.Len() > maxToolBytes {
				b.WriteString("[more matches: narrow the search]\n")
				return errEnough
			}
			from := max(shown, i-around)
			if around > 0 && from > shown && shown > 0 {
				b.WriteString("--\n")
			}
			shown = min(len(lines), max(shown, i+around+1))
			for j := from; j < shown; j++ {
				fmt.Fprintf(&b, "%s:%d:%s\n", name, j+1, shownLine(lines[j], maxLineBytes))
			}
		}
		return nil
	})
	if err == nil && n == 0 {
		return "[no matches]", nil
	}
	return b.String(), err
}
