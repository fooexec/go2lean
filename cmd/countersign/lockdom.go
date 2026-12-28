package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	llvmfe "github.com/fooexec/countersign/internal/frontend/llvm"
	"github.com/fooexec/countersign/internal/lockspec"
)

// lockdomQueryRE parses one -query entry: file:line[:field], as
// scripts/race-funnel.sh's own CANDIDATE lines give it.
var lockdomQueryRE = regexp.MustCompile(`^(.+):(\d+)(?::(\w+))?$`)

// cmdLockdom runs stage 2 of the race-candidate funnel (#397) on a single
// compiled file: for each -query file:line stage 1 flagged, the real
// control-flow graph says whether a lock is held on every path reaching
// it, which is the check that drops stage 1's false positives
// (internal/frontend/llvm.CheckWrites, internal/frontend/llvm/lockdom.go).
func cmdLockdom(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("lockdom", flag.ExitOnError)
	query := fs.String("query", "", "comma-separated file:line[:field] writes to check, as race-funnel.sh's CANDIDATE lines give them")
	cflags := fs.String("cflags", "", "flags for compiling a .c source standalone, comma- or space-separated (-Iinclude,-DX=1)")
	kbuild := fs.String("kbuild", "", "configured kernel build tree to compile the file through: name its .o target to make, then re-run kbuild's recorded command with -emit-llvm at -O0 -g (#395), instead of compiling the file standalone")
	spec := fs.String("spec", "", "a lock-discipline spec file (.locks, #410): check each rule on the files it names, instead of -query")
	scope := fs.String("scope", "", "with -spec: also check each rule on every .c file under this directory that names its struct (#411)")
	infer := fs.Bool("infer", false, "read lock disciplines off the .c files and directories given (#411): a field most paths reach under a lock, written somewhere without it; prints them as a .locks file")
	reads := fs.Bool("reads", false, "with -infer: a read without the lock deviates too (access rules)")
	minGuarded := fs.Int("min", 1, "with -infer: the fewest paths under the lock that make it a field's discipline")
	outFile := fs.String("o", "", "with -infer: write the .locks file here (its files relative to it) instead of standard output")
	fs.Parse(args)
	if !llvmfe.Available {
		return errors.New("this countersign was built without the LLVM frontend: rebuild with -tags llvm18 (or your LLVM version's tag)")
	}
	if *infer {
		if *spec != "" || *query != "" || fs.NArg() == 0 {
			return errors.New("lockdom: -infer takes .c files or directories, and no -spec or -query")
		}
		outDir := "."
		if *outFile != "" {
			outDir = filepath.Dir(*outFile)
		}
		infs, n, failed, err := inferLockSpecs(fs.Args(), *kbuild, splitFlags(*cflags), llvmfe.InferOptions{Reads: *reads, MinGuarded: *minGuarded}, outDir)
		if err != nil {
			return err
		}
		var rules []lockspec.Rule
		for _, inf := range infs {
			rules = append(rules, inf.Rule)
		}
		text := fmt.Sprintf("# Lock disciplines inferred by countersign lockdom -infer from %d files (#411):\n# candidates, each with the paths that break it; check with lockdom -spec.\n\n", n) + lockspec.Format(rules)
		for _, f := range failed {
			fmt.Fprintf(os.Stderr, "lockdom: skipped, did not build: %s\n", f)
		}
		if *outFile == "" {
			_, err := io.WriteString(out, text)
			return err
		}
		if err := os.WriteFile(*outFile, []byte(text), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(out, "lockdom: %d disciplines inferred from %d files (%d did not build), written to %s\n", len(rules), n, len(failed), *outFile)
		return nil
	}
	if *scope != "" && *spec == "" {
		return errors.New("lockdom: -scope goes with -spec")
	}
	if *spec != "" {
		if *query != "" || fs.NArg() != 0 {
			return errors.New("lockdom: -spec takes no -query and no file: the spec names its files")
		}
		results, err := checkLockSpecs(*spec, *kbuild, splitFlags(*cflags), *scope)
		if err != nil {
			return err
		}
		if n := printLockSpecs(results, out); n > 0 {
			return fmt.Errorf("lockdom: %d of %d specs violated", n, len(results))
		}
		return nil
	}
	if *query == "" {
		return errors.New("lockdom: want -query file:line[:field][,...], -spec file.locks or -infer")
	}
	if fs.NArg() != 1 {
		return errors.New("lockdom: want one .c, .ll or .bc file")
	}
	var queries []llvmfe.WriteQuery
	for _, q := range splitList(*query) {
		m := lockdomQueryRE.FindStringSubmatch(q)
		if m == nil {
			return fmt.Errorf("lockdom: bad -query %q, want file:line[:field]", q)
		}
		line, err := strconv.Atoi(m[2])
		if err != nil {
			return fmt.Errorf("lockdom: bad -query %q: %v", q, err)
		}
		queries = append(queries, llvmfe.WriteQuery{File: m[1], Line: line, Field: m[3]})
	}
	dir, err := os.MkdirTemp("", "countersign-lockdom-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	var bc, srcArg, srcTree string
	if *kbuild != "" {
		bc, srcArg, srcTree, err = kbuildCompile(fs.Arg(0), *kbuild, dir)
	} else {
		bc, err = llvmfe.Compile(fs.Arg(0), dir, splitFlags(*cflags)...)
		srcArg = fs.Arg(0)
	}
	if err != nil {
		return err
	}
	// CheckWrites keys a write by the file name in the IR's debug
	// information, so give it the path the compile actually recorded,
	// while reporting each verdict at the location the caller gave.
	aligned := append([]llvmfe.WriteQuery(nil), queries...)
	alignQueryFiles(aligned, srcArg, fs.Arg(0), srcTree)
	reports, err := llvmfe.CheckWrites(bc, aligned)
	if err != nil {
		return err
	}
	race := 0
	for i, q := range queries {
		r := &reports[i]
		loc := fmt.Sprintf("%s:%d", q.File, q.Line)
		switch {
		case !r.Found:
			fmt.Fprintf(out, "not-found %s\n", loc)
		case len(r.HeldLocks) == 0:
			race++
			fmt.Fprintf(out, "race %s %s\n", loc, r.Func)
		default:
			fmt.Fprintf(out, "held %s %s locks=%s\n", loc, r.Func, strings.Join(r.HeldLocks, ","))
		}
	}
	if race == 0 {
		return errors.New("lockdom: no query confirmed racing (every write held a lock or was not found)")
	}
	return nil
}

// alignQueryFiles rewrites each query's File to the path the compiled
// module's debug information names (srcArg) when that query names the
// same source file. Stage 1 prints a path relative to wherever spatch
// ran -- the tree root (drivers/net/x.c), a parent directory
// (linux/drivers/net/x.c), or an absolute one -- while an out-of-tree
// kbuild command names its source absolutely. Resolve the query from the
// caller's directory, then from the tree's source root, and compare the
// real paths: only the kbuild case needs the rewrite in practice, and a
// query for another file (where CheckWrites reports not-found anyway)
// is left alone.
func alignQueryFiles(queries []llvmfe.WriteQuery, srcArg, src, srcTree string) {
	srcAbs, err := sourceAbs(src, srcTree)
	if err != nil {
		return
	}
	srcReal := realPath(srcAbs)
	cwd, _ := os.Getwd()
	for i := range queries {
		cands := []string{queries[i].File}
		if !filepath.IsAbs(queries[i].File) {
			cands = append(cands, filepath.Join(cwd, queries[i].File))
			if srcTree != "" {
				cands = append(cands, filepath.Join(srcTree, queries[i].File))
			}
		}
		for _, c := range cands {
			abs, err := filepath.Abs(c)
			if err != nil {
				continue
			}
			if realPath(abs) == srcReal {
				queries[i].File = srcArg
				break
			}
		}
	}
}

// realPath is p with symlinks resolved when possible.
func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}
