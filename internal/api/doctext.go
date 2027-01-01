package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// doctext.go cuts a document's text at its headings for the web app's
// document page (WL-REQ-1926), so the page can put each rule's facts and each
// amendment beside the section they belong to without reading Markdown.

// docTextParts is what docText puts beside the stored text of a document. The
// zero value shows the text alone.
type docTextParts struct {
	// keys link the text's references.
	keys mdrender.ProjectKeys
	// title is the document's title: a first heading that only repeats it is
	// left out, unless stored is set.
	title  string
	stored bool
	// rules is the rule each section shows, folds what amends it, both by the
	// section's anchor.
	rules map[string]model.DocTextRule
	folds map[string]designdoc.Folds
	// tasks is a plan's minted tasks by declaration title.
	tasks map[string]string
}

// docText is body, a document's stored text, cut at its headings. A block's
// offsets count into body.
func (s *server) docText(ctx context.Context, body string, parts docTextParts) (model.DocText, error) {
	keys := s.withFiles(ctx, parts.keys, body)
	show := func(blocks []model.EditorBlock) []model.EditorBlock {
		return s.mdcache.ReadingBlocks(keys, body, blocks, true)
	}
	var out model.DocText
	var title model.EditorBlock
	if parts.title != "" {
		var err error
		if title, err = titleBlock(parts.title); err != nil {
			return out, err
		}
		out.Title = s.mdcache.ReadingBlocks(keys, "", []model.EditorBlock{title}, true)[0].Content
	}
	blocks, err := mdblocks.Parse([]byte(body), mdblocks.Subject("doc"), mdblocks.Reading())
	if err != nil {
		return model.DocText{}, err
	}
	doc, err := designdoc.Parse([]byte(body))
	if err != nil {
		// A header no reader can parse. The text is still worth reading.
		out.Preamble = show(blocks)
		return out, nil //nolint:nilerr
	}
	pre, secs, ok := cutAtHeadings(blocks, doc.Sections)
	if !ok {
		if pre, secs, err = parseEachSection(body, doc.Sections); err != nil {
			return model.DocText{}, err
		}
	}
	if len(pre) > 0 && parts.title != "" && !parts.stored && repeatsTitle(pre[0], title) {
		pre = pre[1:]
	}
	out.Preamble = show(pre)
	for i, sec := range doc.Sections {
		row := model.DocTextSection{Anchor: sec.Anchor, Level: sec.Level, BodyStart: sec.BodyStart, Blocks: show(secs[i].blocks)}
		if rule, ok := parts.rules[sec.Anchor]; ok && sec.Anchor != "" {
			row.Rule = &rule
		}
		if title, ok := designdoc.PlanTaskTitle(sec.Title); ok {
			row.Task = parts.tasks[title]
		}
		row.Heading = show([]model.EditorBlock{headingBlock(sec, secs[i].heading, row.Rule)})[0].Content
		if f, ok := parts.folds[sec.Anchor]; ok && sec.Anchor != "" {
			if row.Amendments, err = s.docTextAmendments(ctx, f.Amendments, parts.keys); err != nil {
				return model.DocText{}, err
			}
			for _, r := range f.Pending {
				row.Pending = append(row.Pending, docTextAmender(r))
			}
		}
		out.Sections = append(out.Sections, row)
	}
	return out, nil
}

// docTextAmendments is folds as blocks. An amending rule's own headings are
// bold lines already, so they do not join the document's outline.
func (s *server) docTextAmendments(ctx context.Context, folds []designdoc.Fold, keys mdrender.ProjectKeys) ([]model.DocTextAmendment, error) {
	var out []model.DocTextAmendment
	for _, f := range folds {
		a := model.DocTextAmendment{DocTextAmender: docTextAmender(f.Rule)}
		for _, part := range []struct {
			md  string
			set func([]model.EditorBlock)
		}{
			{f.Heading, func(b []model.EditorBlock) {
				if len(b) == 1 && b[0].Type == "paragraph" {
					a.Heading = b[0].Content
				}
			}},
			{f.Body, func(b []model.EditorBlock) { a.Blocks = b }},
		} {
			blocks, err := mdblocks.Parse([]byte(part.md), mdblocks.Subject("rule"), mdblocks.Reading())
			if err != nil {
				return nil, fmt.Errorf("amending rule %s: %w", f.Rule.Ref, err)
			}
			part.set(s.mdcache.ReadingBlocks(s.withFiles(ctx, keys, part.md), part.md, blocks, false))
		}
		if a.Heading == nil {
			a.Heading = []model.InlineContent{{Type: "text", Text: f.Heading}}
		}
		var err error
		if a.Amendments, err = s.docTextAmendments(ctx, f.Nested, keys); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

func docTextAmender(r *model.Rule) model.DocTextAmender {
	a := model.DocTextAmender{Ref: r.Ref}
	if len(r.ArrangedIn) > 0 {
		a.ArrangedAt = r.ArrangedIn[0].DocRef + "#" + r.ArrangedIn[0].Anchor
	}
	return a
}

// sectionBlocks is one section as cut from a document's blocks. heading is nil
// when the heading line has no heading block of its own.
type sectionBlocks struct {
	heading *model.EditorBlock
	blocks  []model.EditorBlock
}

// cutAtHeadings divides blocks at the headings of secs. It reports false when
// a heading is not a block of its own, as in a body that is one source block.
func cutAtHeadings(blocks []model.EditorBlock, secs []*designdoc.Section) ([]model.EditorBlock, []sectionBlocks, bool) {
	var pre []model.EditorBlock
	out := make([]sectionBlocks, len(secs))
	next := 0
	for i := range blocks {
		b := blocks[i]
		if next < len(secs) && b.Range.Start >= secs[next].Start {
			if b.Range.Start != secs[next].Start || b.Range.End > secs[next].BodyStart || b.Type != "heading" {
				return nil, nil, false
			}
			out[next].heading = &b
			next++
			continue
		}
		if next < len(secs) && b.Range.End > secs[next].Start {
			return nil, nil, false
		}
		if next == 0 {
			pre = append(pre, b)
		} else {
			out[next-1].blocks = append(out[next-1].blocks, b)
		}
	}
	return pre, out, next == len(secs)
}

// parseEachSection is cutAtHeadings for a body whose blocks do not divide at
// its headings: it reads each section's text on its own.
func parseEachSection(body string, secs []*designdoc.Section) ([]model.EditorBlock, []sectionBlocks, error) {
	read := func(from, to int) ([]model.EditorBlock, error) {
		blocks, err := mdblocks.Parse([]byte(body[from:to]), mdblocks.Subject("doc"), mdblocks.Reading())
		moveBlocks(blocks, from)
		return blocks, err
	}
	end := len(body)
	if len(secs) > 0 {
		end = secs[0].Start
	}
	pre, err := read(0, end)
	if err != nil {
		return nil, nil, err
	}
	out := make([]sectionBlocks, len(secs))
	for i, sec := range secs {
		heading, err := read(sec.Start, sec.BodyStart)
		if err != nil {
			return nil, nil, err
		}
		if len(heading) == 1 && heading[0].Type == "heading" {
			out[i].heading = &heading[0]
		}
		end := len(body)
		if i+1 < len(secs) {
			end = secs[i+1].Start
		}
		if out[i].blocks, err = read(sec.BodyStart, end); err != nil {
			return nil, nil, err
		}
	}
	return pre, out, nil
}

// moveBlocks adds by to every offset in blocks.
func moveBlocks(blocks []model.EditorBlock, by int) {
	for i := range blocks {
		b := &blocks[i]
		b.Range.Start += by
		b.Range.End += by
		moveRuns(b.Content, by)
		if b.TableContent != nil {
			for _, row := range b.TableContent.Rows {
				for _, cell := range row.Cells {
					moveRuns(cell.Content, by)
				}
			}
		}
		moveBlocks(b.Children, by)
	}
}

func moveRuns(runs []model.InlineContent, by int) {
	for i := range runs {
		runs[i].Offset += by
		moveRuns(runs[i].Content, by)
	}
}

// headingBlock is sec's heading to show: b, or the heading's plain text when b
// is nil. The ref of the rule the section shows is left out of it, since the
// page shows rule beside it.
func headingBlock(sec *designdoc.Section, b *model.EditorBlock, rule *model.DocTextRule) model.EditorBlock {
	if b == nil {
		props, _ := json.Marshal(map[string]any{"level": sec.Level, "anchor": sec.Anchor})
		return model.EditorBlock{Type: "heading", Props: props, Content: []model.InlineContent{{
			Type: "text", Text: strings.TrimSpace(sec.Number + " " + sec.Title), Offset: sec.Start,
		}}}
	}
	out := *b
	if n := len(b.Content); rule != nil && n > 0 && b.Content[n-1].Type == "text" {
		last := b.Content[n-1]
		if text, ok := strings.CutSuffix(last.Text, " ("+rule.Ref+")"); ok {
			last.Text = text
			out.Content = append(append([]model.InlineContent{}, b.Content[:n-1]...), last)
		}
	}
	return out
}

// titleBlock is a document's title, the Markdown of its first heading, as a
// heading block.
func titleBlock(title string) (model.EditorBlock, error) {
	blocks, err := mdblocks.Parse([]byte("# "+title), mdblocks.Reading())
	if err != nil {
		return model.EditorBlock{}, err
	}
	if len(blocks) == 1 && blocks[0].Type == "heading" {
		return blocks[0], nil
	}
	return model.EditorBlock{Type: "heading", Content: []model.InlineContent{{Type: "text", Text: title}}}, nil
}

// repeatsTitle reports whether b is a top heading that says title and no more.
func repeatsTitle(b, title model.EditorBlock) bool {
	var p struct{ Level int }
	return b.Type == "heading" && json.Unmarshal(b.Props, &p) == nil && p.Level == 1 && plainText(b) == plainText(title)
}

// plainText is the text of b's own runs.
func plainText(b model.EditorBlock) string {
	var text strings.Builder
	for _, r := range b.Content {
		text.WriteString(r.Text)
		for _, in := range r.Content {
			text.WriteString(in.Text)
		}
	}
	return strings.TrimSpace(text.String())
}

// ruleFetcher reads rules from the store for a fold.
func (s *server) ruleFetcher(ctx context.Context) designdoc.RuleSource {
	parse := func(ref string) (designdoc.RuleRef, error) {
		rr, ok := designdoc.ParseRuleRef(ref)
		if !ok {
			return rr, fmt.Errorf("rule ref %q: %w", ref, store.ErrInvalidInput)
		}
		return rr, nil
	}
	return designdoc.RuleSource{
		Rule: func(ref string) (*model.RuleDetail, error) {
			rr, err := parse(ref)
			if err != nil {
				return nil, err
			}
			r, err := s.st.GetRule(ctx, rr.Key, rr.Number)
			if err != nil {
				return nil, err
			}
			accepted, err := s.st.LastAcceptedRuleVersion(ctx, r.ID)
			return &model.RuleDetail{Rule: *r, LastAcceptedVersion: accepted}, err
		},
		Version: func(ref string, version int) (*model.Rule, error) {
			rr, err := parse(ref)
			if err != nil {
				return nil, err
			}
			r, err := s.st.GetRuleVersion(ctx, rr.Key, rr.Number, version)
			if err != nil {
				return nil, err
			}
			return &r.Rule, nil
		},
	}
}

// docFolds is what is folded into each amended section of d, by anchor.
func (s *server) docFolds(ctx context.Context, d *model.DocDetail) (map[string]designdoc.Folds, error) {
	in := designdoc.NewInliner(s.ruleFetcher(ctx))
	out := map[string]designdoc.Folds{}
	for _, a := range d.Amendments {
		if _, ok := out[a.Anchor]; ok {
			continue
		}
		folds, err := in.SectionFolds(d, a.Anchor)
		if err != nil {
			return nil, err
		}
		out[a.Anchor] = folds
	}
	return out, nil
}

// docTextRules is the rule each of d's sections shows, by anchor. projects is
// every project's id by its key.
func docTextRules(sections []model.DocSection, projects map[string]string) map[string]model.DocTextRule {
	out := map[string]model.DocTextRule{}
	for _, sec := range sections {
		if sec.Rule == "" {
			continue
		}
		rule := model.DocTextRule{
			Ref: sec.Rule, Path: ruleRefPath(sec.Rule, projects),
			Kind: sec.Kind, Status: sec.RuleStatus, Draft: sec.Pending,
		}
		if strings.HasPrefix(rule.Path, "/projects/") {
			rule.EditPath = rule.Path + "/edit"
		}
		out[sec.Anchor] = rule
	}
	return out
}

// ruleRefPath is the page of the rule ref names, or the redirect to it when its
// project is unknown here.
func ruleRefPath(ref string, projects map[string]string) string {
	if rr, ok := designdoc.ParseRuleRef(ref); ok && projects[rr.Key] != "" {
		return "/projects/" + projects[rr.Key] + "/rule/" + strconv.FormatInt(rr.Number, 10)
	}
	return "/rules/" + ref
}
