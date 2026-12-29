package inlineref

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// cueLabelsHash is the hash of ns.EdgeLabels at each CueVersion.
var cueLabelsHash = map[int]string{
	1: "b99c659a57681a663fac69fcdea71ad65b195dd2ed0d8147448456385172ec47",
	2: "4c6b0a40d6a7e788c1b9b01253f90d723cfc23ccd2ab5b348e65232911f1aefb", // specDependsOn and buildDependsOn labels
	3: "6462ee5bd994ff5ab8095639203523f9156a4b01425d71575c36c90ead5ac65e", // deployDependsOn label
}

// TestCueVersion fails when the cue labels change and CueVersion did not
// (WL-REQ-1856): bump CueVersion and record the new hash.
func TestCueVersion(t *testing.T) {
	h := sha256.New()
	for _, l := range slices.Sorted(maps.Keys(ns.EdgeLabels)) {
		fmt.Fprintf(h, "%s=%s\n", l, ns.EdgeLabels[l])
	}
	if got := fmt.Sprintf("%x", h.Sum(nil)); got != cueLabelsHash[CueVersion] {
		t.Errorf("ns.EdgeLabels hash is %s, recorded for CueVersion %d is %q: bump CueVersion and record the hash",
			got, CueVersion, cueLabelsHash[CueVersion])
	}
}

// jevPromptHash is the hash of the jev instructions, criteria and model name
// at each JevVersion.
var jevPromptHash = map[int]string{
	1: "bdb26871cc2c5cc46cc9f4b6b8dbe71a20933f43cbaf82198e33eb9fa9966539",
	2: "8dd3fc9589ab8cac0a320d48244dc8ffcda089f3f4a97789cd05f2c4e21679ec", // implements left the stored edges
	3: "684e6db0697e7f687ac6622cab59a8ac929d55288bc804eedff2352fabe6a0fa", // specDependsOn and buildDependsOn definitions
	4: "684e6db0697e7f687ac6622cab59a8ac929d55288bc804eedff2352fabe6a0fa", // specDependsOn is a rule candidate
	5: "7da17039545ac86bee1f0af7dccacc60cf5d562c4296073d4c571b2720adf8aa", // deployDependsOn definition
}

// TestJevVersion fails when the jev instructions, criteria or default model
// change and JevVersion did not (WL-REQ-1856): bump JevVersion and record the
// new hash.
func TestJevVersion(t *testing.T) {
	h := sha256.New()
	fmt.Fprintf(h, "model=%s\ninstructions=%s\nreferences=%s\n", JevModel, jevInstructions, referencesCriterion)
	for _, p := range slices.Sorted(maps.Keys(ns.EdgeDefinitions)) {
		fmt.Fprintf(h, "%s=%s\n", p, ns.EdgeDefinitions[p])
	}
	if got := fmt.Sprintf("%x", h.Sum(nil)); got != jevPromptHash[JevVersion] {
		t.Errorf("jev prompt hash is %s, recorded for JevVersion %d is %q: bump JevVersion and record the hash",
			got, JevVersion, jevPromptHash[JevVersion])
	}
}
