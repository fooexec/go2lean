package conform

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// hexName renders a code as the test's "protocol" names it.
func hexName(c uint64) string { return fmt.Sprintf("E%#x", c) }

func TestClassify(t *testing.T) {
	// A couple of reusable expectations.
	closeMust5 := Close(Must, hexName, 5)
	closeShould5 := Close(Should, hexName, 5)
	closeMust57 := Close(Must, hexName, 5, 7)
	aliveMust := StayAlive(Must)
	aliveMay := StayAlive(May)
	alertRange := CloseMatching(Must, "0x100..0x1ff", func(c uint64) bool { return c >= 0x100 && c <= 0x1ff })
	// Forbidden: INTERNAL_ERROR (1) or any code at/above 0x20 (undefined here).
	tolerate := Tolerate(func(c uint64) bool { return c == 1 || c >= 0x20 }, "no INTERNAL_ERROR / undefined")

	cl := func(code uint64) Outcome { return Outcome{Status: Closed, ErrorCode: code} }
	alive := Outcome{Status: Alive}
	crash := Outcome{Status: Crashed, Detail: "panic"}

	cases := []struct {
		name     string
		exp      Expectation
		got      Outcome
		wantPass bool
		wantHard bool
		wantLbl  string
	}{
		// expClose, MUST
		{"close-must: right code", closeMust5, cl(5), true, false, "ok"},
		{"close-must: wrong code", closeMust5, cl(7), false, true, "DIFF"},
		{"close-must: stayed alive", closeMust5, alive, false, true, "DIFF"},
		{"close-must: crash", closeMust5, crash, false, true, "DIFF(crash)"},
		{"close-must: multi-code accept", closeMust57, cl(7), true, false, "ok"},
		{"close-must: multi-code miss", closeMust57, cl(6), false, true, "DIFF"},

		// expClose, SHOULD — deviations reported but not hard
		{"close-should: right code", closeShould5, cl(5), true, false, "ok"},
		{"close-should: wrong code", closeShould5, cl(7), false, false, "DIFF(SHOULD)"},
		{"close-should: stayed alive", closeShould5, alive, false, false, "DIFF(SHOULD)"},
		{"close-should: crash is still hard", closeShould5, crash, false, true, "DIFF(crash)"},

		// CloseMatching range
		{"range: inside", alertRange, cl(0x150), true, false, "ok"},
		{"range: above", alertRange, cl(0x200), false, true, "DIFF"},
		{"range: just below", alertRange, cl(0x0ff), false, true, "DIFF"},

		// expAlive
		{"alive-must: stays up", aliveMust, alive, true, false, "ok"},
		{"alive-must: unexpected close", aliveMust, cl(3), false, true, "DIFF"},
		{"alive-must: crash", aliveMust, crash, false, true, "DIFF(crash)"},
		{"alive-may: close is soft", aliveMay, cl(3), false, false, "DIFF(MAY)"},

		// expTolerate
		{"tolerate: alive", tolerate, alive, true, false, "ok"},
		{"tolerate: defined close ok", tolerate, cl(10), true, false, "ok"},
		{"tolerate: INTERNAL_ERROR forbidden", tolerate, cl(1), false, true, "DIFF(forbidden)"},
		{"tolerate: undefined code forbidden", tolerate, cl(0x20), false, true, "DIFF(forbidden)"},
		{"tolerate: crash", tolerate, crash, false, true, "DIFF(crash)"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := Classify(c.exp, c.got, hexName)
			if r.Pass != c.wantPass {
				t.Errorf("Pass = %v, want %v", r.Pass, c.wantPass)
			}
			if r.Hard != c.wantHard {
				t.Errorf("Hard = %v, want %v", r.Hard, c.wantHard)
			}
			if r.Label != c.wantLbl {
				t.Errorf("Label = %q, want %q", r.Label, c.wantLbl)
			}
			// A pass is never hard; a hard verdict never passes.
			if r.Pass && r.Hard {
				t.Errorf("a passing result must not be hard")
			}
		})
	}
}

func TestClassifyGotText(t *testing.T) {
	r := Classify(StayAlive(Must), Outcome{Status: Closed, ErrorCode: 0xa, Detail: "remote=true"}, hexName)
	if !strings.Contains(r.Got, "close E0xa") || !strings.Contains(r.Got, "remote=true") {
		t.Errorf("Got = %q, want it to name the close code and detail", r.Got)
	}
	r = Classify(StayAlive(Must), Outcome{Status: Alive}, hexName)
	if r.Got != "alive" {
		t.Errorf("Got = %q, want %q", r.Got, "alive")
	}
}

// --- an end-to-end Run over an in-memory mock protocol ---

// mockConn is one connection to the mock endpoint: the bytes injected into it.
type mockConn struct{ frames [][]byte }

// mockHarness models a trivial endpoint whose state machine is:
//   - the first byte of a frame 0x01 is forbidden-in-this-state -> it closes
//     with code 5 (STREAM_STATE in the mock numbering);
//   - 0xff makes it crash;
//   - anything else (including no frame) leaves it alive.
//
// It demonstrates that Run drives the rule, injects via send, maps the
// endpoint's reaction to an Outcome, and tallies the verdicts — with no real
// network.
type mockHarness struct{}

func (mockHarness) Connect(ctx context.Context) (*mockConn, func(...[]byte), func() Outcome, error) {
	c := &mockConn{}
	send := func(fs ...[]byte) { c.frames = append(c.frames, fs...) }
	observe := func() Outcome {
		for _, f := range c.frames {
			if len(f) == 0 {
				continue
			}
			switch f[0] {
			case 0x01:
				return Outcome{Status: Closed, ErrorCode: 5, Detail: "mock"}
			case 0xff:
				return Outcome{Status: Crashed, Detail: "mock panic"}
			}
		}
		return Outcome{Status: Alive}
	}
	return c, send, observe, nil
}
func (mockHarness) Teardown(*mockConn)   {}
func (mockHarness) Name(c uint64) string { return hexName(c) }

func TestRunEndToEnd(t *testing.T) {
	rules := []Rule[*mockConn]{
		{ID: "M02", Ref: "mock 2", Text: "forbidden token closes with E0x5",
			Expect: Close(Must, hexName, 5),
			Run:    func(c *mockConn, send func(...[]byte)) { send([]byte{0x01}) }},
		{ID: "M01", Ref: "mock 1", Text: "benign token stays alive",
			Expect: StayAlive(Must),
			Run:    func(c *mockConn, send func(...[]byte)) { send([]byte{0x02}) }},
		{ID: "M03", Ref: "mock 3", Text: "forbidden token must close, but endpoint crashes",
			Expect: Close(Must, hexName, 5),
			Run:    func(c *mockConn, send func(...[]byte)) { send([]byte{0xff}) }},
		{ID: "M04", Ref: "mock 4", Text: "endpoint wrongly closes on a benign token (SHOULD stay up)",
			Expect: StayAlive(Should),
			Run:    func(c *mockConn, send func(...[]byte)) { send([]byte{0x01}) }},
	}

	sum := Run[*mockConn](context.Background(), mockHarness{}, rules, nil)

	if len(sum.Results) != 4 {
		t.Fatalf("got %d results, want 4", len(sum.Results))
	}
	// Results are returned in ID order.
	for i, want := range []string{"M01", "M02", "M03", "M04"} {
		if sum.Results[i].ID != want {
			t.Errorf("result %d id = %s, want %s", i, sum.Results[i].ID, want)
		}
	}
	// M01 passes; M02 passes; M03 is a hard crash; M04 is a soft SHOULD miss.
	byID := map[string]Result{}
	for _, rr := range sum.Results {
		byID[rr.ID] = rr.Result
	}
	if !byID["M01"].Pass || !byID["M02"].Pass {
		t.Errorf("M01/M02 should pass: %+v %+v", byID["M01"], byID["M02"])
	}
	if byID["M03"].Pass || !byID["M03"].Hard || byID["M03"].Label != "DIFF(crash)" {
		t.Errorf("M03 should be a hard crash: %+v", byID["M03"])
	}
	if byID["M04"].Pass || byID["M04"].Hard || byID["M04"].Label != "DIFF(SHOULD)" {
		t.Errorf("M04 should be a soft SHOULD deviation: %+v", byID["M04"])
	}
	// Only the crash counts against the run.
	if sum.Failures != 1 {
		t.Errorf("Failures = %d, want 1 (only the crash)", sum.Failures)
	}
}

func TestRunOnlyFilterAndDialError(t *testing.T) {
	rules := []Rule[*mockConn]{
		{ID: "M01", Expect: StayAlive(Must), Run: func(c *mockConn, s func(...[]byte)) {}},
		{ID: "M02", Expect: StayAlive(Must), Run: func(c *mockConn, s func(...[]byte)) {}},
	}
	sum := Run[*mockConn](context.Background(), mockHarness{}, rules, map[string]bool{"M02": true})
	if len(sum.Results) != 1 || sum.Results[0].ID != "M02" {
		t.Fatalf("only-filter: got %+v, want just M02", sum.Results)
	}

	// A harness whose Connect fails records a dial error and counts as a failure.
	sum = Run[*mockConn](context.Background(), failHarness{}, rules, nil)
	if sum.Failures != 2 {
		t.Errorf("dial failures = %d, want 2", sum.Failures)
	}
	if sum.Results[0].DialErr == nil {
		t.Errorf("want a dial error recorded")
	}
	if !strings.Contains(sum.Results[0].Format(), "ERROR  dial:") {
		t.Errorf("Format of a dial error = %q", sum.Results[0].Format())
	}
}

type failHarness struct{}

func (failHarness) Connect(context.Context) (*mockConn, func(...[]byte), func() Outcome, error) {
	return nil, nil, nil, fmt.Errorf("no route")
}
func (failHarness) Teardown(*mockConn)   {}
func (failHarness) Name(c uint64) string { return hexName(c) }

func TestFormatLine(t *testing.T) {
	rr := RuleResult{
		ID: "R01", Ref: "RFC 9000 19.16", Text: "RETIRE_CONNECTION_ID never issued",
		Result: Result{Pass: false, Hard: true, Label: "DIFF", Expected: "close PROTOCOL_VIOLATION", Got: "alive"},
	}
	line := rr.Format()
	for _, want := range []string{"R01", "DIFF", "expected", "close PROTOCOL_VIOLATION", "got", "alive", "RFC 9000 19.16"} {
		if !strings.Contains(line, want) {
			t.Errorf("Format() = %q, missing %q", line, want)
		}
	}
	// The note shows only on a hard DIFF.
	rr.Note = "accepted deviation"
	if !strings.Contains(rr.Format(), "note: accepted deviation") {
		t.Errorf("hard DIFF should show the note: %q", rr.Format())
	}
	rr.Result = Result{Pass: true, Label: "ok"}
	if strings.Contains(rr.Format(), "note:") {
		t.Errorf("a pass must not show the note: %q", rr.Format())
	}
}
