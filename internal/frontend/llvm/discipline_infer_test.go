package llvm

import (
	"strings"
	"testing"

	"github.com/fooexec/countersign/internal/lockspec"
)

func held(id string) HeldLock {
	s, f, _ := strings.Cut(id, ".")
	return HeldLock{Refs: []FieldRef{{s, f}}, ID: id, Name: id}
}

func acc(ref FieldRef, line int, fn, via string, write bool, locks ...string) FieldAccess {
	a := FieldAccess{Refs: []FieldRef{ref}, File: "d.c", Line: line, Func: fn, Via: via, Write: write, Reached: true}
	for _, l := range locks {
		a.Held = append(a.Held, held(l))
	}
	return a
}

func TestJudgeDisciplines(t *testing.T) {
	n := FieldRef{"dev", "n"}
	fa := &FileAccesses{Path: "d.c", structs: map[string]bool{"dev": true}, Accesses: []FieldAccess{
		acc(n, 10, "inc", "a", true, "dev.lock"),
		acc(n, 10, "inc", "b", true), // the same line, inlined without the lock
		acc(n, 20, "other", "", true, "dev.other"),
		acc(n, 30, "dev_init", "", true),
		acc(n, 40, "get", "", false),
	}}
	rules := []lockspec.Rule{
		{Name: "W", Kind: lockspec.Write, Struct: "dev", Field: "n", Lock: lockspec.Lock{Struct: "dev", Field: "lock"}, Except: []string{"dev_init"}},
		{Name: "R", Kind: lockspec.Read, Struct: "dev", Field: "n", Lock: lockspec.Lock{Struct: "dev", Field: "lock"}},
		{Name: "X", Kind: lockspec.Write, Struct: "nosuch", Field: "n", Lock: lockspec.Lock{Global: "g"}},
	}
	reps := JudgeDisciplines(rules, fa)
	var got []string
	for _, a := range reps[0].Accesses {
		got = append(got, a.Verdict+":"+a.Via)
	}
	if strings.Join(got, " ") != "unguarded:b wrong-lock:" {
		t.Errorf("W: %v", got)
	}
	if len(reps[1].Accesses) != 1 || reps[1].Accesses[0].Line != 40 {
		t.Errorf("R: %+v", reps[1].Accesses)
	}
	if !strings.Contains(reps[2].Diagnostic, "no struct nosuch") {
		t.Errorf("X: %q", reps[2].Diagnostic)
	}
}

func TestInferDisciplines(t *testing.T) {
	cnt, flags, lockF, owner := FieldRef{"dev", "cnt"}, FieldRef{"dev", "flags"}, FieldRef{"dev", "lock"}, FieldRef{"dev", "owner"}
	ref := FieldRef{"dev", "ref"}
	fa := &FileAccesses{Path: "d.c", pointees: map[FieldRef]string{owner: "pool"}, lockFields: map[FieldRef]bool{ref: true}, Accesses: []FieldAccess{
		// ref is an atomic: its own primitives, no lock's business.
		acc(ref, 5, "get", "", true, "dev.lock"),
		acc(ref, 6, "put", "", true),
		// cnt: a helper inlined under the lock twice and once without.
		acc(cnt, 10, "bump", "a", true, "dev.lock"),
		acc(cnt, 10, "bump", "b", true, "dev.lock"),
		acc(cnt, 10, "bump", "c", true),
		// A write into an object not yet shared is no deviant, and no
		// evidence either.
		func() FieldAccess { a := acc(cnt, 11, "cnt_new", "", true); a.Unshared = "fresh"; return a }(),
		func() FieldAccess {
			a := acc(cnt, 12, "on_stack", "", true, "dev.lock")
			a.Unshared = "local"
			return a
		}(),
		// flags: read under the lock, written without it.
		acc(flags, 20, "get", "", false, "dev.lock"),
		acc(flags, 21, "set", "", true, "g_lock"),
		// mode: mostly under dev.lock, but every access holds
		// dev.mutex, which orders them all: no rule.
		acc(FieldRef{"dev", "mode"}, 25, "a", "", true, "dev.lock", "dev.mutex"),
		acc(FieldRef{"dev", "mode"}, 26, "b", "", false, "dev.lock", "dev.mutex"),
		acc(FieldRef{"dev", "mode"}, 27, "c", "", true, "dev.mutex"),
		// lock: the lock's own bytes are never a guarded field.
		acc(lockF, 30, "init", "", true, "dev.lock"),
		// owner leads to pool.lock: reading it under that lock is no
		// evidence.
		acc(owner, 40, "f", "", false, "pool.lock"),
		acc(owner, 41, "g", "", true),
	}}
	infs := InferDisciplines([]*FileAccesses{fa}, InferOptions{})
	var got []string
	for _, inf := range infs {
		got = append(got, inf.Rule.String())
	}
	want := []string{
		"InferDevCnt: write dev.cnt guarded_by dev.lock in d.c",
		"InferDevFlags: write dev.flags guarded_by dev.lock in d.c",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if d := infs[0].Deviant; len(d) != 1 || d[0].Via != "c" || len(infs[0].Guarded) != 2 {
		t.Errorf("cnt: %+v", infs[0])
	}
	if d := infs[1].Deviant; len(d) != 1 || d[0].Verdict != WrongLock {
		t.Errorf("flags: %+v", infs[1])
	}
	if got := InferDisciplines([]*FileAccesses{fa}, InferOptions{MinGuarded: 3}); len(got) != 0 {
		t.Errorf("MinGuarded 3: %d rules", len(got))
	}
	// With reads, a read without the lock deviates too.
	fa.Accesses = append(fa.Accesses, acc(cnt, 50, "peek", "", false))
	infs = InferDisciplines([]*FileAccesses{fa}, InferOptions{Reads: true})
	if infs[0].Rule.Kind != lockspec.Access || len(infs[0].Deviant) != 2 {
		t.Errorf("reads: %+v", infs[0])
	}
}

// Callers (#415): an exposed copy of a line also reached from a seen
// entry adds nothing; a rule whose deviant comes from a seen entry ranks
// before one whose deviants all have unknown callers; a struct embedded
// by value in another is no unit of locking of its own.
func TestInferDisciplinesCallers(t *testing.T) {
	a, b, hd := FieldRef{"dev", "a"}, FieldRef{"dev", "b"}, FieldRef{"list_head", "next"}
	exposed := func(f FieldAccess) FieldAccess { f.Exposed = true; return f }
	fa := &FileAccesses{Path: "d.c", components: map[string]bool{"list_head": true}, Accesses: []FieldAccess{
		// b: the deviant's callers are unknown.
		acc(b, 5, "setb", "x", true, "dev.lock"),
		acc(b, 5, "setb", "y", true, "dev.lock"),
		exposed(acc(b, 6, "rawb", "", true)),
		// a: line 10 inlined into a locked caller whose callers are seen;
		// the exported function's own exposed copy is dropped; line 11
		// deviates from a seen entry.
		acc(a, 10, "seta", "caller", true, "dev.lock"),
		exposed(acc(a, 10, "seta", "", true)),
		acc(a, 12, "seta2", "", true, "dev.lock"),
		acc(a, 11, "rawa", "", true),
		// list_head: embedded, skipped.
		acc(hd, 20, "add", "", true, "dev.lock"),
		acc(hd, 21, "add", "", true, "dev.lock"),
		acc(hd, 22, "del", "", true),
	}}
	infs := InferDisciplines([]*FileAccesses{fa}, InferOptions{})
	var got []string
	for _, inf := range infs {
		got = append(got, inf.Rule.Struct+"."+inf.Rule.Field)
	}
	if strings.Join(got, " ") != "dev.a dev.b" {
		t.Fatalf("rules %v", got)
	}
	if d := infs[0].Deviant; len(d) != 1 || d[0].Line != 11 || d[0].Exposed {
		t.Errorf("a deviants: %+v", d)
	}
	if d := infs[1].Deviant; len(d) != 1 || !d[0].Exposed {
		t.Errorf("b deviants: %+v", d)
	}
	if !strings.Contains(infs[1].Rule.Doc, "callers not seen") {
		t.Errorf("b doc: %q", infs[1].Rule.Doc)
	}
}
