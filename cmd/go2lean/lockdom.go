package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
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
	cflags := fs.String("cflags", "", "flags for compiling a .c source, comma-separated (-Iinclude,-DX=1)")
	fs.Parse(args)
	if !llvmfe.Available {
		return errors.New("this go2lean was built without the LLVM frontend: rebuild with -tags llvm18 (or your LLVM version's tag)")
	}
	if *query == "" {
		return errors.New("lockdom: want -query file:line[:field][,...]")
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
	bc, err := llvmfe.Compile(fs.Arg(0), dir, splitList(*cflags)...)
	if err != nil {
		return err
	}
	reports, err := llvmfe.CheckWrites(bc, queries)
	if err != nil {
		return err
	}
	byLoc := make(map[string]*llvmfe.LockDomReport, len(reports))
	for i := range reports {
		r := &reports[i]
		byLoc[fmt.Sprintf("%s:%d", r.File, r.Line)] = r
	}
	race := 0
	for _, q := range queries {
		r := byLoc[fmt.Sprintf("%s:%d", q.File, q.Line)]
		switch {
		case r == nil || !r.Found:
			fmt.Fprintf(out, "not-found %s:%d\n", q.File, q.Line)
		case len(r.HeldLocks) == 0:
			race++
			fmt.Fprintf(out, "race %s:%d %s\n", r.File, r.Line, r.Func)
		default:
			fmt.Fprintf(out, "held %s:%d %s locks=%s\n", r.File, r.Line, r.Func, strings.Join(r.HeldLocks, ","))
		}
	}
	if race == 0 {
		return errors.New("lockdom: no query confirmed racing (every write held a lock or was not found)")
	}
	return nil
}
