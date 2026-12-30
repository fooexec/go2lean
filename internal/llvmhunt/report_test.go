package llvmhunt

import (
	"strings"
	"testing"

	"github.com/fooexec/leanhunter/internal/contract"
	llvmfe "github.com/fooexec/leanhunter/internal/frontend/llvm"
)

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
	for engine, want := range map[string]string{"random": "uniform", "pct": "pct", "all": "mixed", "exhaustive": "exhaustive", "": "mixed"} {
		if got := concPolicy(engine); got != want {
			t.Errorf("concPolicy(%q) = %q, want %q", engine, got, want)
		}
	}
	if seqEngine("pct") != "all" || seqEngine("random") != "random" {
		t.Errorf("seqEngine: pct runs every sequential engine, others pass through")
	}
	if policyNote("uniform") != "" || policyNote("pct depth 2") != " (pct depth 2)" || policyNote("exhaustive") != " (exhaustive)" {
		t.Errorf("policyNote names a PCT trial and the exhaustive search only")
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

// A concurrent search with no schedule that ran to the end is
// inconclusive, not clean (#456), and so is one where some got stuck on an
// unsupported op (#485); otherwise the "no race" headline keeps its counts.
func TestConcNoRaceSummary(t *testing.T) {
	for _, c := range []struct {
		res  concResult
		want string
	}{
		{concResult{Trials: 2000, Stuck: 2000}, "inconclusive: none of 2000 schedules ran to the end (2000 stuck, 0 out of fuel)"},
		{concResult{Trials: 50, Stuck: 10, OutOfFuel: 40}, "inconclusive: none of 50 schedules ran to the end (10 stuck, 40 out of fuel)"},
		// Some schedules stuck (#485): not a pass either.
		{concResult{Trials: 2000, Stuck: 503, BlockedAtExit: 1}, "inconclusive: 503 of 2000 schedules stuck on an op the model does not support (below); no race or deadlock in the 1497 that ran to the end (0 out of fuel)"},
		{concResult{Trials: 2000, OutOfFuel: 3, BlockedAtExit: 1}, "no race or deadlock in 2000 schedules (0 stuck, 3 out of fuel)"},
		{concResult{Trials: 2000}, "no race or deadlock in 2000 schedules (0 stuck, 0 out of fuel)"},
		// Every schedule explored (#471): the exhaustive search's counts.
		{concResult{Trials: 4, Exhaust: &concExhaust{Runs: 4, States: 3, Complete: true}}, "no race or deadlock in 4 schedules; exhaustive: no race or deadlock on all 3 states"},
		// One thread, or threads that never overlap (#498).
		{concResult{Trials: 1, Exhaust: &concExhaust{Runs: 1, States: 0, Complete: true}}, "no race or deadlock in 1 schedules; exhaustive: one interleaving only (no two threads could run at once)"},
		{concResult{Trials: 2000, Exhaust: &concExhaust{Runs: 500, States: 9000}}, "no race or deadlock in 2000 schedules (0 stuck, 0 out of fuel)"},
	} {
		if got := concNoRaceSummary(c.res); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.res, got, c.want)
		}
	}
}

// The exhaustive search says why it is no certificate (#471): stopped at
// its budget, or finished with a caveat; nothing when it finished cleanly.
func TestExhaustLine(t *testing.T) {
	for _, c := range []struct {
		e    *concExhaust
		want string
	}{
		{nil, ""},
		{&concExhaust{Runs: 4, States: 3, Complete: true}, ""},
		{&concExhaust{Runs: 500, States: 9000}, "exhaustive search: stopped after 500 runs (9000 states); -engine exhaustive raises the budget"},
		{&concExhaust{Runs: 12, States: 11, Caveat: "a run got stuck"}, "exhaustive search: 12 runs, 11 states, not a certificate: a run got stuck"},
	} {
		if got := exhaustLine(concResult{Exhaust: c.e}); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.e, got, c.want)
		}
	}
}

// The linearizability oracle says what it compared the runs with, or why
// a model that marks values has none (#472).
func TestSerialLine(t *testing.T) {
	for _, c := range []struct {
		res  concResult
		want string
	}{
		{concResult{}, ""},
		{concResult{Serial: []string{"t0=[i64 2]"}}, "every run that ended matched the serial outcome t0=[i64 2]"},
		{concResult{Serial: []string{"t0=[i64 1]", "t0=[i64 2]"}}, "every run that ended matched one of 2 serial outcomes"},
		{concResult{SerialOff: "7 threads: more than 6 to order"}, "serial oracle off: 7 threads: more than 6 to order"},
	} {
		if got := serialLine(c.res); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.res, got, c.want)
		}
	}
	if got := serialEnv([]string{"t0=[i64 1]; t1=[i64 0]", "t0=[i64 2]"}); got != "t0=[i64 1]; t1=[i64 0] | t0=[i64 2]" {
		t.Errorf("serialEnv = %q", got)
	}
}

// After a race, a complete exhaustive search certifies that nothing else
// fails (#488); the sampling trials only count.
func TestAfterRaceLine(t *testing.T) {
	if got, want := afterRaceLine(concResult{Trials: 12, Exhaust: &concExhaust{Runs: 13, States: 12, Complete: true}}), "no other failure after the race; exhaustive: on all 12 states"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := afterRaceLine(concResult{Trials: 2000}), "no other failure in 2000 schedules after the race"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A sanitizer report confirms the model's failure only when it is of the
// model's kind or at its line (#499): UBSan in another thread does not
// confirm an abort in main.
func TestReportMatches(t *testing.T) {
	ubsan := "zynq.c:815:2: runtime error: applying non-zero offset 60 to null pointer\n"
	asan := "==1==ERROR: AddressSanitizer: heap-use-after-free on address 0x1\n    #0 0x55 in walk /src/repro/list.c:775:9\n"
	for _, c := range []struct {
		kind, at, report, stderr string
		want                     bool
	}{
		{"explicit", "@main#4 (repro/zynq.c:1201)", firstLine(ubsan), ubsan, false},
		{"undefined_behavior", "@main#4 (repro/zynq.c:1201)", firstLine(ubsan), ubsan, true},
		{"explicit", "@f#2 (repro/zynq.c:815)", firstLine(ubsan), ubsan, true},
		{"use_after_free", "@walk#1 (list.c:775)", firstLine(asan), asan, true},
		{"index_out_of_range", "@walk#1 (list.c:775)", firstLine(asan), asan, true},
		{"index_out_of_range", "@walk#1 (list.c:12)", firstLine(asan), asan, false},
		{"use_after_return", "@f#1 (a.c:3)", "ERROR: AddressSanitizer: stack-use-after-scope on address", "", true},
		{"explicit", "@main#6 (a.c:52)", "a.out: a.c:52: int main(void): Assertion `!spoiled' failed.", "", true},
		{"data_race", "", "ERROR: AddressSanitizer: SEGV", "", true},
		{"undefined_behavior", "@main#7 (a.c:39)", "WARNING: MemorySanitizer: use-of-uninitialized-value in main /x/a.c:39:7", "", true},
	} {
		cx := &contract.Counterexample{ModelOutput: &contract.ModelOutput{Panic: contract.PanicKind(c.kind)}, PanicAt: c.at}
		if got := reportMatches(cx, c.report, c.stderr); got != c.want {
			t.Errorf("%s at %q, report %q: got %v, want %v", c.kind, c.at, c.report, got, c.want)
		}
	}
	if s := reportSite(asan); s != "list.c:775" {
		t.Errorf("reportSite(asan) = %q", s)
	}
	if s := modelSite("@main#3 (examples/llvm/race/double_join.c:26): threadJoin of a thread that was joined already"); s != "double_join.c:26" {
		t.Errorf("modelSite = %q", s)
	}
}

// A verdict with nothing to quote says why it is what it is (#500): a
// spurious schedule replay names the clean exit, a race the free runs.
func TestVerdictMsg(t *testing.T) {
	for _, c := range []struct {
		v    contract.Verdict
		want string
	}{
		{contract.Verdict{Diagnosis: &contract.Diagnosis{Reason: "no_failure_on_schedule"}}, "the program ran the model's schedule to its end and exited 0, with no sanitizer report"},
		{contract.Verdict{Diagnosis: &contract.Diagnosis{Reason: "no_race_in_real_run"}, Observed: map[string]string{"tsan_runs": "20"}}, "no TSan report in 20 free runs, nor on the model's schedule, and no failure there"},
		{contract.Verdict{Diagnosis: &contract.Diagnosis{Reason: "crash_without_sanitizer_report"}, Evidence: contract.Evidence{Exit: 139}}, "exit 139 with no sanitizer report"},
		{contract.Verdict{Evidence: contract.Evidence{PanicMsg: "ERROR: AddressSanitizer: x\nmore"}}, "ERROR: AddressSanitizer: x"},
		{contract.Verdict{Diagnosis: &contract.Diagnosis{Reason: "poc_timeout"}, Evidence: contract.Evidence{Exit: -1}}, "poc_timeout (exit -1)"},
	} {
		if got := verdictMsg(&c.v); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.v, got, c.want)
		}
	}
}

// A race with a free is confirmed by TSan's data race or by its
// heap-use-after-free, whichever order the real run took (#509); any
// other race only by a data race.
func TestRaceIn(t *testing.T) {
	free := &contract.Counterexample{PanicAt: "data race on object 6 at []: thread 1 frees it (a.c:30), thread 0 read it (a.c:47), neither ordered before the other"}
	plain := &contract.Counterexample{PanicAt: "data race on object 6 at [0]: thread 1 writes it (a.c:30), thread 0 read it (a.c:47), neither ordered before the other"}
	uaf := "==1==\nWARNING: ThreadSanitizer: heap-use-after-free (pid=2)\n"
	race := "WARNING: ThreadSanitizer: data race (pid=2)\n"
	for _, c := range []struct {
		stderr string
		cx     *contract.Counterexample
		want   bool
	}{
		{race, free, true}, {uaf, free, true}, {race, plain, true}, {uaf, plain, false}, {"", free, false},
	} {
		if got := raceIn(c.stderr, c.cx) >= 0; got != c.want {
			t.Errorf("raceIn(%q, %q) = %v, want %v", c.stderr, c.cx.PanicAt, got, c.want)
		}
	}
}

// -conc-accept-race takes a line, a range, or a function, which becomes
// its lines (#503).
func TestResolveAcceptRace(t *testing.T) {
	spans := map[string]llvmfe.Span{"fill": {File: "examples/llvm/race/a.c", Lo: 10, Hi: 14}}
	got, err := resolveAcceptRace([]string{"a.c:fill,a.c:30", "b.c:5-7"}, spans)
	if err != nil || strings.Join(got, ";") != "a.c:10-14,a.c:30;b.c:5-7" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := resolveAcceptRace([]string{"a.c:nosuch"}, spans); err == nil {
		t.Errorf("an unknown function: no error")
	}
	if _, err := resolveAcceptRace([]string{"b.c:fill"}, spans); err == nil {
		t.Errorf("a function in another file: no error")
	}
}
