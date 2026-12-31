package run

import (
	"cmp"
	"errors"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"path"
	"slices"
	"strconv"
	"strings"
)

var errNoGo = errors.New("it cannot be read as Go")

// codeLine is one line of a program without its comments. inText is whether it
// begins inside a text that goes over many lines.
type codeLine struct {
	text   string
	inText bool
}

// goLines returns the lines of a piece of Go without comments and empty lines.
// What a line break or a comment may split is joined: "tx." and "Exec(q)" on
// two lines come back as "tx.Exec(q)".
func goLines(src string) ([]codeLine, error) {
	if src == "" {
		return nil, nil
	}
	file := token.NewFileSet().AddFile("", -1, len(src))
	var sc scanner.Scanner
	sc.Init(file, []byte(src), nil, 0)
	var out []codeLine
	var b strings.Builder
	in := false
	flush := func(next bool) {
		if t := strings.TrimSpace(b.String()); t != "" {
			out = append(out, codeLine{t, in})
		}
		b.Reset()
		in = next
	}
	prev, end := token.ILLEGAL, 0
	for {
		pos, tok, lit := sc.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.SEMICOLON && lit != ";" {
			continue // the end of a line
		}
		off := file.Offset(pos)
		if tok == token.ILLEGAL || off < end {
			return nil, errNoGo
		}
		gap := src[end:off]
		broken := strings.Contains(gap, "\n")
		switch {
		case prev == token.PERIOD, tok == token.PERIOD, prev == token.IDENT && tok == token.LPAREN && !broken:
		case broken:
			flush(false)
		case gap != "":
			b.WriteByte(' ')
		}
		switch {
		case strings.HasPrefix(lit, "`"): // lit leaves out what the file has
			if n := strings.IndexByte(src[off+1:], '`'); n >= 0 {
				end = off + 1 + n + 1
			}
		case lit != "" && tok != token.SEMICOLON:
			end = off + len(lit)
		default:
			end = off + len(tok.String())
		}
		if end <= off || end > len(src) {
			return nil, errNoGo
		}
		for i, l := range strings.Split(src[off:end], "\n") {
			if i > 0 {
				flush(true)
			}
			b.WriteString(l)
		}
		prev = tok
	}
	flush(false)
	if sc.ErrorCount > 0 {
		return nil, errNoGo
	}
	return out, nil
}

// reach is one thing in a file that goes beyond its own process: what it does,
// and the code that does it.
type reach struct{ does, what string }

// What a file can do, as it follows "It" in a reason.
const (
	doesStart  = "starts a program"
	doesSocket = "opens a unix socket, or a connection of an unknown kind,"
	doesDocker = "reaches for Docker"
	doesLoad   = "loads code when it runs, or goes around the language's own limits,"
	doesEnv    = "reads or sets the environment"
	doesHost   = "names a host that was not there before"
	doesPath   = "names a place on the machine it runs on"
	doesImport = "imports a package that is not on the list of harmless ones"
	doesTell   = "changes a text that agents read"
)

// gravest is the order in which a reason names them.
var gravest = []string{doesStart, doesDocker, doesLoad, doesSocket, doesEnv, doesHost, doesPath, doesImport, doesTell}

// compare puts the gravest first, then the one with the first line.
func (r reach) compare(line int, o reach, oline int) int {
	return cmp.Or(cmp.Compare(slices.Index(gravest, r.does), slices.Index(gravest, o.does)), cmp.Compare(line, oline), cmp.Compare(r.what, o.what))
}

// goCode is what the rules know about a Go file.
type goCode struct {
	p     Policy
	src   string
	file  *token.File
	names map[string]string // the packages by the names they have in the file
	can   map[string]string // what those packages can do
	known map[string]ast.Expr
	test  bool
	told  bool // agents read its texts

	line   map[reach]int // where each is first
	count  map[reach]int
	decls  []string // the code of every declaration, and the declarations
	nodes  []ast.Decl
	consts string // the code of its constants
	tests  []string
	// asserts is how many checks its tests make.
	asserts int
	seen    map[ast.Expr]bool // looked at with the call around it
}

// readGo reads a whole Go file. It fails when the file does not parse.
func (p Policy) readGo(name, src string) (*goCode, error) {
	test := p.isTest(name)
	g := &goCode{p: p, src: src, names: map[string]string{}, can: map[string]string{}, known: map[string]ast.Expr{}, test: test, told: !test && matchAny(p.Told, name),
		line: map[reach]int{}, count: map[reach]int{}, seen: map[ast.Expr]bool{}}
	if src == "" {
		return g, nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, errNoGo
	}
	g.file = fset.File(f.FileStart)
	for _, im := range f.Imports {
		g.imports(im)
	}
	for _, c := range f.Comments {
		for _, l := range c.List {
			g.directive(l)
		}
	}
	// "go generate" looks at lines, whatever they stand in.
	for i, l := range strings.Split(src, "\n") {
		if strings.HasPrefix(l, "//go:generate") {
			g.at(doesStart, strings.TrimSpace(l), i+1)
		}
	}
	for _, d := range f.Decls {
		if d, ok := d.(*ast.GenDecl); ok && d.Tok == token.CONST {
			for _, s := range d.Specs {
				v := s.(*ast.ValueSpec)
				for i, n := range v.Names {
					if i < len(v.Values) {
						g.known[n.Name] = v.Values[i]
					}
				}
			}
		}
	}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil {
			if n := testName("func " + fn.Name.Name + "("); n != "" {
				g.tests = append(g.tests, n)
			}
		}
		code := g.source(d)
		if d, ok := d.(*ast.GenDecl); ok && d.Tok == token.CONST {
			g.consts += code + "\n"
		}
		g.decls = append(g.decls, code)
	}
	g.nodes = f.Decls
	return g, nil
}

// look goes through the declarations that are wanted.
func (g *goCode) look(wanted func(code string) bool) {
	for i, d := range g.nodes {
		if wanted(g.decls[i]) {
			ast.Inspect(d, g.visit)
		}
	}
}

// compareGo says what a Go file does beyond its own process that it did not do
// before the change, with the line it does it on.
//
// What stands in both versions means the same in both, unless a name got
// another package or a constant another value. So it is only looked at when
// something is found in the rest: then it matters what the file did before.
func compareGo(was, is *goCode) (reach, int) {
	same := map[string]bool{}
	moved := was.consts != is.consts
	for n, pkg := range was.names {
		now, ok := is.names[n]
		moved = moved || ok && now != pkg
	}
	if !moved {
		now := map[string]bool{}
		for _, d := range is.decls {
			now[d] = true
		}
		for _, d := range was.decls {
			same[d] = now[d]
		}
	}
	changed := func(code string) bool { return !same[code] }
	was.look(changed)
	is.look(changed)
	if _, line := goNew(was, is); line > 0 {
		rest := func(code string) bool { return same[code] }
		was.look(rest)
		is.look(rest)
	}
	r, line := goNew(was, is)
	// Whatever changes in a file that starts a program may change what it
	// starts: a constant, or a function beside the call.
	if !slices.Equal(was.decls, is.decls) {
		if use := is.firstUse(); use != nil {
			at := is.file.Line(use.Pos())
			u := reach{is.uses(use), is.source(use)}
			if line == 0 || u.compare(at, r, line) < 0 {
				return u, at
			}
		}
	}
	return r, line
}

// firstUse finds the first use of something that starts a program or loads
// code.
func (g *goCode) firstUse() *ast.SelectorExpr {
	var first *ast.SelectorExpr
	for _, d := range g.nodes {
		ast.Inspect(d, func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok && first == nil && g.uses(s) != "" {
				first = s
			}
			return first == nil
		})
	}
	return first
}

// source is the code of a node on one line, without comments.
func (g *goCode) source(n ast.Node) string {
	from, to := g.file.Offset(n.Pos()), min(g.file.Offset(n.End()), len(g.src))
	ls, err := goLines(g.src[from:to])
	if err != nil {
		return g.src[from:to]
	}
	var b strings.Builder
	for i, l := range ls {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(l.text)
	}
	return b.String()
}

func (g *goCode) add(does, what string, n ast.Node) { g.at(does, what, g.file.Line(n.Pos())) }

func (g *goCode) at(does, what string, line int) {
	r := reach{does, what}
	if g.count[r]++; g.line[r] == 0 {
		g.line[r] = line
	}
}

func (g *goCode) imports(im *ast.ImportSpec) {
	name, err := strconv.Unquote(im.Path.Value)
	if err != nil {
		name = im.Path.Value
	}
	as := path.Base(name)
	if im.Name != nil {
		as = im.Name.Name
	}
	g.names[as] = name
	if as == "." {
		g.add(doesLoad, "import . "+im.Path.Value, im) // its names look like the file's own
	}
	// The packages for system calls also hold the names of signals and errors,
	// so what counts there is how they are used.
	does := g.p.importDoes(name)
	g.can[name] = does
	if does != "" && !systemCalls(name) {
		g.add(does, "import "+im.Path.Value, im)
	}
}

func systemCalls(name string) bool {
	return name == "syscall" || strings.HasPrefix(name, "golang.org/x/sys/")
}

// importDoes says what a file can do with a package: nothing beyond its own
// process when it is empty.
func (p Policy) importDoes(name string) string {
	switch name {
	case "os/exec", "net/http/cgi", "go/build", "go/importer": // the last two run the go command
		return doesStart
	case "C", "unsafe", "plugin", "runtime/cgo":
		return doesLoad
	case "log/syslog":
		return doesSocket
	case "net/rpc", "net/rpc/jsonrpc", "net/smtp", "net/http/fcgi", "net/http/pprof", "expvar", "os/user":
		return doesImport
	}
	first, _, _ := strings.Cut(name, "/")
	switch {
	case systemCalls(name), matchAny(p.Starters, name):
		return doesStart
	case !strings.Contains(first, "."), matchAny(p.Harmless, name):
		return ""
	}
	return doesImport
}

func (g *goCode) directive(c *ast.Comment) {
	t := strings.TrimSpace(c.Text)
	switch {
	case strings.HasPrefix(t, "//export "):
		g.add(doesLoad, t, c)
		return
	case !strings.HasPrefix(t, "//go:"):
		return
	}
	word, args, _ := strings.Cut(strings.TrimPrefix(t, "//go:"), " ")
	switch word {
	case "noinline", "norace", "fix", "generate": // the last one is found by its line
	case "embed":
		for _, a := range strings.Fields(args) {
			switch strings.ToLower(path.Ext(strings.Trim(a, "\"`"))) {
			case ".sh", ".py", ".js", ".mjs", ".exe", ".bin", ".so", ".wasm", ".html":
				g.add(doesLoad, t, c)
			}
		}
	case "build":
		if !g.test {
			g.add(doesLoad, t, c) // it can bring code to life that nobody built before
		}
	default:
		g.add(doesLoad, t, c)
	}
}

func (g *goCode) visit(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.ImportSpec:
		return false
	case *ast.Field:
		if n.Tag != nil && g.told && strings.Contains(n.Tag.Value, "jsonschema") {
			g.add(doesTell, n.Tag.Value, n.Tag)
		}
		ast.Inspect(n.Type, g.visit)
		return false
	case *ast.KeyValueExpr:
		if k, ok := n.Key.(*ast.Ident); ok {
			switch k.Name {
			case "Dial", "DialContext", "DialTLS", "DialTLSContext", "NetDial", "NetDialContext":
				g.add(doesSocket, g.source(n), n)
			case "Short", "Long", "Example", "Description", "Instructions", "Deprecated":
				g.tell(n.Value)
			}
		}
	case *ast.CallExpr:
		g.call(n)
	case *ast.SelectorExpr:
		g.selector(n)
	case *ast.BinaryExpr:
		if n.Op == token.ADD {
			g.text(n)
			return false // text has looked at its parts
		}
	case *ast.BasicLit:
		if n.Kind == token.STRING {
			g.text(n)
		}
	}
	return true
}

// tell notes a text for agents.
func (g *goCode) tell(e ast.Expr) {
	if g.told {
		g.add(doesTell, g.source(e), e)
	}
}

// from returns the package that a selector takes something from.
func (g *goCode) from(s *ast.SelectorExpr) string {
	if x, ok := s.X.(*ast.Ident); ok {
		return g.names[x.Name]
	}
	return ""
}

// uses says whether a selector starts a program or loads code.
func (g *goCode) uses(s *ast.SelectorExpr) string {
	name := s.Sel.Name
	switch pkg := g.from(s); {
	case pkg == "":
	case pkg == "os":
		switch name {
		case "StartProcess", "FindProcess":
			return doesStart
		}
	case systemCalls(pkg):
		switch {
		case strings.HasPrefix(name, "SIG"), name == "Signal", name == "Errno", name == "Stat_t":
		case strings.HasPrefix(name, "E") && name == strings.ToUpper(name): // errors
		default:
			return doesStart
		}
	case pkg == "os/exec":
		switch name {
		case "Error", "ExitError", "ErrNotFound", "ErrDot", "ErrWaitDelay", "LookPath":
		default:
			return doesStart
		}
	case g.can[pkg] == doesStart, g.can[pkg] == doesLoad:
		return g.can[pkg]
	}
	return ""
}

func (g *goCode) selector(s *ast.SelectorExpr) {
	if does := g.uses(s); does != "" {
		g.add(does, g.source(s), s)
		return
	}
	name := s.Sel.Name
	switch g.from(s) {
	case "os":
		switch name {
		case "Environ", "Clearenv", "Getenv", "LookupEnv", "ExpandEnv", "Setenv", "Unsetenv":
			if !g.seen[s] {
				g.add(doesEnv, g.source(s), s)
			}
		case "NewFile":
			g.add(doesSocket, g.source(s), s)
		case "UserHomeDir", "UserConfigDir", "UserCacheDir":
			g.add(doesPath, g.source(s), s)
		}
	case "net":
		if strings.Contains(name, "Unix") || strings.HasPrefix(name, "File") {
			g.add(doesSocket, g.source(s), s)
		}
	case "reflect":
		switch name {
		case "NewAt", "MakeFunc", "StringHeader", "SliceHeader":
			g.add(doesLoad, g.source(s), s)
		}
	case "":
		switch name {
		case "MethodByName", "UnsafeAddr", "UnsafePointer":
			g.add(doesLoad, g.source(s), s)
		}
	}
}

func (g *goCode) call(c *ast.CallExpr) {
	if name := called(c.Fun); name != "" && reAssert.MatchString(name+"(") {
		g.asserts++
	}
	s, ok := c.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	arg := func(i int) (string, bool) {
		if i >= len(c.Args) {
			return "", false
		}
		return g.constant(c.Args[i], 0)
	}
	pkg := g.from(s)
	switch s.Sel.Name {
	case "Getenv", "LookupEnv":
		if name, ok := arg(0); ok {
			g.seen[s] = true
			g.add(doesEnv, s.Sel.Name+" "+name, c)
		} else if pkg != "os" && len(c.Args) > 0 {
			g.add(doesEnv, g.source(c), c)
		}
	case "Setenv", "Unsetenv":
		if _, ok := arg(0); ok {
			g.seen[s] = true // text looks at the name
		} else if pkg != "os" && len(c.Args) > 0 {
			g.add(doesEnv, g.source(c), c)
		}
	case "Dial", "DialTimeout", "DialContext", "Listen", "ListenPacket":
		if pkg != "" && pkg != "net" && pkg != "crypto/tls" {
			break
		}
		kind, ok := arg(0)
		if !ok {
			kind, ok = arg(1) // after a context
		}
		if !ok || !strings.HasPrefix(kind, "tcp") && !strings.HasPrefix(kind, "udp") {
			g.add(doesSocket, g.source(c), c)
		}
	}
	// The last argument of a flag's declaration says what it is for.
	if x, ok := s.X.(*ast.CallExpr); ok && g.told && len(c.Args) > 2 {
		if f, ok := x.Fun.(*ast.SelectorExpr); ok && (f.Sel.Name == "Flags" || f.Sel.Name == "PersistentFlags") {
			g.tell(c.Args[len(c.Args)-1])
		}
	}
}

// called is the name of a function that is written as one: "t.Fatal".
func called(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		if x := called(e.X); x != "" {
			return x + "." + e.Sel.Name
		}
	}
	return ""
}

// constant is the value of a text that is known without running the program.
func (g *goCode) constant(e ast.Expr, depth int) (string, bool) {
	if depth > 50 {
		return "", false
	}
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		return s, err == nil
	case *ast.ParenExpr:
		return g.constant(e.X, depth+1)
	case *ast.Ident:
		if v, ok := g.known[e.Name]; ok {
			return g.constant(v, depth+1)
		}
	case *ast.CallExpr:
		if f, ok := e.Fun.(*ast.Ident); ok && f.Name == "string" && len(e.Args) == 1 {
			return g.constant(e.Args[0], depth+1)
		}
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		if a, ok := g.constant(e.X, depth+1); ok {
			b, ok := g.constant(e.Y, depth+1)
			return a + b, ok
		}
	}
	return "", false
}

// text looks at a text that may be put together. Known parts that follow each
// other count as one, and a part that is only known when the program runs is
// looked at as code.
func (g *goCode) text(e ast.Expr) {
	var parts []ast.Expr
	var split func(ast.Expr)
	split = func(e ast.Expr) {
		if b, ok := e.(*ast.BinaryExpr); ok && b.Op == token.ADD {
			split(b.X)
			split(b.Y)
			return
		}
		parts = append(parts, e)
	}
	split(e)
	var known strings.Builder
	look := func() {
		for _, r := range textReach(known.String()) {
			g.add(r.does, r.what, e)
		}
		known.Reset()
	}
	for _, x := range parts {
		if s, ok := g.constant(x, 0); ok {
			known.WriteString(s)
			continue
		}
		look()
		ast.Inspect(x, g.visit)
	}
	look()
}

// goNew returns the gravest thing that one version does and the other did not.
func goNew(was, is *goCode) (reach, int) {
	var first reach
	at := 0
	found := func(r reach) {
		if n := is.line[r]; at == 0 || r.compare(n, first, at) < 0 {
			first, at = r, n
		}
	}
	for r, n := range is.count {
		if n > was.count[r] && (was.count[r] == 0 || !again(r)) {
			found(r)
		}
	}
	return first, at
}

// again is whether a file that does a thing once may do it more often.
func again(r reach) bool {
	return r.does == doesHost || r.does == doesPath || r.does == doesEnv && !strings.Contains(r.what, "(")
}
