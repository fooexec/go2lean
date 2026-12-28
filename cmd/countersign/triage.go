package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fooexec/countersign/internal/mine"
)

// cmdTriage is #363, the #287 version sweep: fuzz the specs written for a
// candidate's fix at the revision before it and after it, and replay
// every distinct failure class #355 reports at the other revision, to
// tell a finding from the spec's own noise.
// countersign triage -candidates candidates.json -spec ./http3/x_test.go [module].
func cmdTriage(args []string) error {
	fs := flag.NewFlagSet("triage", flag.ExitOnError)
	cands := fs.String("candidates", "candidates.json", "the candidates countersign propose wrote")
	spec := fs.String("spec", "", "the spec file, in the package it checks; its specs name their candidate (\"candidate c001\") in their doc comments")
	out := fs.String("o", "triage.json", "write the results here (- for stdout)")
	scratch := fs.String("scratch", "", "directory for the worktrees (default: a temporary one)")
	fuzzTime := fs.Duration("fuzztime", 30*time.Second, "how long each spec is fuzzed per revision")
	fs.Parse(args)
	module := "."
	if fs.NArg() == 1 {
		module = fs.Arg(0)
	} else if fs.NArg() > 1 {
		return fmt.Errorf("triage: one module directory expected")
	}
	if *spec == "" {
		return fmt.Errorf("triage: -spec is required")
	}
	b, err := os.ReadFile(*cands)
	if err != nil {
		return err
	}
	var p mine.Proposal
	if err := json.Unmarshal(b, &p); err != nil {
		return fmt.Errorf("%s: %v", *cands, err)
	}
	absMod, err := filepath.Abs(module)
	if err != nil {
		return err
	}
	absSpec, err := filepath.Abs(*spec)
	if err != nil {
		return err
	}
	pkg, err := filepath.Rel(absMod, filepath.Dir(absSpec))
	if err != nil || strings.HasPrefix(pkg, "..") {
		return fmt.Errorf("triage: %s is not in module %s", *spec, module)
	}
	bin, err := os.Executable()
	if err != nil {
		return err
	}
	dir := *scratch
	if dir == "" {
		if dir, err = os.MkdirTemp("", "countersign-triage-wt-"); err != nil {
			return err
		}
		defer os.RemoveAll(dir)
	}
	trs, err := mine.Triage(absMod, pkg, absSpec, p.Candidates, bin, *fuzzTime, dir)
	findings, noise, regress, unknown := 0, 0, 0, 0
	for _, tr := range trs {
		mark := "clean"
		if !tr.Clean {
			mark = fmt.Sprintf("%d class(es)", len(tr.Classes))
		}
		fmt.Fprintf(os.Stderr, "%-6s %s %s: %s\n", mark, tr.Candidate, strings.Join(tr.Specs, ","), tr.Before+" -> "+tr.After)
		if tr.BeforeErr != "" {
			fmt.Fprintf(os.Stderr, "       before: %s\n", tr.BeforeErr)
		}
		if tr.AfterErr != "" {
			fmt.Fprintf(os.Stderr, "       after:  %s\n", tr.AfterErr)
		}
		for _, cv := range tr.Classes {
			fmt.Fprintf(os.Stderr, "       %-10s %s %s: before %s, after %s\n", cv.Verdict, cv.Spec, cv.Class, cv.Before, cv.After)
			if cv.Message != "" {
				fmt.Fprintf(os.Stderr, "                  %s\n", cv.Message)
			}
			switch cv.Verdict {
			case mine.TriageFinding:
				findings++
			case mine.TriageNoise:
				noise++
			case mine.TriageRegression:
				regress++
			default:
				unknown++
			}
		}
	}
	fmt.Fprintf(os.Stderr, "countersign triage: %d finding(s), %d noise, %d regression(s), %d unknown\n", findings, noise, regress, unknown)
	enc, _ := json.MarshalIndent(trs, "", "  ")
	enc = append(enc, '\n')
	if *out == "-" {
		os.Stdout.Write(enc)
	} else if werr := os.WriteFile(*out, enc, 0o644); werr != nil {
		return werr
	}
	return err
}
