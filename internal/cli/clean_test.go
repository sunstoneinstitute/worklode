package cli

import (
	"bytes"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/term"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestClean(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"a clipboard write", "a\x1b]52;c;ZXZpbA==\x07b", "a]52;c;ZXZpbA==b"},
		{"hidden text", "a\x1b[8mb", "a[8mb"},
		{"a control character of two bytes", "a\u009b8mb\u009d52", "a8mb52"},
		{"a byte that is no character", "a\x9bb", "a\ufffdb"},
		{"delete and backspace", "ab\b\x7f", "ab"},
		{"text turned around", "a\u202eb\u2066c\u200fd", "abcd"},
		{"text that shows nowhere", "a\U000e0041\u200b\ufeffb", "ab"},
		{"a line that overwrites itself", "10%\r20%", "10% 20%"},
		{"other ends of a line", "a\u2028b\u0085c\vd", "a b c d"},
		{"line breaks and tabs stay", "a\n\tb\r\nc\n", "a\n\tb\nc\n"},
		{"scripts and emoji stay", "blåbær 日本 👩\u200d💻 ❤\ufe0f می\u200cخواهم\u00a0x", "blåbær 日本 👩\u200d💻 ❤\ufe0f می\u200cخواهم\u00a0x"},
	} {
		if got := Clean(tc.in); got != tc.want {
			t.Errorf("%s: Clean(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

// TestPrintableAcrossWrites: a character may arrive in two writes.
func TestPrintableAcrossWrites(t *testing.T) {
	const in = "é\r\n日\u009b8m👩\u200d💻\x1b[8m\r."
	for size := 1; size < len(in); size++ {
		var out bytes.Buffer
		w := Printable(&out)
		for rest := []byte(in); len(rest) > 0; {
			n := min(size, len(rest))
			if got, err := w.Write(rest[:n]); got != n || err != nil {
				t.Fatalf("Write = %d, %v, want %d", got, err, n)
			}
			rest = rest[n:]
		}
		if want := Clean(in); out.String() != want {
			t.Fatalf("in writes of %d: %q, want %q", size, out.String(), want)
		}
	}
}

// screen is a buffer that the renderers take for a terminal.
type screen struct {
	bytes.Buffer
	fd uintptr
}

func (s *screen) Fd() uintptr { return s.fd }

func newScreen(t *testing.T) *screen {
	t.Helper()
	f, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no terminal to test with: %v", err)
	}
	t.Cleanup(func() { f.Close() })
	if !term.IsTerminal(int(f.Fd())) {
		t.Skip("/dev/ptmx is no terminal here")
	}
	t.Setenv("TERM", "xterm")
	t.Setenv("NO_COLOR", "")
	return &screen{fd: f.Fd()}
}

func TestExact(t *testing.T) {
	var file bytes.Buffer
	io.WriteString(Exact(Printable(&file)), "a\x1b[8m")
	if file.String() != "a\x1b[8m" {
		t.Errorf("a file got %q, want every byte", file.String())
	}
	tty := newScreen(t)
	io.WriteString(Exact(Printable(tty)), "a\x1b[8m")
	if tty.String() != "a[8m" {
		t.Errorf("a terminal got %q, want clean text", tty.String())
	}
}

// TestPagerGetsCleanText: whatever $PAGER is, only lode's own styles reach it.
func TestPagerGetsCleanText(t *testing.T) {
	for _, pager := range []string{"cat", "lode-pager-that-does-not-exist"} {
		t.Run(pager, func(t *testing.T) {
			tty := newScreen(t)
			t.Setenv("PAGER", pager)
			w, cleanup := Pager(true, Printable(tty), Printable(io.Discard))
			if _, isTTY := terminalFd(w); !isTTY {
				t.Error("the pager's writer does not count as a terminal")
			}
			io.WriteString(w, "title "+hostile+"\n")
			Markdown(w, "a **bold** word "+hostile)
			cleanup()
			if out := tty.String(); !strings.Contains(out, sgrBold+"bold"+sgrReset) {
				t.Errorf("lode's own style is gone: %q", out)
			}
			checkClean(t, tty.String())
		})
	}
}

// hostile is what somebody may have written into any text field.
const hostile = "evil\x1b]52;c;ZXZpbA==\x07 \x1b[8mhidden\x1b[28m \u009b8m\u202eback\x7f " +
	"**\x1b[8mb** `\x1b]8;;x\x07c` [\x1b[2J](\x1b[H)\r\n\tnext"

// checkClean fails when out holds something that Clean drops, other than the
// styles lode adds to Markdown and to a diff.
func checkClean(t *testing.T, out string) {
	t.Helper()
	for _, own := range []string{sgrReset, sgrBold, sgrDim, sgrItalic, sgrUnderline, sgrStrike, sgrCyan, sgrRed, sgrGreen} {
		out = strings.ReplaceAll(out, own, "")
	}
	if Clean(out) != out {
		t.Errorf("a terminal would obey something in this output:\n%q", out)
	}
}

// notRenderers are the exported functions that take a writer first and print
// no text of others: nothing at all, a table's header, or refs and words of a
// fixed form.
var notRenderers = []string{
	"Exact", "Hyperlinks", "Printable", "Raw",
	"EventStreamHeader", "WorkerPickHeader", "RenamedNotice", "SearchNotice",
}

// renderers is every exported function that prints to the writer it takes
// first. TestRenderersPrintCleanText fails when one is missing.
var renderers = map[string]any{
	"ApprovalFlowRender":      ApprovalFlowRender,
	"ApprovalRender":          ApprovalRender,
	"ApprovalTable":           ApprovalTable,
	"BareRulesTable":          BareRulesTable,
	"BlockerForestRender":     BlockerForestRender,
	"BlockerTreeRender":       BlockerTreeRender,
	"BlockersRender":          BlockersRender,
	"BoardRender":             BoardRender,
	"BriefRender":             BriefRender,
	"ChecklistRender":         ChecklistRender,
	"CostRender":              CostRender,
	"CoversResolveTable":      CoversResolveTable,
	"CrewTable":               CrewTable,
	"CriticalPathRender":      CriticalPathRender,
	"DecisionRender":          DecisionRender,
	"DecisionTable":           DecisionTable,
	"DeliverableRender":       DeliverableRender,
	"DeliverableReportRender": DeliverableReportRender,
	"DeliverableTable":        DeliverableTable,
	"DeriveResultTable":       DeriveResultTable,
	"DiffRender":              DiffRender,
	"DocDetailRender":         DocDetailRender,
	"DocEditableRender":       DocEditableRender,
	"DocLintTable":            DocLintTable,
	"DocNoteRender":           DocNoteRender,
	"DocPatchRender":          DocPatchRender,
	"DocPlanningTable":        DocPlanningTable,
	"DocReferrersTable":       DocReferrersTable,
	"DocSectionsTable":        DocSectionsTable,
	"DocTable":                DocTable,
	"DocTransferTable":        DocTransferTable,
	"DocUnresolvedTable":      DocUnresolvedTable,
	"DocVersionRender":        DocVersionRender,
	"DocVersionsTable":        DocVersionsTable,
	"DriftRender":             DriftRender,
	"EscalateRender":          EscalateRender,
	"EventStreamRow":          EventStreamRow,
	"EventSubscriberTable":    EventSubscriberTable,
	"EventTable":              EventTable,
	"FixRender":               FixRender,
	"FocusLine":               FocusLine,
	"GapRender":               GapRender,
	"GapTable":                GapTable,
	"GovernanceRender":        GovernanceRender,
	"GuideRefusalsRender":     GuideRefusalsRender,
	"IdeaTable":               IdeaTable,
	"InlineRefsRender":        InlineRefsRender,
	"InstanceCrewTable":       InstanceCrewTable,
	"InstructionTable":        InstructionTable,
	"LeadHandoffRequested":    LeadHandoffRequested,
	"Markdown":                Markdown,
	"MarkdownWithBase":        MarkdownWithBase,
	"MilestoneDeletionRender": MilestoneDeletionRender,
	"MilestoneRender":         MilestoneRender,
	"MilestoneTable":          MilestoneTable,
	"PinnedSkillList":         PinnedSkillList,
	"ProgressTable":           ProgressTable,
	"ProjectDetailRender":     ProjectDetailRender,
	"ProjectDocumentTable":    ProjectDocumentTable,
	"ProjectTable":            ProjectTable,
	"ProjectionFailureTable":  ProjectionFailureTable,
	"RallyRender":             RallyRender,
	"ReanchorRender":          ReanchorRender,
	"ReconcileRender":         ReconcileRender,
	"RefDeriveDiff":           RefDeriveDiff,
	"RefDeriveTable":          RefDeriveTable,
	"RefRenameRender":         RefRenameRender,
	"RefStatsTable":           RefStatsTable,
	"ReviewGuideRender":       ReviewGuideRender,
	"ReviewRender":            ReviewRender,
	"ReviewTable":             ReviewTable,
	"ReviewThreadRender":      ReviewThreadRender,
	"RuleAmendmentsRender":    RuleAmendmentsRender,
	"RuleClosureTable":        RuleClosureTable,
	"RuleDetailRender":        RuleDetailRender,
	"RuleLintRender":          RuleLintRender,
	"RuleReferrersTable":      RuleReferrersTable,
	"RuleRender":              RuleRender,
	"RuleVersionsTable":       RuleVersionsTable,
	"RulesTable":              RulesTable,
	"RunPlanRender":           RunPlanRender,
	"RunRender":               RunRender,
	"RunReportRender":         RunReportRender,
	"RunStoppedRender":        RunStoppedRender,
	"RunTable":                RunTable,
	"SearchTable":             SearchTable,
	"SkillSyncRender":         SkillSyncRender,
	"SkillTable":              SkillTable,
	"SpecProgressRender":      SpecProgressRender,
	"StalePlanWarning":        StalePlanWarning,
	"SupersedeRender":         SupersedeRender,
	"TaskCostRender":          TaskCostRender,
	"TaskDetailRender":        TaskDetailRender,
	"TaskHeaderRender":        TaskHeaderRender,
	"TaskReviewersList":       TaskReviewersList,
	"TaskTable":               TaskTable,
	"TermsTable":              TermsTable,
	"TimelineRender":          TimelineRender,
	"TreeRender":              TreeRender,
	"WorkerPickRow":           WorkerPickRow,
}

// exactRenderers write a text that is fed back to lode byte for byte. Their
// callers pass them Exact.
var exactRenderers = []string{"DocEditableRender"}

// TestRenderersPrintCleanText gives every renderer values whose texts are all
// hostile, on a terminal and off one. A renderer fails here when it goes round
// the cleaning writer, with Raw, and puts text there that Clean has not seen.
func TestRenderersPrintCleanText(t *testing.T) {
	for _, name := range exportedWriters(t) {
		if _, ok := renderers[name]; !ok && !slices.Contains(notRenderers, name) {
			t.Errorf("%s is not tested: add it to renderers", name)
		}
	}
	for name, f := range renderers {
		t.Run(name, func(t *testing.T) {
			var file bytes.Buffer
			callHostile(f, Printable(&file))
			checkClean(t, file.String())
			if !strings.Contains(file.String(), "evil") {
				t.Errorf("none of the values is in the output, so this tests nothing:\n%s", file.String())
			}

			tty := newScreen(t)
			w := Printable(tty)
			if slices.Contains(exactRenderers, name) {
				w = Exact(w)
			}
			callHostile(f, w)
			checkClean(t, tty.String())
		})
	}
}

// callHostile calls the renderer f twice, with every flag on and off.
func callHostile(f any, w io.Writer) {
	v := reflect.ValueOf(f)
	for _, on := range []bool{true, false} {
		args := []reflect.Value{reflect.ValueOf(w)}
		for i := 1; i < v.Type().NumIn(); i++ {
			arg := reflect.New(v.Type().In(i)).Elem()
			fill(arg, on, 0)
			args = append(args, arg)
		}
		v.Call(args)
	}
}

// fill sets every text in v to hostile, and gives lists one element.
func fill(v reflect.Value, on bool, depth int) {
	if depth > 7 { // a tree of tasks holds trees of tasks
		return
	}
	if v.Type() == reflect.TypeFor[time.Time]() {
		v.Set(reflect.ValueOf(time.Unix(1700000000, 0)))
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(hostile)
	case reflect.Bool:
		v.SetBool(on)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1)
	case reflect.Pointer:
		p := reflect.New(v.Type().Elem())
		fill(p.Elem(), on, depth+1)
		v.Set(p)
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			v.SetBytes([]byte(`{"title":"evil"}`))
			return
		}
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fill(s.Index(0), on, depth+1)
		v.Set(s)
	case reflect.Map:
		key, val := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fill(key, on, depth+1)
		fill(val, on, depth+1)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(key, val)
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fill(v.Field(i), on, depth+1)
			}
		}
		// A blocker that blocks itself would make an endless tree.
		if n, ok := v.Addr().Interface().(*model.BlockerNode); ok {
			n.ID = "end " + hostile
		}
	}
}

// exportedWriters names the exported functions of this package whose first
// parameter is an io.Writer.
func exportedWriters(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no source files: %v", err)
	}
	var names []string
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(gotoken.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !fn.Name.IsExported() || len(fn.Type.Params.List) == 0 {
				continue
			}
			if typ, ok := fn.Type.Params.List[0].Type.(*ast.SelectorExpr); ok && typ.Sel.Name == "Writer" {
				names = append(names, fn.Name.Name)
			}
		}
	}
	return names
}
