package designdoc

import "testing"

func TestFindTermMarksOffsets(t *testing.T) {
	text := "é [[Task| tasks]] x"
	m := FindTermMarks(text)
	if len(m) != 1 || text[m[0].Start:m[0].End] != "[[Task| tasks]]" || text[m[0].TextStart:m[0].TextEnd] != "tasks" {
		t.Errorf("offsets: %+v", m)
	}
}
