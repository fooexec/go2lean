package mine

import (
	"context"
	"strings"
	"testing"
)

type fakeLLM struct {
	answers []string
	prompts []string
}

func (f *fakeLLM) Complete(_ context.Context, system, user string) (string, error) {
	f.prompts = append(f.prompts, user)
	a := f.answers[0]
	if len(f.answers) > 1 {
		f.answers = f.answers[1:]
	}
	return a, nil
}

func TestPropose(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", "module example.com/frame\n")
	write(t, dir, "frame.go", pkgSrc)
	write(t, dir, "wire/wire.go", "// Package wire encodes frames.\npackage wire\n\ntype Enc struct{}\n\nfunc (e *Enc) Put(b []byte) {}\n")
	r := &Report{Module: "example.com/frame", Evidence: []Evidence{
		{Kind: KindCommit, Ref: "abc123", Title: "fix panic on an empty frame", Text: "diff", Paths: []string{"frame.go"}, Before: "p0", After: "abc123full"},
		{Kind: KindAdvisory, Ref: "GHSA-x", Title: "other impl crashes on short frames", Project: "crates.io:other"},
	}}
	llm := &fakeLLM{answers: []string{"Here:\n```json\n" + `[
 {"property":"Parse never panics, whatever the bytes","harm":"a peer crashes the server","oracle":"no panic","inputs":["empty frame","short length"],"kind":"security","priority":1,
  "targets":[{"package":"example.com/frame","func":"Parse"},{"package":".","func":"Nope"}],"evidence":["abc123","GHSA-x"]},
 {"property":"parse never panics, whatever the bytes ","kind":"security","priority":1,"targets":[{"package":".","func":"Parse"}],"evidence":["GHSA-x"]},
 {"property":"Put keeps order","kind":"correctness","priority":3,"targets":[{"package":"wire","func":"(*Enc).Put"}],"evidence":["GHSA-x"]},
 {"property":"Unknown","kind":"correctness","priority":2,"targets":[{"package":"wire","func":"Missing"}],"evidence":["GHSA-x"]}
]` + "\n```"}}
	p, err := Propose(context.Background(), llm, r, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Candidates) != 2 {
		t.Fatalf("want 2 candidates (one duplicate, one with no known target), got %+v", p.Candidates)
	}
	c := p.Candidates[0]
	if c.ID != "c001" || len(c.Targets) != 1 || c.Targets[0] != (Target{".", "Parse"}) || c.Before != "p0" || c.After != "abc123full" {
		t.Errorf("first candidate: %+v", c)
	}
	if p.Candidates[1].Targets[0] != (Target{"wire", "Enc.Put"}) || p.Candidates[1].After != "" {
		t.Errorf("second candidate: %+v", p.Candidates[1])
	}
	if len(p.Dropped) != 3 {
		t.Errorf("dropped: %v", p.Dropped)
	}
	// The prompt lists the commit's package's functions and, for the
	// advisory without files, the package index.
	pr := llm.prompts[0]
	for _, want := range []string{"package .: Ack, Parse, helper", "package wire: Package wire encodes frames.", "(an advisory of a similar project: crates.io:other)", "before p0, after abc123full"} {
		if !strings.Contains(pr, want) {
			t.Errorf("prompt lacks %q:\n%s", want, pr)
		}
	}
}

// TestProposeRanksOpenIssuesAboveFixes (#371): a candidate tied to an
// open, unfixed issue ranks ahead of one only tied to an already-fixed
// commit, at the same priority and kind.
func TestProposeRanksOpenIssuesAboveFixes(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", "module example.com/frame\n")
	write(t, dir, "frame.go", pkgSrc)
	r := &Report{Module: "example.com/frame", Evidence: []Evidence{
		{Kind: KindCommit, Ref: "abc123", Title: "fix panic on an empty frame", Text: "diff", Paths: []string{"frame.go"}, Before: "p0", After: "abc123full"},
		{Kind: KindIssue, Ref: "#9", Title: "Parse hangs on a truncated frame"},
	}}
	llm := &fakeLLM{answers: []string{"```json\n" + `[
 {"property":"Parse never panics on an empty frame","kind":"security","priority":1,"targets":[{"package":".","func":"Parse"}],"evidence":["abc123"]},
 {"property":"Parse never hangs on a truncated frame","kind":"security","priority":1,"targets":[{"package":".","func":"Parse"}],"evidence":["#9"]}
]` + "\n```"}}
	p, err := Propose(context.Background(), llm, r, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Candidates) != 2 {
		t.Fatalf("want 2 candidates, got %+v", p.Candidates)
	}
	if !strings.Contains(p.Candidates[0].Property, "truncated") || p.Candidates[0].After != "" {
		t.Errorf("first candidate should be the open-issue one, got %+v", p.Candidates[0])
	}
	if !strings.Contains(p.Candidates[1].Property, "empty frame") || p.Candidates[1].After == "" {
		t.Errorf("second candidate should be the fixed one, got %+v", p.Candidates[1])
	}
}

// TestProposePathNote (#371): a candidate whose target sits outside the
// paths its own evidence (a commit) names gets a Note, not dropped; one
// with no evidence paths to check (an advisory) or inside them does not;
// -siblings turns the check off, since a sibling's target is deliberately
// away from the fix's own files.
func TestProposePathNote(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", "module example.com/frame\n")
	write(t, dir, "frame.go", pkgSrc)
	write(t, dir, "wire/wire.go", "// Package wire encodes frames.\npackage wire\n\ntype Enc struct{}\n\nfunc (e *Enc) Put(b []byte) {}\n")
	r := &Report{Module: "example.com/frame", Evidence: []Evidence{
		{Kind: KindCommit, Ref: "abc123", Title: "fix panic on an empty frame", Text: "diff", Paths: []string{"frame.go"}, Before: "p0", After: "abc123full"},
		{Kind: KindAdvisory, Ref: "GHSA-x", Title: "other impl crashes on short frames", Project: "crates.io:other"},
	}}
	answer := `[
 {"property":"Parse never panics on an empty frame","kind":"security","priority":1,"targets":[{"package":".","func":"Parse"}],"evidence":["abc123"]},
 {"property":"Put drifted onto the wrong package","kind":"security","priority":1,"targets":[{"package":"wire","func":"(*Enc).Put"}],"evidence":["abc123"]},
 {"property":"an advisory-only candidate, nothing to check","kind":"security","priority":1,"targets":[{"package":"wire","func":"(*Enc).Put"}],"evidence":["GHSA-x"]}
]`
	llm := &fakeLLM{answers: []string{"```json\n" + answer + "\n```"}}
	p, err := Propose(context.Background(), llm, r, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Candidates) != 3 {
		t.Fatalf("want 3 candidates, got %+v", p.Candidates)
	}
	if len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "wire Enc.Put") || !strings.Contains(p.Notes[0], "[frame.go]") {
		t.Errorf("notes: %v", p.Notes)
	}
	// With -siblings, the same drifted target gets no note: it is meant
	// to be away from the fix's own files.
	llm = &fakeLLM{answers: []string{"```json\n" + answer + "\n```"}}
	p, err = ProposeWith(context.Background(), llm, r, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Notes) != 0 {
		t.Errorf("notes with -siblings: %v, want none", p.Notes)
	}
}

func TestProposeBadAnswer(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", "module example.com/frame\n")
	write(t, dir, "frame.go", pkgSrc)
	r := &Report{Module: "example.com/frame", Evidence: []Evidence{{Kind: KindDoc, Ref: "frame.go:1", Title: "x", Paths: []string{"frame.go"}}}}
	p, err := Propose(context.Background(), &fakeLLM{answers: []string{"I cannot help with that."}}, r, dir)
	if err != nil || len(p.Candidates) != 0 || len(p.Dropped) != 1 {
		t.Errorf("err %v, proposal %+v", err, p)
	}
}

func TestProposeRepairsGuessedTargets(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "go.mod", "module example.com/frame\n")
	write(t, dir, "frame.go", pkgSrc)
	r := &Report{Module: "example.com/frame", Evidence: []Evidence{{Kind: KindAdvisory, Ref: "GHSA-y", Title: "t", Project: "crates.io:other"}}}
	llm := &fakeLLM{answers: []string{
		`[{"property":"Parse rejects short frames","kind":"security","priority":1,"targets":[{"package":".","func":"ParseFrame"}],"evidence":["GHSA-y"]},
		  {"property":"elsewhere","kind":"security","priority":1,"targets":[{"package":"nope","func":"X"}],"evidence":["GHSA-y"]}]`,
		`[{"targets":[{"package":".","func":"Parse"}]}]`,
	}}
	p, err := Propose(context.Background(), llm, r, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Candidates) != 1 || p.Candidates[0].Targets[0] != (Target{".", "Parse"}) {
		t.Fatalf("candidates %+v, dropped %v", p.Candidates, p.Dropped)
	}
	if len(llm.prompts) != 2 || !strings.Contains(llm.prompts[1], "Guessed targets: . ParseFrame") || !strings.Contains(llm.prompts[1], "package .: Ack, Parse, helper") {
		t.Errorf("repair prompt: %v", llm.prompts)
	}
}

func TestGuidance(t *testing.T) {
	p := &Proposal{Candidates: []Candidate{
		{ID: "c001", Property: "P1", Harm: "H1", Oracle: "O1", Inputs: []string{"a", "b"}, Kind: "security", Priority: 1,
			Targets: []Target{{"http3", "requestFromHeaders"}, {".", "Conn.run"}}, Evidence: []string{"GHSA-x"}},
		{ID: "c002", Property: "P2", Kind: "correctness", Priority: 2, Targets: []Target{{".", "Conn.run"}}, Evidence: []string{"abc"}},
	}}
	g, cs := p.Guidance("http3", nil)
	if len(cs) != 1 || !strings.Contains(g, "### c001 (security, priority 1)") || !strings.Contains(g, "Functions: requestFromHeaders\n") ||
		!strings.Contains(g, "Input classes: a; b") || !strings.Contains(g, `"candidate <id>"`) || strings.Contains(g, "c002") {
		t.Errorf("guidance for http3:\n%s", g)
	}
	if _, cs := p.Guidance(".", []string{"c002"}); len(cs) != 1 || cs[0].ID != "c002" {
		t.Errorf("ids filter: %+v", cs)
	}
	if g, cs := p.Guidance("wire", nil); g != "" || cs != nil {
		t.Errorf("no candidate: %q", g)
	}
}

func TestEvidenceRef(t *testing.T) {
	by := map[string]Evidence{"#12": {}, "GHSA-aaaa-bbbb-cccc": {}, "RFC 9000 13.2": {}}
	for in, want := range map[string]string{
		"pr #12":                       "#12",
		"#12":                          "#12",
		"advisory GHSA-aaaa-bbbb-cccc": "GHSA-aaaa-bbbb-cccc",
		"rfc RFC 9000 13.2":            "RFC 9000 13.2",
		"issue #99":                    "issue #99", // not an item: kept as written
	} {
		if got := evidenceRef(in, by); got != want {
			t.Errorf("evidenceRef(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGuidanceShowsFix(t *testing.T) {
	p := &Proposal{Candidates: []Candidate{{ID: "c001", Property: "p", Targets: []Target{{"bgpd", "bgp_attr_nhc"}},
		Fix: "-if (length < tlv_length)\n+if (length < tlv_length + BGP_NHC_TLV_MIN_LEN)"}}}
	g, _ := p.Guidance("bgpd", nil)
	if !strings.Contains(g, "```diff") || !strings.Contains(g, "BGP_NHC_TLV_MIN_LEN") {
		t.Errorf("guidance:\n%s", g)
	}
	e := Evidence{Kind: KindAdvisory, Text: "Advisory CVE-1\n\nThe fix (abc):\ndiff --git a/x.c b/x.c\n-old\n+new"}
	if f := fixOf(e); !strings.HasPrefix(f, "diff --git") {
		t.Errorf("fixOf: %q", f)
	}
}

func TestSiblingsRule(t *testing.T) {
	if !strings.Contains(proposeSystem, fixRule) {
		t.Fatal("proposeSystem no longer states fixRule: -siblings would change nothing")
	}
	got := strings.Replace(proposeSystem, fixRule, siblingsRule, 1)
	if strings.Contains(got, fixRule) || !strings.Contains(got, "a defect the fix did not reach") {
		t.Error("siblings prompt does not swap the rule")
	}
}
