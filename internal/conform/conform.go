// Package conform is a protocol-agnostic engine for connection-level
// conformance rules: drive a live connection into some state, inject one
// forbidden or edge input, and check that the endpoint under test reacts the
// way the specification requires.
//
// It is the tested generalisation of the QUIC rule table in
// examples/quic-conformance, whose entries are each one RFC 9000 sentence
// ("this frame, in this state, MUST be answered with this connection error").
// The example is a separate Go module that builds against an external
// quic-go checkout, so it cannot import this package directly (Go forbids
// importing internal/ across modules); this package carries the reusable
// decision logic with its own tests, and a second protocol wires into it the
// same way the example's main loop does.
//
// The engine is deliberately defensive: it only observes how an endpoint
// terminates a connection. It holds no catalogue of attacks and sends no
// bytes of its own — a caller supplies both the rules (what to inject) and
// the transport (how to reach the endpoint). What it owns is the oracle:
// given what the endpoint did, did it conform?
package conform

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// Strength is the specification keyword that governs a rule. A deviation from
// a MUST is a hard failure; a deviation from a SHOULD or MAY is reported but
// is not, on its own, a conformance bug.
type Strength int

const (
	Must Strength = iota
	Should
	May
)

func (s Strength) String() string {
	switch s {
	case Must:
		return "MUST"
	case Should:
		return "SHOULD"
	case May:
		return "MAY"
	default:
		return fmt.Sprintf("Strength(%d)", int(s))
	}
}

// Status is what the endpoint did with the connection while and after a rule
// ran.
type Status int

const (
	// Alive: the connection was still up when the rule finished observing.
	Alive Status = iota
	// Closed: the endpoint closed the connection, with the code in Outcome.
	Closed
	// Crashed: the endpoint died, hung, or produced no well-formed close.
	// Always a failure, whatever a rule expected.
	Crashed
)

// Outcome is a caller's observation of one connection after a rule ran. The
// caller maps its transport's real termination (a QUIC transport error, a TCP
// reset, a process exit, a timeout) onto this shape; ErrorCode is meaningful
// only when Status is Closed.
type Outcome struct {
	Status    Status
	ErrorCode uint64
	// Detail is free text for the report (the peer's message, a frame type).
	Detail string
}

// kind distinguishes the three oracle shapes an Expectation can take.
type kind int

const (
	expClose    kind = iota // the endpoint must close with an accepted code
	expAlive                // the endpoint must keep the connection up
	expTolerate             // any reaction is fine except crash or a forbidden close
)

// Expectation states what a conforming endpoint must do in response to a rule.
// Build one with Close, CloseMatching, StayAlive or Tolerate.
type Expectation struct {
	kind      kind
	strength  Strength
	accept    func(code uint64) bool // expClose: codes that satisfy the rule
	forbidden func(code uint64) bool // expTolerate: closes that are never ok
	want      string                 // human description of the required reaction
}

// Close requires the endpoint to close the connection with one of codes. The
// first code names the expectation in reports.
func Close(strength Strength, name func(uint64) string, codes ...uint64) Expectation {
	set := make(map[uint64]bool, len(codes))
	for _, c := range codes {
		set[c] = true
	}
	want := "stay up"
	if len(codes) > 0 {
		parts := make([]string, len(codes))
		for i, c := range codes {
			parts[i] = name(c)
		}
		want = "close " + strings.Join(parts, "|")
	}
	return Expectation{
		kind:     expClose,
		strength: strength,
		accept:   func(c uint64) bool { return set[c] },
		want:     want,
	}
}

// CloseMatching requires the endpoint to close with any code the predicate
// accepts — for a contiguous range such as the QUIC TLS-alert space
// (0x100..0x1ff), where any member is equally correct. desc names it.
func CloseMatching(strength Strength, desc string, pred func(code uint64) bool) Expectation {
	return Expectation{kind: expClose, strength: strength, accept: pred, want: "close " + desc}
}

// StayAlive requires the endpoint to keep the connection up: the rule's input
// is legal and must be tolerated without a close.
func StayAlive(strength Strength) Expectation {
	return Expectation{kind: expAlive, strength: strength, want: "stay up"}
}

// Tolerate accepts any reaction except a crash or a close whose code the
// predicate marks forbidden. It models an open-ended fuzz oracle: an endpoint
// fed arbitrary input may legitimately stay up or close with a well-defined
// code, but must never crash or answer with an internal/undefined error.
func Tolerate(forbidden func(code uint64) bool, desc string) Expectation {
	return Expectation{kind: expTolerate, strength: Must, forbidden: forbidden, want: "tolerate (" + desc + ")"}
}

// Result is the engine's verdict on one rule.
type Result struct {
	Pass bool
	// Hard is true when the failure is a conformance bug on its own: a crash,
	// or a MUST-level deviation, or a forbidden close. A non-hard failure is a
	// SHOULD/MAY deviation worth reporting but not counted against the run.
	Hard     bool
	Label    string // "ok", "DIFF", "DIFF(SHOULD)", "DIFF(crash)", ...
	Expected string
	Got      string
}

// Classify is the oracle: given what a rule required and what the endpoint
// did, decide whether the endpoint conformed. It is pure and total.
func Classify(exp Expectation, got Outcome, name func(uint64) string) Result {
	gotStr := describe(got, name)
	deviate := func(hard bool, suffix string) Result {
		label := "DIFF"
		if suffix != "" {
			label = "DIFF(" + suffix + ")"
		} else if exp.strength != Must {
			label = "DIFF(" + exp.strength.String() + ")"
		}
		return Result{Pass: false, Hard: hard, Label: label, Expected: exp.want, Got: gotStr}
	}
	ok := func() Result {
		return Result{Pass: true, Hard: false, Label: "ok", Expected: exp.want, Got: gotStr}
	}

	// A crash fails every expectation, regardless of strength.
	if got.Status == Crashed {
		return deviate(true, "crash")
	}

	switch exp.kind {
	case expAlive:
		if got.Status == Alive {
			return ok()
		}
		return deviate(exp.strength == Must, "") // closed when it should have stayed up

	case expTolerate:
		if got.Status == Alive {
			return ok()
		}
		if exp.forbidden != nil && exp.forbidden(got.ErrorCode) {
			return deviate(true, "forbidden") // e.g. INTERNAL_ERROR or an undefined code
		}
		return ok() // closed with a well-defined code: acceptable

	default: // expClose
		if got.Status == Alive {
			return deviate(exp.strength == Must, "") // stayed up when it had to close
		}
		if exp.accept != nil && exp.accept(got.ErrorCode) {
			return ok()
		}
		return deviate(exp.strength == Must, "") // closed, but with the wrong code
	}
}

func describe(got Outcome, name func(uint64) string) string {
	switch got.Status {
	case Alive:
		return "alive"
	case Crashed:
		s := "crash"
		if got.Detail != "" {
			s += " " + got.Detail
		}
		return s
	default:
		s := "close " + name(got.ErrorCode)
		if got.Detail != "" {
			s += " " + got.Detail
		}
		return s
	}
}

// Rule is one specification sentence, parameterised by the caller's connection
// handle type C. Run drives the connection (opening streams, waiting) and
// injects raw bytes through send; Expect states the required reaction.
type Rule[C any] struct {
	ID     string
	Ref    string // specification reference, e.g. "RFC 9000 19.16"
	Text   string // the sentence under test
	Expect Expectation
	Note   string // a known, accepted deviation (shown only on a hard DIFF)
	Run    func(conn C, send func(frames ...[]byte))
}

// Harness is the transport a run drives: how to reach the endpoint, inject
// bytes, observe the outcome, and render a code for the report. C is the
// caller's connection handle (e.g. *quic.Conn).
type Harness[C any] interface {
	// Connect establishes one fresh connection for a single rule. send injects
	// raw protocol bytes; observe blocks until the connection ends or a bound
	// elapses and returns the Outcome. The caller owns all timing.
	Connect(ctx context.Context) (conn C, send func(frames ...[]byte), observe func() Outcome, err error)
	// Teardown releases a connection after its rule.
	Teardown(conn C)
	// Name renders an error code for the report.
	Name(code uint64) string
}

// RuleResult pairs a rule with its verdict (or the dial error that stopped it).
type RuleResult struct {
	ID      string
	Ref     string
	Text    string
	Note    string
	Result  Result
	DialErr error
}

// Summary is the outcome of a whole run.
type Summary struct {
	Results []RuleResult
	// Failures counts hard failures and dial errors — the exit-code total.
	Failures int
}

// Run executes each rule through the harness, in ID order, and classifies the
// outcome. A rule whose id is not in only (when only is non-empty) is skipped.
// ctx bounds each connection attempt.
func Run[C any](ctx context.Context, h Harness[C], rules []Rule[C], only map[string]bool) Summary {
	sorted := append([]Rule[C](nil), rules...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].ID < sorted[j].ID })

	var sum Summary
	for _, r := range sorted {
		if len(only) > 0 && !only[r.ID] {
			continue
		}
		conn, send, observe, err := h.Connect(ctx)
		if err != nil {
			sum.Results = append(sum.Results, RuleResult{ID: r.ID, Ref: r.Ref, Text: r.Text, Note: r.Note, DialErr: err})
			sum.Failures++
			continue
		}
		r.Run(conn, send)
		res := Classify(r.Expect, observe(), h.Name)
		if !res.Pass && res.Hard {
			sum.Failures++
		}
		sum.Results = append(sum.Results, RuleResult{ID: r.ID, Ref: r.Ref, Text: r.Text, Note: r.Note, Result: res})
		h.Teardown(conn)
	}
	return sum
}

// Format renders one result as a report line, matching the example harness's
// layout: id, label, expected, got, reference, the sentence, and any detail.
func (rr RuleResult) Format() string {
	if rr.DialErr != nil {
		return fmt.Sprintf("%s  ERROR  dial: %v", rr.ID, rr.DialErr)
	}
	line := fmt.Sprintf("%s  %-12s  expected %-26s got %-26s %-15s %s",
		rr.ID, rr.Result.Label, rr.Result.Expected, rr.Result.Got, rr.Ref, rr.Text)
	if rr.Note != "" && !rr.Result.Pass && rr.Result.Hard {
		line += "\n      note: " + rr.Note
	}
	return line
}
