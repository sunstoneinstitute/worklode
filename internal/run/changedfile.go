package run

import (
	"path"
	"slices"
	"strings"
)

// changed is a file of a change as the rules read it.
type changed struct {
	DiffFile
	// plus and minus are the lines that came and went. Those of a whole Go file
	// are lines of code, without comments and with split names joined. Those of
	// any other file are all lines: nothing here can tell its comments from its
	// code, so a comment counts as code.
	plus, minus []codeLine
	// was and is are a whole Go file before and after the change. They are nil
	// for other files, and for one that does not parse.
	was, is *goCode
	// does is what it does beyond its own process that it did not do before,
	// and line is where.
	does reach
	line int
	err  error
}

// read prepares the files of a change for the rules.
func (p Policy) read(d Diff) []changed {
	out := make([]changed, len(d.Files))
	for i, f := range d.Files {
		c := changed{DiffFile: f}
		if f.Whole && isGo(f.Path) {
			c.readGo(p)
		}
		if c.is == nil {
			c.plus, c.minus = raw(f.Added), raw(f.Removed)
		}
		out[i] = c
	}
	return out
}

func (c *changed) readGo(p Policy) {
	old := c.OldPath
	if old == "" {
		old = c.Path
	}
	before, err := goLines(c.Old)
	if err != nil {
		c.err = err
		return
	}
	after, err := goLines(c.New)
	if err != nil {
		c.err = err
		return
	}
	was, err := p.readGo(old, c.Old)
	if err != nil {
		c.err = err
		return
	}
	is, err := p.readGo(c.Path, c.New)
	if err != nil {
		c.err = err
		return
	}
	c.was, c.is = was, is
	c.does, c.line = compareGo(was, is)
	c.plus, c.minus = lineDiff(before, after)
}

func raw(lines []string) []codeLine {
	out := make([]codeLine, len(lines))
	for i, l := range lines {
		out[i].text = l
	}
	return out
}

func texts(lines []codeLine) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.text
	}
	return out
}

func isGo(name string) bool { return strings.EqualFold(path.Ext(name), ".go") }

// isScript is whether a file is JavaScript or TypeScript.
func isScript(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts":
		return true
	}
	return false
}

// farApart is how many lines two versions of a file may differ in before
// lineDiff stops looking for the shortest way between them.
const farApart = 1000

// lineDiff returns the lines that are only in b, and those that are only in a,
// by the shortest way from a to b. A line that moved is in both. When the two
// have little in common, everything between their first and their last
// difference counts as changed.
func lineDiff(a, b []codeLine) (plus, minus []codeLine) {
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	if len(a) == 0 || len(b) == 0 {
		return b, a
	}
	// Myers: far[k] is how much of a is used up on diagonal k after d steps.
	limit := min(len(a)+len(b), farApart)
	far := make([]int32, 2*limit+3)
	var steps [][]int32
	at := func(k int) int { return k + limit + 1 }
	for d := 0; d <= limit; d++ {
		steps = append(steps, slices.Clone(far[at(-d-1):at(d+1)+1]))
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || k != d && far[at(k-1)] < far[at(k+1)] {
				x = int(far[at(k+1)])
			} else {
				x = int(far[at(k-1)]) + 1
			}
			for x < len(a) && x-k < len(b) && x-k >= 0 && a[x] == b[x-k] {
				x++
			}
			far[at(k)] = int32(x)
			if x >= len(a) && x-k >= len(b) {
				return trace(a, b, steps)
			}
		}
	}
	return b, a
}

// trace walks back through the steps of lineDiff.
func trace(a, b []codeLine, steps [][]int32) (plus, minus []codeLine) {
	x, y := len(a), len(b)
	for d := len(steps) - 1; d > 0; d-- {
		before := func(k int) int { return int(steps[d][k+d+1]) }
		k := x - y
		down := k == -d || k != d && before(k-1) < before(k+1)
		if down {
			x = before(k + 1)
			y = x - (k + 1)
			plus = append(plus, b[y])
		} else {
			x = before(k - 1)
			y = x - (k - 1)
			minus = append(minus, a[x])
		}
	}
	slices.Reverse(plus)
	slices.Reverse(minus)
	return plus, minus
}
