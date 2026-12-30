package run

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// realFailure is one failed job from this repository's own CI in December
// 2026, with the cause a person gave it. The rules were tuned on these logs,
// so the numbers they give here say that nothing regressed, and not how well
// the rules do on logs nobody has read.
type realFailure struct {
	JobID int64    `json:"job_id"`
	PR    int      `json:"pr"`
	Event string   `json:"event"`
	Job   string   `json:"job"`
	Cause string   `json:"cause"`
	Note  string   `json:"note"`
	Files []string `json:"files"`
	log   string
}

func realFailures(t testing.TB) []realFailure {
	t.Helper()
	dir := filepath.Join("testdata", "failures")
	b, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fs []realFailure
	if err := json.Unmarshal(b, &fs); err != nil {
		t.Fatal(err)
	}
	for i := range fs {
		log, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%d.log", fs[i].JobID)))
		if err != nil {
			t.Fatal(err)
		}
		fs[i].log = string(log)
	}
	return fs
}

func (f realFailure) check(attempt int) Check {
	return Check{Name: f.Job, JobID: f.JobID, Attempt: attempt, Conclusion: "failure", Log: f.log, FromQueue: f.Event == "merge_group"}
}

func (f realFailure) diff() Diff { return diffOf(f.Files...) }

// want is the verdict the person's cause asks for.
func (f realFailure) want() VerdictKind {
	switch f.Cause {
	case "infrastructure":
		return VerdictInfrastructure
	case "flake":
		return VerdictFlaky
	}
	return VerdictReal // real failure, spec gate, lint
}

func diffOf(files ...string) Diff {
	var d Diff
	for _, f := range files {
		d.Files = append(d.Files, DiffFile{Path: f, Status: "M"})
	}
	return d
}

func TestClassifyRealFailures(t *testing.T) {
	first := map[VerdictKind]map[VerdictKind]int{}
	final := map[VerdictKind]map[VerdictKind]int{}
	add := func(m map[VerdictKind]map[VerdictKind]int, want, got VerdictKind) {
		if m[want] == nil {
			m[want] = map[VerdictKind]int{}
		}
		m[want][got]++
	}
	for _, f := range realFailures(t) {
		one := Classify(f.check(1), f.diff(), Seen{})
		add(first, f.want(), one.Kind)
		last := one
		if one.Kind == VerdictUndecided {
			// A flake passes on the repeat. Everything else fails again.
			if f.want() == VerdictFlaky {
				last.Kind = VerdictFlaky
			} else {
				last = Classify(f.check(2), f.diff(), Seen{Repeated: true})
			}
		}
		add(final, f.want(), last.Kind)
		t.Logf("%d #%d %-20s want %-14s first %-14s then %-14s %s\n\t%s", f.JobID, f.PR, f.Job, f.want(), one.Kind, last.Kind, one.Signature, one.Reason)
		if last.Kind != f.want() {
			t.Errorf("%d (%s): %s, want %s: %s", f.JobID, f.Note, last.Kind, f.want(), last.Reason)
		}
		if f.want() != VerdictReal && one.Kind == VerdictReal {
			t.Errorf("%d (%s): starts an agent for a failure that is not the change's", f.JobID, f.Note)
		}
	}
	for name, m := range map[string]map[VerdictKind]map[VerdictKind]int{"first look": first, "after the repeat": final} {
		for _, k := range []VerdictKind{VerdictReal, VerdictFlaky, VerdictInfrastructure} {
			said, all := 0, 0
			for want, got := range m {
				said += got[k]
				if want == k {
					for _, n := range got {
						all += n
					}
				}
			}
			t.Logf("%s, %s: %d right of %d called so, of %d there are", name, k, m[k][k], said, all)
		}
	}
}

// The same failure has one signature, whatever the job, the run or the time.
func TestSignatureOfRealFailures(t *testing.T) {
	sigs := map[string][]string{}
	for _, f := range realFailures(t) {
		s := Signature(f.check(1))
		key := fmt.Sprintf("#%d", f.PR)
		if f.PR == 1164 || f.PR == 1181 {
			key = "the slow connection test" // one flake on two changes
		}
		if f.PR == 1147 || f.PR == 1171 || f.PR == 1220 {
			key += " " + f.Job // each job failed for its own reason
		}
		if !slices.Contains(sigs[key], s) {
			sigs[key] = append(sigs[key], s)
		}
	}
	all := map[string]string{}
	for key, ss := range sigs {
		if len(ss) != 1 {
			t.Errorf("%s has %d signatures:\n\t%s", key, len(ss), strings.Join(ss, "\n\t"))
		}
		for _, s := range ss {
			if other, ok := all[s]; ok {
				t.Errorf("%s and %s share the signature %q", key, other, s)
			}
			all[s] = key
		}
	}
}

const module = "github.com/acme/shop"

func goLog(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

func TestClassify(t *testing.T) {
	store := diffOf("internal/store/orders.go", "internal/store/orders_test.go")
	tests := []struct {
		name string
		Check
		change Diff
		seen   Seen
		want   VerdictKind
		reason string // part of it
	}{
		{name: "it passed", Check: Check{Conclusion: "success"}, want: ""},
		{name: "it still runs", Check: Check{}, want: ""},
		{name: "it was skipped", Check: Check{Conclusion: "skipped"}, want: ""},

		// Infrastructure.
		{name: "cancelled", Check: Check{Conclusion: "cancelled", Log: goLog("--- FAIL: TestX (0.1s)")}, want: VerdictInfrastructure},
		{name: "timed out", Check: Check{Conclusion: "timed_out"}, want: VerdictInfrastructure},
		{name: "did not start", Check: Check{Conclusion: "startup_failure"}, want: VerdictInfrastructure},
		{name: "the runner went away", Check: Check{Conclusion: "failure", Log: "##[error]The runner has received a shutdown signal. This can happen when the runner service is stopped.\n"}, want: VerdictInfrastructure, reason: "runner"},
		{name: "a module could not be fetched", Check: Check{Conclusion: "failure", Log: goLog(
			"go: downloading github.com/lib/pq v1.10.9",
			`internal/store/db.go:9:2: github.com/lib/pq@v1.10.9: Get "https://proxy.golang.org/github.com/lib/pq/@v/v1.10.9.zip": dial tcp: lookup proxy.golang.org: i/o timeout`,
			"FAIL\t"+module+"/internal/store [setup failed]", "FAIL", "make: *** [Makefile:36: test] Error 1")}, change: diffOf("internal/store/db.go"), want: VerdictInfrastructure, reason: "proxy.golang.org"},
		{name: "a registry limits us", Check: Check{Conclusion: "failure", Log: "ERROR: failed to solve: golang:1.27: failed to resolve source metadata for docker.io/library/golang:1.27: 429 Too Many Requests\n"}, want: VerdictInfrastructure},
		{name: "the disk is full in the middle of a build", Check: Check{Conclusion: "failure", Log: goLog(
			"# "+module+"/internal/store", "internal/store/orders.go:1:1: write /tmp/go-build123/b001/_pkg_.a: no space left on device")}, change: store, want: VerdictInfrastructure, reason: "disk"},
		{name: "npm cannot reach its registry", Check: Check{Conclusion: "failure", Log: goLog("npm error code ECONNRESET", "npm error network aborted", "npm error A complete log of this run can be found in: /root/.npm/_logs/x.log")}, want: VerdictInfrastructure},
		{name: "every store test lacks its database", Check: Check{Conclusion: "failure", Log: goLog(
			"--- FAIL: TestA (0.00s)", "    store_test.go:31: connect: dial tcp 127.0.0.1:5432: connect: connection refused",
			"--- FAIL: TestB (0.00s)", "    store_test.go:31: connect: dial tcp 127.0.0.1:5432: connect: connection refused",
			"FAIL", "FAIL\t"+module+"/internal/store\t0.2s")}, want: VerdictInfrastructure, reason: "database"},
		{name: "infrastructure that others have too", Check: Check{Conclusion: "failure", Log: "dial tcp: lookup proxy.golang.org: no such host"}, seen: Seen{Elsewhere: true}, want: VerdictShared},
		{name: "only this change keeps running out of time", Check: Check{Conclusion: "timed_out", Attempt: 4}, seen: Seen{PassesElsewhere: true}, want: VerdictReal},
		{name: "nobody gets through", Check: Check{Conclusion: "timed_out", Attempt: 4}, want: VerdictInfrastructure},

		// Traps: words that look like the infrastructure's and are not.
		{name: "a real failure between network noise", Check: Check{Conclusion: "failure", Log: goLog(
			`2026/12/24 00:07:01 WARN check app err="Get \"http://127.0.0.1:34509/app\": context deadline exceeded"`,
			"ERROR dial tcp 10.0.0.7:443: i/o timeout",
			"--- FAIL: TestTotals (0.01s)", "    orders_test.go:40: total = 3, want 4",
			`2026/12/24 00:07:01 ERROR connect: dial tcp: connection refused`,
			"FAIL", "FAIL\t"+module+"/internal/store\t2.0s", "FAIL")}, change: store, want: VerdictReal, reason: "TestTotals"},
		{name: "the same in a package the change does not touch", Check: Check{Conclusion: "failure", Log: goLog(
			"ERROR dial tcp 10.0.0.7:443: i/o timeout",
			"--- FAIL: TestTotals (0.01s)", "    orders_test.go:40: total = 3, want 4",
			"FAIL", "FAIL\t"+module+"/internal/store\t2.0s")}, change: diffOf("internal/api/orders_test.go"), want: VerdictUndecided},
		{name: "a test named after a timeout", Check: Check{Conclusion: "failure", Log: goLog(
			"--- FAIL: TestConnectionTimeoutRefused (0.01s)", "    orders_test.go:40: state = open, want closed",
			"FAIL", "FAIL\t"+module+"/internal/store\t2.0s")}, change: store, want: VerdictReal},
		{name: "a test named after a timeout, elsewhere", Check: Check{Conclusion: "failure", Log: goLog(
			"--- FAIL: TestNetworkTimeout (0.01s)", "    net_test.go:4: state = open, want closed",
			"FAIL", "FAIL\t"+module+"/internal/net\t2.0s")}, change: store, want: VerdictUndecided},
		{name: "a test that expects the disk to be full", Check: Check{Conclusion: "failure", Log: goLog(
			"--- FAIL: TestFull (0.01s)", `    disk_test.go:4: err = "no space left on device", want "disk full"`,
			"FAIL", "FAIL\t"+module+"/internal/disk\t2.0s")}, change: store, want: VerdictUndecided},
		{name: "one test that prints a refused connection", Check: Check{Conclusion: "failure", Log: goLog(
			"--- FAIL: TestServe (0.01s)", `    serve_test.go:9: Get "http://127.0.0.1:41233/": dial tcp 127.0.0.1:41233: connect: connection refused`,
			"FAIL", "FAIL\t"+module+"/internal/serve\t2.0s")}, change: store, want: VerdictUndecided},
		{name: "a change that breaks its own server", Check: Check{Conclusion: "failure", Log: goLog(
			"--- FAIL: TestA (0.01s)", `    a_test.go:9: Get "http://127.0.0.1:41233/": connect: connection refused`,
			"--- FAIL: TestB (0.01s)", `    a_test.go:9: Get "http://127.0.0.1:41234/": connect: connection refused`,
			"--- FAIL: TestC (0.01s)", `    a_test.go:9: Get "http://127.0.0.1:41235/": connect: connection refused`,
			"FAIL", "FAIL\t"+module+"/internal/serve\t2.0s")}, change: store, want: VerdictUndecided},
		{name: "one test without a database next to one that is wrong", Check: Check{Conclusion: "failure", Log: goLog(
			"--- FAIL: TestA (0.00s)", "    a_test.go:31: connect: dial tcp 127.0.0.1:5432: connect: connection refused",
			"--- FAIL: TestTotals (0.01s)", "    orders_test.go:40: total = 3, want 4",
			"FAIL", "FAIL\t"+module+"/internal/store\t0.2s")}, change: store, want: VerdictReal},
		{name: "a script that recovered and then failed on its own", Check: Check{Conclusion: "failure", Log: goLog(
			"curl: (28) Connection timed out after 5000 milliseconds, will retry", "ok", "Error: the changelog has no entry for this version")}, want: VerdictUndecided, reason: "changelog"},
		{name: "a compile error below a download that was retried", Check: Check{Conclusion: "failure", Log: goLog(
			"WARN GET https://registry.npmjs.org/x error (ECONNRESET). Will retry in 10 seconds. 2 retries left.",
			"src/orders.ts(6,8): error TS2322: Type 'string' is not assignable to type 'number'.", " ELIFECYCLE  Command failed with exit code 1.")}, change: diffOf("web/app/src/orders.ts"), want: VerdictReal},

		// Real at once.
		{name: "it does not compile", Check: Check{Conclusion: "failure", Log: goLog("# "+module+"/internal/store", "internal/store/orders.go:12:5: undefined: total", "FAIL\t"+module+"/internal/store [build failed]")}, change: store, want: VerdictReal},
		{name: "vet complains", Check: Check{Conclusion: "failure", Log: "vet: internal/store/orders.go:12:5: result of fmt.Sprintf call not used\n"}, change: store, want: VerdictReal},
		{name: "gofmt lists the file", Check: Check{Conclusion: "failure", Log: goLog("gofmt needs to be run on:", "internal/store/orders.go")}, change: store, want: VerdictReal},
		{name: "a caller elsewhere needs what the change removed", Check: Check{Conclusion: "failure", Log: "internal/api/list.go:9:14: undefined: store.OrderTotals\n"},
			change: Diff{Files: []DiffFile{{Path: "internal/store/orders.go", Status: "M", Removed: []string{"func OrderTotals(ctx context.Context) int {"}}}}, want: VerdictReal},
		{name: "a caller elsewhere fails for another reason", Check: Check{Conclusion: "failure", Log: "internal/api/list.go:9:14: undefined: store.Customers\n"},
			change: Diff{Files: []DiffFile{{Path: "internal/store/orders.go", Status: "M", Removed: []string{"func OrderTotals(ctx context.Context) int {"}}}}, want: VerdictUndecided},
		{name: "a dependency moved and the code does not compile", Check: Check{Conclusion: "failure", Log: "internal/ui/page.go:9:14: undefined: templ.JoinURLErrs\n"}, change: diffOf("go.mod", "go.sum"), want: VerdictReal},
		{name: "the spec gate refuses", Check: Check{Conclusion: "failure", Log: "gate: guarded paths changed (internal/api/router.go) and no Spec: trailer\n"}, want: VerdictReal, reason: "spec gate"},
		{name: "the spec gate cannot run git", Check: Check{Conclusion: "failure", Log: "gate: git -C /w diff a...b: fatal: bad object 4bf9a2e0\n"}, want: VerdictInfrastructure},
		{name: "a panic in a touched file", Check: Check{Conclusion: "failure", Log: goLog(
			"--- FAIL: TestList (0.00s)", "panic: runtime error: index out of range [3] with length 3 [recovered]", "",
			"goroutine 7 [running]:", module+"/internal/store.Total(...)", "\t/home/runner/work/shop/shop/internal/store/orders.go:44 +0x1d",
			"FAIL\t"+module+"/internal/api\t0.01s")}, change: store, want: VerdictReal, reason: "index out of range"},
		{name: "a test of another language", Check: Check{Conclusion: "failure", Log: goLog(" FAIL  src/orders.test.ts > totals > adds up", "AssertionError: expected 3 to be 4")}, change: diffOf("web/app/src/orders.test.ts"), want: VerdictReal},
		{name: "pytest", Check: Check{Conclusion: "failure", Log: "FAILED tests/test_orders.py::test_total - assert 3 == 4\n"}, change: diffOf("tests/test_orders.py"), want: VerdictReal},

		// The repeat, the others and the default branch.
		{name: "first failure elsewhere", Check: Check{Conclusion: "failure", Attempt: 1, Log: goLog("--- FAIL: TestX (0.1s)", "    x_test.go:1: boom", "FAIL\t"+module+"/x\t1s")}, change: store, want: VerdictUndecided},
		{name: "it failed again", Check: Check{Conclusion: "failure", Attempt: 2, Log: goLog("--- FAIL: TestX (0.1s)", "    x_test.go:1: boom", "FAIL\t"+module+"/x\t1s")}, change: store, want: VerdictReal, reason: "again"},
		{name: "it failed again for another reason", Check: Check{Conclusion: "failure", Attempt: 2, Log: goLog("--- FAIL: TestX (0.1s)", "    x_test.go:1: boom", "FAIL\t"+module+"/x\t1s")}, change: store, seen: Seen{New: true}, want: VerdictUndecided},
		{name: "it failed before on another commit", Check: Check{Conclusion: "failure", Attempt: 1, Log: "Error: odd"}, seen: Seen{Repeated: true}, want: VerdictReal},
		{name: "it passed on this commit before", Check: Check{Conclusion: "failure", Attempt: 2, PassedBefore: true, Log: goLog("--- FAIL: TestX (0.1s)")}, want: VerdictFlaky},
		{name: "it fails too often to be flaky", Check: Check{Conclusion: "failure", Attempt: 4, PassedBefore: true, Log: goLog("--- FAIL: TestX (0.1s)")}, want: VerdictReal},
		{name: "main has it too", Check: Check{Conclusion: "failure", Attempt: 2, Log: goLog("--- FAIL: TestTotals (0.1s)", "    orders_test.go:1: boom", "FAIL\t"+module+"/internal/store\t1s")}, change: store, seen: Seen{OnMain: true}, want: VerdictShared, reason: "default branch"},
		{name: "another change has it too", Check: Check{Conclusion: "failure", Attempt: 2, Log: "Error: odd"}, seen: Seen{Elsewhere: true, Repeated: true}, want: VerdictShared},
		{name: "another change has it too, but this one touches the file", Check: Check{Conclusion: "failure", Log: goLog("--- FAIL: TestTotals (0.1s)", "    orders_test.go:1: boom", "FAIL\t"+module+"/internal/store\t1s")}, change: store, seen: Seen{Elsewhere: true}, want: VerdictReal},
		{name: "two changes have it, and the check passes for a third", Check: Check{Conclusion: "failure", Attempt: 3, Log: "Error: odd"}, seen: Seen{Elsewhere: true, PassesElsewhere: true}, want: VerdictReal},

		{name: "no log at all", Check: Check{Name: "deploy", Conclusion: "failure"}, want: VerdictUndecided, reason: "no log"},
		{name: "a job that only sums up the others", Check: Check{Name: "checks", Conclusion: "failure", Log: goLog(
			`##[group]Run echo "$RESULTS" | jq`, "##[endgroup]", "triage: success", "lint: success", "test: failure", "##[error]Process completed with exit code 1.")}, want: VerdictUndecided, reason: "only reports"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Classify(tt.Check, tt.change, tt.seen)
			if got.Kind != tt.want {
				t.Errorf("Classify = %q (%s), want %q", got.Kind, got.Reason, tt.want)
			}
			if !strings.Contains(got.Reason, tt.reason) {
				t.Errorf("reason = %q, want %q in it", got.Reason, tt.reason)
			}
			if strings.Contains(got.Reason, "\n") || got.Kind != "" && got.Reason == "" {
				t.Errorf("reason %q is not one line", got.Reason)
			}
			if got.Kind != "" && got.Signature != Signature(tt.Check) {
				t.Errorf("Signature = %q, Classify says %q", Signature(tt.Check), got.Signature)
			}
		})
	}
}

func TestSignature(t *testing.T) {
	fail := func(lines ...string) Check {
		return Check{Name: "test", Conclusion: "failure", Log: goLog(lines...)}
	}
	same := []struct {
		name string
		a, b Check
	}{
		{"times, ports, lines and hashes",
			fail("--- FAIL: TestX (0.10s)", "    x_test.go:10: GET http://127.0.0.1:41233/ took 1.23s at 2026-12-24T00:07:01Z in /tmp/TestX123/001: commit 4bf9a2e0432448ee", "FAIL\tm/x\t1.0s"),
			fail("--- FAIL: TestX (3.70s)", "    x_test.go:12: GET http://127.0.0.1:50001/ took 87ms at 2026-12-25T10:00:00Z in /tmp/TestX999/002: commit 957ba23f29b8ca8a", "FAIL\tm/x\t9.9s")},
		{"noise around it",
			fail("INFO one", "--- FAIL: TestX (0.10s)", "    x_test.go:10: boom", "FAIL\tm/x\t1.0s", "ok  \tm/y\t1s"),
			fail("--- FAIL: TestX (0.10s)", "    x_test.go:10: boom", "WARN dial tcp: i/o timeout", "FAIL\tm/x\t1.0s")},
		{"the order packages finish in",
			fail("--- FAIL: TestA (0.10s)", "    a_test.go:10: a", "FAIL\tm/a\t1.0s", "--- FAIL: TestB (0.10s)", "    b_test.go:10: b", "FAIL\tm/b\t1.0s"),
			fail("--- FAIL: TestB (0.10s)", "    b_test.go:10: b", "FAIL\tm/b\t1.0s", "--- FAIL: TestA (0.10s)", "    a_test.go:10: a", "FAIL\tm/a\t1.0s")},
		{"the job that could not reach the same host",
			Check{Name: "lint", Conclusion: "failure", Log: `a.go:9:2: x@v1: Get "https://proxy.golang.org/x": dial tcp: lookup proxy.golang.org: i/o timeout`},
			Check{Name: "test", Conclusion: "failure", Log: `go: y@v2: Get "https://proxy.golang.org/y": dial tcp 1.2.3.4:443: i/o timeout`}},
		{"with and without -v",
			fail("--- FAIL: TestX (0.10s)", "    x_test.go:10: boom", "FAIL\tm/x\t1.0s"),
			fail("=== RUN   TestX", "    x_test.go:10: boom", "--- FAIL: TestX (0.10s)", "FAIL\tm/x\t1.0s")},
	}
	for _, tt := range same {
		if a, b := Signature(tt.a), Signature(tt.b); a != b || a == "" {
			t.Errorf("%s: %q and %q differ", tt.name, a, b)
		}
	}
	guard := func(what string) Check {
		return fail("--- FAIL: TestGuard (0.1s)", "    guard_test.go:9: these files break the rule:", "        "+what, "FAIL\tm/x\t1s")
	}
	if a, b := Signature(guard("internal/a.go uses fmt")), Signature(guard("internal/b.go uses log")); a == b {
		t.Errorf("a guard test that fails for two reasons has one signature %q", a)
	}
}

func TestExcerpt(t *testing.T) {
	for _, f := range realFailures(t) {
		got := Excerpt(f.log, 4000)
		if got == "" || len(got) > 4000 {
			t.Errorf("%d: excerpt of %d bytes", f.JobID, len(got))
		}
		if f.PR == 1148 && !strings.HasPrefix(got, "TestDocPage github.com/sunstoneinstitute/worklode/internal/api:\n  docpage_test.go:82: body missing") {
			t.Errorf("excerpt starts with %.200q", got)
		}
	}
}

// logPieces are lines real test programs print. A failed job's log may hold
// any of them, in any order and cut off anywhere.
var logPieces = []string{
	// go test
	"=== RUN   TestClaim", "=== PAUSE TestClaim", "--- FAIL: TestClaim (0.02s)", "    --- FAIL: TestClaim/twice (0.00s)",
	"    claim_test.go:41: got 2, want 1", "exit status 1", "exit status 2", "FAIL", "PASS", "ok  \tpkg/a\t0.012s",
	"FAIL\tpkg/b\t0.012s", "FAIL\tgithub.com/x/y/internal/store\t1.2s", "FAIL\tpkg/c [build failed]", "?   \tpkg/d\t[no test files]",
	"FAIL\tpkg/c\t[build failed]", "# pkg/c", "internal/store/tasks.go:12:3: undefined: Claim", "vet: internal/store/tasks.go:12:3: undefined: Claim",
	"panic: runtime error: index out of range [0] with length 0", "panic: test timed out after 10m0s", "\trunning tests:", "\t\tTestClaim (9m59s)",
	"goroutine 1 [running]:", "testing.(*T).Run(0x0, {0x1, 0x2})", "\t/home/runner/work/x/x/internal/store/tasks.go:88 +0x1d", "signal: killed", "coverage: 12% of statements",
	// vitest
	" RUN  v4.0.1 /home/runner/work/x/x/web/app", " \u2713 src/a.test.ts (3 tests) 12ms", " \u276f src/b.test.tsx (2 tests | 1 failed) 40ms",
	"   \u00d7 shows the list 21ms", "     \u2192 expected 1 to be 2 // Object.is equality", "\u23af\u23af\u23af\u23af Failed Tests 1 \u23af\u23af\u23af\u23af",
	" FAIL  src/b.test.tsx > List > shows the list", " FAIL  src/b.test.tsx [ src/b.test.tsx ]", "AssertionError: expected 1 to be 2 // Object.is equality",
	" \u276f src/b.test.tsx:14:22", " Test Files  1 failed | 11 passed (12)", "      Tests  1 failed | 60 passed (61)", "Error: Test timed out in 5000ms.",
	// playwright
	"Running 12 tests using 2 workers", "  \u2718  3 [chromium] \u203a smoke.spec.ts:20:5 \u203a opens (5.1s)", "  1) [chromium] \u203a smoke.spec.ts:20:5 \u203a opens \u2500\u2500\u2500",
	"    Error: expect(locator).toBeVisible() failed", "      at smoke.spec.ts:24:9", "    Retry #1 \u2500\u2500\u2500", "  1 failed", "    [chromium] \u203a smoke.spec.ts:20:5 \u203a opens",
	"Test timeout of 30000ms exceeded.", "Error: page.goto: net::ERR_CONNECTION_REFUSED at http://localhost:8080/",
	// around them
	"", "##[group]Run make test", "\x1b[36;1mmake test\x1b[0m", "##[endgroup]", "##[error]Process completed with exit code 1.", "Post job cleanup.",
	"make: *** [Makefile:40: test] Error 1", "\u2009ELIFECYCLE\u2009 Command failed with exit code 1.", "gate: ", "gate: no Spec: trailer", "error: ", "--- ", "=== ", "a.go:1: ",
}

// TestNoLogPanics reads every pair and many longer mixtures of the lines test
// programs print. A log that panics here stops the whole runner, and stops it
// again after every restart.
func TestNoLogPanics(t *testing.T) {
	t.Parallel()
	try := func(lines ...string) {
		log := strings.Join(lines, "\n") + "\n"
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("%v on the log %q", r, log)
			}
		}()
		c := Check{Name: "test", Conclusion: "failure", Attempt: 1, Log: log}
		readCheck(c) // read itself would hide a panic
		excerpt(log, 500)
		v := Classify(c, diffOf("internal/store/tasks.go"), Seen{})
		if v.Kind == "" || v.Reason == "" || v.Signature == "" || v.Signature != Signature(c) {
			t.Errorf("the log %q gives %+v", log, v)
		}
	}
	// What TestMain prints when it calls os.Exit(1).
	try("exit status 1", "FAIL\tpkg\t0.012s", "FAIL")
	for _, a := range logPieces {
		try(a)
		for _, b := range logPieces {
			try(a, b)
		}
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 5000 {
		lines := make([]string, 3+r.IntN(12))
		for i := range lines {
			lines[i] = logPieces[r.IntN(len(logPieces))]
		}
		try(lines...)
	}
}

func FuzzClassify(f *testing.F) {
	for _, r := range realFailures(f) {
		f.Add(r.log[:min(len(r.log), 4000)], "failure", 1, "internal/api/web.go")
	}
	f.Add("--- FAIL: TestX\npanic: x\n\t/a.go:1\nFAIL\tx\t1s\n", "timed_out", 9, "a.go")
	f.Add("gate: \n  a\n##[error]\n##[group]Run x", "failure", -1, "")
	f.Add("exit status 1\nFAIL\tpkg\t0.012s\nFAIL\n", "failure", 1, "")
	for i := range logPieces {
		f.Add(strings.Join(logPieces[i:min(len(logPieces), i+6)], "\n"), "failure", 1, "src/b.test.tsx")
	}
	f.Fuzz(func(t *testing.T, log, conclusion string, attempt int, file string) {
		c := Check{Name: "test", Conclusion: conclusion, Attempt: attempt, Log: log}
		readCheck(c) // read itself would hide a panic
		excerpt(log, 500)
		v := Classify(c, diffOf(file), Seen{})
		if failed(c) != (v.Kind != "") {
			t.Fatalf("conclusion %q gives verdict %q", conclusion, v.Kind)
		}
		if v != Classify(c, diffOf(file), Seen{}) || v.Signature != Signature(c) {
			t.Fatal("the same failure gets two verdicts")
		}
		if strings.ContainsAny(v.Reason, "\n\r") || len(v.Reason) > 300 || len(v.Signature) > 400 {
			t.Fatalf("reason %q, signature %q", v.Reason, v.Signature)
		}
		if len(Excerpt(log, 500)) > 500 {
			t.Fatal("the excerpt is too long")
		}
	})
}
