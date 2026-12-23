package llvmhunt

import "testing"

func TestSanitizerReport(t *testing.T) {
	for in, want := range map[string]string{
		"==1==ERROR: AddressSanitizer: heap-buffer-overflow on address": "==1==ERROR: AddressSanitizer: heap-buffer-overflow on address",
		"x.c:3:5: runtime error: signed integer overflow":               "x.c:3:5: runtime error: signed integer overflow",
		// FRR's own assertion, then libFuzzer's report of the abort.
		"2026/11/25 lib/stream.c:355: stream_get(): assertion (0) failed\n==1== ERROR: libFuzzer: deadly signal": "2026/11/25 lib/stream.c:355: stream_get(): assertion (0) failed",
		"fuzz: x.c:9: main: Assertion `n < 4' failed.":                                                           "fuzz: x.c:9: main: Assertion `n < 4' failed.",
		// A sanitizer report wins over an assertion before it.
		"assertion (0) failed\n==1==ERROR: AddressSanitizer: SEGV": "==1==ERROR: AddressSanitizer: SEGV",
		"==1== ERROR: libFuzzer: deadly signal":                    "",
	} {
		if got := sanitizerReport(in); got != want {
			t.Errorf("sanitizerReport(%q) = %q, want %q", in, got, want)
		}
	}
}

// A race example's own exit status is not a crash (#434): late_store.c
// returns what it read, so a run without a TSan report can exit 1.
func TestAbnormalExit(t *testing.T) {
	for _, c := range []struct {
		exit int
		want bool
	}{{0, false}, {1, false}, {2, false}, {66, false}, {127, false}, {-1, true}, {128 + 6, true}, {128 + 11, true}} {
		if got := abnormalExit(c.exit); got != c.want {
			t.Errorf("abnormalExit(%d) = %v, want %v", c.exit, got, c.want)
		}
	}
}

// The line that says trials ran out of fuel names the commonest place
// and the bound to raise (#437).
func TestFuelLine(t *testing.T) {
	if got := fuelLine(0, 2000, nil, 5000); got != "" {
		t.Errorf("no trial out of fuel: %q", got)
	}
	got := fuelLine(2000, 2000, map[string]int{"out of fuel in a thread step from @main#3": 1990, "the run's 100000 scheduling steps": 10}, 100000)
	want := "2000 of 2000 ran out of fuel before the end (out of fuel in a thread step from @main#3): raise -fuel (now 100000)"
	if got != want {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestConcPolicy(t *testing.T) {
	for engine, want := range map[string]string{"random": "uniform", "pct": "pct", "all": "mixed", "exhaustive": "mixed", "": "mixed"} {
		if got := concPolicy(engine); got != want {
			t.Errorf("concPolicy(%q) = %q, want %q", engine, got, want)
		}
	}
	if seqEngine("pct") != "all" || seqEngine("random") != "random" {
		t.Errorf("seqEngine: pct runs every sequential engine, others pass through")
	}
	if policyNote("uniform") != "" || policyNote("pct depth 2") != " (pct depth 2)" {
		t.Errorf("policyNote names a PCT trial only")
	}
}

func TestCoverageLine(t *testing.T) {
	res := concResult{Policy: "mixed", Distinct: 61, ThreadSteps: []int{185, 3}}
	want := "61 distinct (uniform and PCT); most steps per thread: t0 185, t1 3"
	if got := coverageLine(res); got != want {
		t.Errorf("coverageLine = %q, want %q", got, want)
	}
	if got := coverageLine(concResult{}); got != "" {
		t.Errorf("coverageLine of an old result = %q, want empty", got)
	}
}
