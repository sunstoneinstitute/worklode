package sim

import "testing"

func TestTry(t *testing.T) {
	sc, err := Load("testdata/quiet.json")
	if err != nil {
		t.Fatal(err)
	}
	r := PlayLoop(sc, Options{Trace: true, Dir: t.TempDir()})
	for _, l := range r.Trace {
		t.Log(l)
	}
	t.Logf("%+v", r.Findings)
	t.Logf("landed %d of %d, wrote %d lost %d spent %d broken %v took %v", r.Landed, r.Perfect, r.Wrote, r.Lost, r.Spent, r.Broken, r.Took)
}
