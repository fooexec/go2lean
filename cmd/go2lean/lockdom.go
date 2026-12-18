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

	llvmfe "github.com/fooexec/go2lean/internal/frontend/llvm"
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
	cflags := fs.String("cflags", "", "flags for compiling a .c source standalone, comma-separated (-Iinclude,-DX=1)")
	kbuild := fs.String("kbuild", "", "configured kernel build tree to compile the file through: name its .o target to make, then re-run kbuild's recorded command with -emit-llvm at -O0 -g (#395), instead of compiling the file standalone")
	spec := fs.String("spec", "", "a lock-discipline spec file (.locks, #410): check each rule on the files it names, instead of -query")
	fs.Parse(args)
	if !llvmfe.Available {
		return errors.New("this go2lean was built without the LLVM frontend: rebuild with -tags llvm18 (or your LLVM version's tag)")
	}
	if *spec != "" {
		if *query != "" || fs.NArg() != 0 {
			return errors.New("lockdom: -spec takes no -query and no file: the spec names its files")
		}
		results, err := checkLockSpecs(*spec, *kbuild, splitList(*cflags))
		if err != nil {
			return err
		}
		if n := printLockSpecs(results, out); n > 0 {
			return fmt.Errorf("lockdom: %d of %d specs violated", n, len(results))
		}
		return nil
	}
	if *query == "" {
		return errors.New("lockdom: want -query file:line[:field][,...], or -spec file.locks")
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
	dir, err := os.MkdirTemp("", "go2lean-lockdom-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	var bc, srcArg, srcTree string
	if *kbuild != "" {
		bc, srcArg, srcTree, err = kbuildCompile(fs.Arg(0), *kbuild, dir)
	} else {
		bc, err = llvmfe.Compile(fs.Arg(0), dir, splitList(*cflags)...)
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
