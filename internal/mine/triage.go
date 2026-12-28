package mine

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/fooexec/countersign/internal/contract"
	"github.com/fooexec/countersign/internal/fuzzexport"
	"github.com/fooexec/countersign/internal/sandbox"
)

// Triage (#363, the #287 version sweep): the second half of the
// advisory-transfer loop. #355 (Run, in internal/fuzzexport) made a
// fuzzing run go on past a failure and report one counterexample per
// failure class instead of stopping at the first; nothing yet replays
// those classes across revisions. docs/eval/advisory-transfer.md (chi
// RedirectSlashes) showed why that matters: fuzzing the version before a
// fix found two classes, but `go test -fuzz` only reports the first it
// hits, and that one also failed on the fix (noise) — hiding the class
// that was the real transfer.
//
// Triage fuzzes the specs written for a candidate's fix at the revision
// before it and at the revision after it, and classifies every distinct
// failure class seen at either one by replaying it (no fuzzing, a single
// deterministic run) at the other revision:
//
//   - finding: violated before the fix, holds after it;
//   - noise: violated at both (the spec's own noise, or a defect still
//     present — read by hand; replay, not Triage, tells those apart);
//   - regression: holds before the fix, violated after it;
//   - unknown: the replay could not be judged at one of the revisions
//     (most often a build failure: a signature the fix changed).

const (
	TriageFinding    = "finding"
	TriageNoise      = "noise"
	TriageRegression = "regression"
	TriageUnknown    = "unknown"
)

// ClassVerdict is one failure class, found fuzzing one revision and
// replayed at both.
type ClassVerdict struct {
	Spec    string `json:"spec"`
	Class   string `json:"class"`
	Before  string `json:"before"` // "violated", "held" or "error"
	After   string `json:"after"`
	Verdict string `json:"verdict"`
	Message string `json:"message,omitempty"`
}

// TriageResult is Triage's result for one candidate.
type TriageResult struct {
	Candidate string         `json:"candidate"`
	Specs     []string       `json:"specs"`
	Before    string         `json:"before_rev"`
	After     string         `json:"after_rev"`
	Classes   []ClassVerdict `json:"classes"`
	// Clean: fuzzing found no failure class at either revision; not the
	// same as Calibration.Passed (that also wants one violated before
	// the fix).
	Clean bool `json:"clean"`
	// Before/AfterErr note a revision whose workspace could not be
	// populated (so nothing there could be fuzzed or replayed), and why.
	BeforeErr string `json:"before_build_err,omitempty"`
	AfterErr  string `json:"after_build_err,omitempty"`
}

// classFound is one violated result, with the spec it belongs to and its
// failing input's bytes (nil for a seed-corpus entry: r.Seed names it).
type classFound struct {
	spec   string
	result fuzzexport.Result
	corpus []byte
}

// Fuzzer fuzzes the named specs, installed under name as the spec file
// (src) in pkg at root (a worktree, or a module's own tree), for
// fuzzTime, and reports each one's distinct violated classes (#355);
// buildErr is "" on success, or why the revision could not be built
// (most often a signature the fix changed).
type Fuzzer func(root, pkg, name string, src []byte, specs []string, fuzzTime time.Duration) (found []classFound, buildErr string)

// Replayer replays a found class's input against specName's own
// property at root, with no fuzzing: status is "violated", "held" or
// "error".
type Replayer func(root, pkg, name string, src []byte, specName string, r fuzzexport.Result, corpus []byte) (status, message string)

// Triage runs TriageOne for each candidate in cs that has specs in
// specFile and a revision pair, with the real Fuzzer and Replayer (bin
// is a countersign binary, used to populate each revision's workspace, as
// Calibrate's GoRunner does). fuzzTime bounds how long each spec is
// fuzzed per revision (default 30s, as countersign fuzz).
func Triage(module, pkg, specFile string, cs []Candidate, bin string, fuzzTime time.Duration, scratch string) ([]TriageResult, error) {
	byCand, err := SpecsByCandidate(specFile)
	if err != nil {
		return nil, err
	}
	src, err := os.ReadFile(specFile)
	if err != nil {
		return nil, err
	}
	name := filepath.Base(specFile)
	if fuzzTime == 0 {
		fuzzTime = 30 * time.Second
	}
	lim := sandbox.Default
	lim.Wall = fuzzTime + 2*time.Minute
	fuzz, replay := GoFuzzer(bin, lim), GoReplayer(bin, lim)
	var out []TriageResult
	for _, c := range cs {
		specs := byCand[c.ID]
		if c.After == "" || len(specs) == 0 {
			continue
		}
		sort.Strings(specs)
		before := c.Before
		if before == "" {
			before = c.After + "^"
		}
		tr, err := TriageOne(module, pkg, name, src, specs, before, c.After, fuzz, replay, fuzzTime, filepath.Join(scratch, c.ID))
		if err != nil {
			return out, fmt.Errorf("triage %s: %w", c.ID, err)
		}
		tr.Candidate = c.ID
		out = append(out, tr)
	}
	return out, nil
}

// TriageOne triages the named specs over the revision pair (before,
// after): fuzz is run at each revision's own worktree, and replay
// settles every distinct class found at either one at the other.
func TriageOne(module, pkg, name string, src []byte, specs []string, before, after string, fuzz Fuzzer, replay Replayer, fuzzTime time.Duration, scratch string) (TriageResult, error) {
	tr := TriageResult{Specs: specs, Before: before, After: after}
	rootB, cleanupB, err := worktreeAt(module, pkg, name, src, before, scratch+"-before")
	if err != nil {
		return tr, fmt.Errorf("worktree at %s: %w", before, err)
	}
	defer cleanupB()
	rootA, cleanupA, err := worktreeAt(module, pkg, name, src, after, scratch+"-after")
	if err != nil {
		return tr, fmt.Errorf("worktree at %s: %w", after, err)
	}
	defer cleanupA()

	foundBefore, errB := fuzz(rootB, pkg, name, src, specs, fuzzTime)
	tr.BeforeErr = errB
	foundAfter, errA := fuzz(rootA, pkg, name, src, specs, fuzzTime)
	tr.AfterErr = errA

	seen := map[string]bool{}
	classify := func(cf classFound, foundAt string) {
		key := cf.spec + "\x00" + cf.result.Class
		if seen[key] {
			return
		}
		seen[key] = true
		var beforeOut, afterOut, beforeMsg, afterMsg string
		switch {
		case foundAt == "before":
			beforeOut, beforeMsg = "violated", cf.result.Message
		case errB != "":
			beforeOut, beforeMsg = "error", errB
		default:
			beforeOut, beforeMsg = replay(rootB, pkg, name, src, cf.spec, cf.result, cf.corpus)
		}
		switch {
		case foundAt == "after":
			afterOut, afterMsg = "violated", cf.result.Message
		case errA != "":
			afterOut, afterMsg = "error", errA
		default:
			afterOut, afterMsg = replay(rootA, pkg, name, src, cf.spec, cf.result, cf.corpus)
		}
		tr.Classes = append(tr.Classes, ClassVerdict{
			Spec: cf.spec, Class: cf.result.Class,
			Before: beforeOut, After: afterOut,
			Verdict: triageLabel(beforeOut, afterOut),
			Message: strings.TrimSpace(beforeMsg + "; " + afterMsg),
		})
	}
	for _, cf := range foundBefore {
		classify(cf, "before")
	}
	for _, cf := range foundAfter {
		classify(cf, "after")
	}
	sort.Slice(tr.Classes, func(i, j int) bool {
		if tr.Classes[i].Spec != tr.Classes[j].Spec {
			return tr.Classes[i].Spec < tr.Classes[j].Spec
		}
		return tr.Classes[i].Class < tr.Classes[j].Class
	})
	tr.Clean = len(tr.Classes) == 0
	return tr, nil
}

func triageLabel(before, after string) string {
	switch {
	case before == "violated" && after == "held":
		return TriageFinding
	case before == "violated" && after == "violated":
		return TriageNoise
	case before == "held" && after == "violated":
		return TriageRegression
	default:
		return TriageUnknown
	}
}

// worktreeAt checks rev out of module in a fresh worktree under wtDir and
// installs the spec file (name, src) in pkg there. It returns the
// worktree's root (a module root, for fuzzexport and countersign run) and a
// cleanup that removes it.
func worktreeAt(module, pkg, name string, src []byte, rev, wtDir string) (root string, cleanup func(), err error) {
	os.RemoveAll(wtDir)
	if out, err := exec.Command("git", "-C", module, "worktree", "add", "--detach", "--force", wtDir, rev).CombinedOutput(); err != nil {
		return "", nil, fmt.Errorf("git worktree add %s: %v: %s", rev, err, strings.TrimSpace(string(out)))
	}
	cleanup = func() {
		exec.Command("git", "-C", module, "worktree", "remove", "--force", wtDir).Run()
		os.RemoveAll(wtDir)
	}
	dir := filepath.Join(wtDir, pkg)
	if _, err := os.Stat(dir); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("no package %s at %s", pkg, rev)
	}
	if err := os.WriteFile(filepath.Join(dir, name), src, 0o644); err != nil {
		cleanup()
		return "", nil, err
	}
	return wtDir, cleanup, nil
}

// importPath is pkg's (a directory, relative to root) full Go import
// path at root: what fuzzexport's package argument, and a Target's
// Package field, actually hold.
func importPath(root, pkg string) (string, error) {
	cmd := exec.Command("go", "list", "-f", "{{.ImportPath}}", "./"+strings.TrimPrefix(pkg, "./"))
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go list %s: %v", pkg, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// populate runs countersign run (specs only, no proof) on pkg at root, into a
// fresh workspace, so its properties and targets can be read back; errs
// is "" on success, or why the run did not build (a signature the fix
// changed, most often).
func populate(bin, root, pkg string) (ws contract.Workspace, cleanup func(), errs string) {
	wsDir, err := os.MkdirTemp("", "countersign-triage-ws-")
	if err != nil {
		return contract.Workspace{}, func() {}, err.Error()
	}
	cleanup = func() { os.RemoveAll(wsDir) }
	ws = contract.Workspace{Root: wsDir}
	cmd := exec.Command(bin, "run", "-prove=false", "-specs-only", "-workspace", wsDir, "./"+strings.TrimPrefix(pkg, "./"))
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		return ws, cleanup, "countersign run: " + lastLines(string(out), 6)
	}
	return ws, cleanup, ""
}

// specDescriptor finds the property of pkg (a full import path) in ws
// whose spec, or whose sequence target, is named name (SpecsByCandidate's
// convention: unqualified, or qualified with a receiver or package, as
// Outcomes also matches), and the fuzzexport.Spec to export it.
func specDescriptor(ws contract.Workspace, pkg, name string) (fuzzexport.Spec, bool) {
	props, err := ws.Properties()
	if err != nil {
		return fuzzexport.Spec{}, false
	}
	for _, p := range props {
		t, err := ws.Target(p.Target)
		if err != nil || t.Package != pkg {
			continue
		}
		switch {
		case p.Kind == contract.KindPostcondition && p.Spec != nil && matchesSpecName(p.Spec.GoFunc, name):
			return fuzzexport.Spec{Property: p.ID, Kind: p.Kind, Spec: p.Spec.GoFunc, Target: t.Func}, true
		case p.Kind == contract.KindSequence && matchesSpecName(t.Func, name):
			return fuzzexport.Spec{Property: p.ID, Kind: p.Kind, Spec: t.Func}, true
		}
	}
	return fuzzexport.Spec{}, false
}

// matchesSpecName: full (a property's spec or target function, perhaps
// qualified by a receiver) names name, as Outcomes also matches.
func matchesSpecName(full, name string) bool {
	return full == name || strings.HasSuffix(full, "."+name)
}

// corpusBytes reads a violated result's failing input back from the
// workspace it was found in (nil when it is a seed-corpus entry, with no
// file: the input is in the generated source's f.Add calls).
func corpusBytes(ws contract.Workspace, r fuzzexport.Result) []byte {
	if r.Corpus == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(ws.Root, r.Corpus))
	if err != nil {
		return nil
	}
	return b
}

// GoFuzzer is Fuzzer for real: countersign run -specs-only (bin) populates a
// workspace at root, then fuzzexport.Run fuzzes each named spec in turn
// (one build each, so a spec no longer in the workspace is skipped
// instead of failing the others).
func GoFuzzer(bin string, lim sandbox.Limits) Fuzzer {
	return func(root, pkg, name string, src []byte, specs []string, fuzzTime time.Duration) ([]classFound, string) {
		imp, err := importPath(root, pkg)
		if err != nil {
			return nil, err.Error()
		}
		ws, cleanup, errs := populate(bin, root, pkg)
		defer cleanup()
		if errs != "" {
			return nil, errs
		}
		var found []classFound
		for _, s := range specs {
			desc, ok := specDescriptor(ws, imp, s)
			if !ok {
				continue
			}
			opts := fuzzexport.Options{FuzzTime: fuzzTime, Property: desc.Property, Overlay: map[string][]byte{name: src}}
			results, _, rerr := fuzzexport.Run(ws, root, imp, opts)
			if rerr != nil {
				continue
			}
			for _, r := range results {
				if r.Status == "violated" {
					found = append(found, classFound{spec: s, result: r, corpus: corpusBytes(ws, r)})
				}
			}
		}
		return found, ""
	}
}

// GoReplayer is Replayer for real: countersign run -specs-only (bin)
// populates a workspace at root to read specName's own property there,
// then fuzzexport.Replay runs the input once, no fuzzing.
func GoReplayer(bin string, lim sandbox.Limits) Replayer {
	return func(root, pkg, name string, src []byte, specName string, r fuzzexport.Result, corpus []byte) (string, string) {
		imp, err := importPath(root, pkg)
		if err != nil {
			return "error", err.Error()
		}
		ws, cleanup, errs := populate(bin, root, pkg)
		defer cleanup()
		if errs != "" {
			return "error", errs
		}
		desc, ok := specDescriptor(ws, imp, specName)
		if !ok {
			return "error", "the spec is not in the workspace at this revision (a build or signature change?)"
		}
		rr := r
		rr.Property = desc.Property
		status, message, rerr := fuzzexport.Replay(root, imp, map[string][]byte{name: src}, []fuzzexport.Spec{desc}, rr, corpus, lim)
		if rerr != nil {
			return "error", rerr.Error()
		}
		return status, message
	}
}
