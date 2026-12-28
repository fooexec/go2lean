package fuzzexport

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/fooexec/countersign/internal/sandbox"
)

// Replay runs one violated Result's input against pkg's specs freshly
// built at root — no fuzzing, a single deterministic run — and reports
// whether it is violated there too (#363: a counterexample class found
// fuzzing one revision, replayed at another, for the version sweep the
// advisory-transfer loop needs). corpus is the failing input's bytes (nil
// for a seed-corpus entry: r.Seed names it, and the input is already in
// the generated source's f.Add calls).
//
// Replay writes corpus under pkg's testdata/fuzz/, as Go's fuzzer would,
// and removes it again: the package directory is left as it was.
func Replay(root, pkg string, overlay map[string][]byte, specs []Spec, r Result, corpus []byte, lim sandbox.Limits) (status, message string, err error) {
	if r.Status != "violated" {
		return "", "", fmt.Errorf("fuzzexport: Replay wants a violated result, got %q", r.Status)
	}
	if r.Seed == "" && corpus == nil {
		return "", "", fmt.Errorf("fuzzexport: Replay: %s has neither a seed name nor a corpus input", r.Property)
	}
	dir, err := pkgDir(root, pkg)
	if err != nil {
		return "", "", err
	}
	ov := map[string][]byte{}
	files := map[string][]byte{}
	for name, b := range overlay {
		ov[filepath.Join(dir, name)] = b
		files[name] = b
	}
	src, instrumented, targets, _, err := ExportAll(root, pkg, ov, specs)
	if err != nil {
		return "", "", err
	}
	var target *Target
	for i := range targets {
		if targets[i].Property == r.Property {
			target = &targets[i]
			break
		}
	}
	if target == nil {
		return "error", "the property is not exported at this revision (a signature change?)", nil
	}
	files[FileName] = []byte(src)
	for name, b := range instrumented {
		files[name] = b
	}
	selector := target.Fuzz
	if r.Seed != "" {
		selector += "/" + r.Seed
	} else {
		entry := filepath.Base(r.Corpus)
		p := filepath.Join(dir, "testdata", "fuzz", target.Fuzz, entry)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "", "", err
		}
		if err := os.WriteFile(p, corpus, 0o644); err != nil {
			return "", "", err
		}
		defer os.Remove(p)
		selector += "/" + entry
	}
	tmp, err := os.MkdirTemp("", "countersign-replay-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(tmp)
	bin := filepath.Join(tmp, "replay.test")
	stderr, exit, err := sandbox.BuildTest(root, pkg, dir, files, bin)
	if err != nil {
		return "", "", err
	}
	if exit != 0 {
		return "error", lastLines(stderr, 6), nil
	}
	stdout, stderrOut, exit, _, rerr := sandbox.RunCollect(bin, dir, []string{"-test.run=" + selector}, nil, lim, "")
	if rerr != nil {
		return "error", rerr.Error(), nil
	}
	out := stdout + stderrOut
	switch {
	case exit == 0:
		return "held", "", nil
	case reportRe.MatchString(out):
		return "violated", failureMessage(out), nil
	default:
		return "error", lastLines(out, 6), nil
	}
}
