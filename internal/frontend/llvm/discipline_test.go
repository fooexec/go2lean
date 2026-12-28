//go:build llvm15 || llvm16 || llvm17 || llvm18 || llvm19 || llvm20 || llvm21 || llvm22 || llvm23

package llvm

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fooexec/countersign/internal/lockspec"
	"tinygo.org/x/go-llvm"
)

// The five write-side KCSAN bugs of #406 (examples/llvm/race/kcsan): each
// lock discipline of kcsan.locks is violated at the line the upstream fix
// changed, and holds in the file's .fixed.c twin, with accesses found
// (a rule that matches nothing would hold vacuously).
func TestCheckDisciplinesKCSAN(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	dir := "../../../examples/llvm/race/kcsan"
	rules, err := lockspec.ParseFile(filepath.Join(dir, "kcsan.locks"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"SpecMcIfcCount":   "unguarded write ipv6_mc_ifc.c:32",
		"SpecPinCount":     "unguarded write perf_pin_count.c:31",
		"SpecQueueLocked":  "unguarded write seq_queue_owner.c:32",
		"SpecQueueOwner":   "unguarded write seq_queue_owner.c:33",
		"SpecRunningTimer": "unguarded write timer_running_timer.c:34",
		"SpecPwqStats":     "unguarded write workqueue_pwq_stats.c:37",
	}
	for _, rule := range rules {
		for _, fixed := range []bool{false, true} {
			src := filepath.Join(dir, rule.Files[0])
			if fixed {
				src = strings.TrimSuffix(src, ".c") + ".fixed.c"
			}
			bc, err := Compile(src, t.TempDir())
			if err != nil {
				t.Fatalf("%s: %v", src, err)
			}
			reps, err := CheckDisciplines(bc, []lockspec.Rule{rule})
			if err != nil {
				t.Fatalf("%s: %v", src, err)
			}
			rep := reps[0]
			var got []string
			for _, a := range rep.Violations() {
				kind := "read"
				if a.Write {
					kind = "write"
				}
				got = append(got, fmt.Sprintf("%s %s %s:%d", a.Verdict, kind, filepath.Base(a.File), a.Line))
			}
			t.Logf("%s fixed=%v: %d accesses, violations %v, diag %q", rule.Name, fixed, len(rep.Accesses), rep.Violations(), rep.Diagnostic)
			switch {
			case len(rep.Accesses) == 0:
				t.Errorf("%s on %s: no access found (%s)", rule.Name, src, rep.Diagnostic)
			case fixed && len(got) != 0:
				t.Errorf("%s on %s: violations %v, want none", rule.Name, src, got)
			case !fixed && strings.Join(got, "; ") != want[rule.Name]:
				t.Errorf("%s on %s: violations %v, want %s", rule.Name, src, got, want[rule.Name])
			}
		}
	}
}

// The lock is the rule's own: a write under another lock of the same
// struct is wrong-lock, not guarded (CheckWrites would call it held), and a
// global lock is matched by name.
func TestCheckDisciplinesLockIdentity(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "ident.c")
	code := `#include <pthread.h>
struct dev { pthread_mutex_t a; pthread_mutex_t b; int n; };
struct table { int n; } table;
pthread_mutex_t table_lock = PTHREAD_MUTEX_INITIALIZER;
void wrong(struct dev *x) { pthread_mutex_lock(&x->b); x->n = 1; pthread_mutex_unlock(&x->b); }
void right(struct dev *x) { pthread_mutex_lock(&x->a); x->n = 2; pthread_mutex_unlock(&x->a); }
void bare(struct dev *x) { x->n = 3; }
void global_ok(void) { pthread_mutex_lock(&table_lock); table.n++; pthread_mutex_unlock(&table_lock); }
struct ring { int slot[4]; int head; } ring;
void put(int i) { pthread_mutex_lock(&table_lock); ring.slot[i] = 1; pthread_mutex_unlock(&table_lock); }
void put_bad(int i) { ring.slot[i] = 2; }
void put_ptr(struct ring *r, int i) { r->slot[i] = 3; }
`
	if err := os.WriteFile(src, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	bc, err := Compile(src, dir)
	if err != nil {
		t.Fatal(err)
	}
	rules, err := lockspec.Parse([]byte(`SpecN: write dev.n guarded_by dev.a in ident.c
SpecTable: access table.n guarded_by table_lock in ident.c
SpecNoSuch: write nosuch.n guarded_by nosuch.l in ident.c
SpecRing: write ring.slot guarded_by table_lock in ident.c
`))
	if err != nil {
		t.Fatal(err)
	}
	reps, err := CheckDisciplines(bc, rules)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range reps[0].Accesses {
		got = append(got, fmt.Sprintf("%d:%s:%s:%s", a.Line, a.Func, a.Verdict, strings.Join(a.Held, ",")))
	}
	if want := "5:wrong:wrong-lock:dev.b 6:right:guarded:dev.a 7:bare:unguarded:"; strings.Join(got, " ") != want {
		t.Errorf("SpecN: got %v, want %s", got, want)
	}
	if v := reps[1].Violations(); len(reps[1].Accesses) != 2 || len(v) != 0 {
		t.Errorf("SpecTable: accesses %+v", reps[1].Accesses)
	}
	if len(reps[2].Accesses) != 0 || !strings.Contains(reps[2].Diagnostic, "no struct nosuch") {
		t.Errorf("SpecNoSuch: %+v", reps[2])
	}
	// A variable index into an array field, through a global (whose
	// field-0 address is the global itself) and through a pointer.
	got = nil
	for _, a := range reps[3].Accesses {
		got = append(got, fmt.Sprintf("%d:%s:%s", a.Line, a.Func, a.Verdict))
	}
	if want := "10:put:guarded 11:put_bad:unguarded 12:put_ptr:unguarded"; strings.Join(got, " ") != want {
		t.Errorf("SpecRing: got %v, want %s", got, want)
	}
}

// Inference (#411) reads the same disciplines off the buggy code alone,
// with no fix and no spec: every rule of kcsan.locks is inferred from its
// pre-fix file, with the racing line among the deviant sites, and in the
// fixed twin the only deviant left is main's initialisation, before any
// thread starts (#413).
func TestInferDisciplinesKCSAN(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	dir := "../../../examples/llvm/race/kcsan"
	rules, err := lockspec.ParseFile(filepath.Join(dir, "kcsan.locks"))
	if err != nil {
		t.Fatal(err)
	}
	racing := map[string]int{"SpecMcIfcCount": 32, "SpecPinCount": 31, "SpecQueueLocked": 32, "SpecQueueOwner": 33, "SpecRunningTimer": 34, "SpecPwqStats": 37}
	infer := func(src string) []Inference {
		bc, err := Compile(src, t.TempDir())
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		fa, err := CollectAccesses(bc)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		return InferDisciplines([]*FileAccesses{fa}, InferOptions{})
	}
	for _, rule := range rules {
		src := filepath.Join(dir, rule.Files[0])
		var found *Inference
		infs := infer(src)
		for i, inf := range infs {
			if inf.Rule.Target() == rule.Target() && inf.Rule.Lock == rule.Lock {
				found = &infs[i]
			}
		}
		if found == nil {
			t.Errorf("%s: %s guarded_by %s not inferred from %s", rule.Name, rule.Target(), rule.Lock, src)
			continue
		}
		hit := false
		for _, d := range found.Deviant {
			hit = hit || d.Write && d.Line == racing[rule.Name]
		}
		if !hit {
			t.Errorf("%s: racing line %d not among %s's deviants: %s", rule.Name, racing[rule.Name], found.Rule.Name, found.Rule.Doc)
		}
		for _, inf := range infer(strings.TrimSuffix(src, ".c") + ".fixed.c") {
			if inf.Rule.Target() != rule.Target() {
				continue
			}
			for _, d := range inf.Deviant {
				if d.Func != "main" {
					t.Errorf("%s fixed: deviant %s:%d in %s", rule.Name, filepath.Base(d.File), d.Line, d.Func)
				}
			}
		}
	}
}

// Callers the file shows (#415): a handler called through a local table
// under the dispatcher's lock holds it at entry, and fills the
// dispatcher's stack buffer (unshared); a recursive helper called under
// a lock holds it on every level; a handler whose address escapes to a
// registration call has an unknown entry (exposed).
func TestCollectAccessesCallers(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "callers.c")
	code := `#include <pthread.h>
struct node { struct node *next; };
struct dev { pthread_mutex_t lock; int n; int mode; int depth; struct node nd; };
struct out { int a; };
typedef int (*handler_t)(struct dev *, void *);
static int h_set(struct dev *d, void *arg) { d->n = 1; ((struct out *)arg)->a = 7; return 0; }
static int h_get(struct dev *d, void *arg) { ((struct out *)arg)->a = d->n; return 0; }
static const struct { int cmd; handler_t fn; } table[] = { {1, h_set}, {2, h_get} };
int dispatch(struct dev *d, int cmd) {
	struct out buf = {0};
	int r = -1;
	pthread_mutex_lock(&d->lock);
	for (unsigned i = 0; i < 2; i++)
		if (table[i].cmd == cmd) r = table[i].fn(d, &buf);
	pthread_mutex_unlock(&d->lock);
	return r + buf.a;
}
extern void register_handler(handler_t);
static int h_esc(struct dev *d, void *arg) { d->mode = 2; return 0; }
void init(void) { register_handler(h_esc); }
static void walk(struct dev *d, int k) { if (k > 0) { d->depth = k; walk(d, k - 1); } }
void walker(struct dev *d) { pthread_mutex_lock(&d->lock); walk(d, 3); d->nd.next = 0; pthread_mutex_unlock(&d->lock); }
struct port { pthread_mutex_t mutex; int enabled; };
struct hub { int n; struct port port[2]; };
void port_set(struct hub *h, int i) { pthread_mutex_lock(&h->port[i].mutex); h->port[i].enabled = 1; pthread_mutex_unlock(&h->port[i].mutex); }
void port_drop(struct hub *h) { h->port[0].enabled = 0; }
`
	if err := os.WriteFile(src, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	bc, err := Compile(src, dir)
	if err != nil {
		t.Fatal(err)
	}
	fa, err := CollectAccesses(bc)
	if err != nil {
		t.Fatal(err)
	}
	type summary struct {
		held     bool // dev.lock held
		exposed  bool
		unshared string
		n        int
	}
	got := map[string]*summary{}
	for _, a := range fa.Accesses {
		if !a.Write {
			continue
		}
		for _, ref := range a.Refs {
			s := got[ref.String()]
			if s == nil {
				s = &summary{held: true}
				got[ref.String()] = s
			}
			held := false
			for _, h := range a.Held {
				held = held || h.ID == "dev.lock"
			}
			s.held = s.held && held
			s.exposed = s.exposed || a.Exposed
			s.unshared = a.Unshared
			s.n++
		}
	}
	check := func(field string, held, exposed bool, unshared string) {
		t.Helper()
		s := got[field]
		if s == nil {
			t.Errorf("%s: no write found (got %v)", field, got)
			return
		}
		if s.held != held || s.exposed != exposed || s.unshared != unshared {
			t.Errorf("%s: held %v exposed %v unshared %q, want %v %v %q", field, s.held, s.exposed, s.unshared, held, exposed, unshared)
		}
	}
	check("dev.n", true, false, "")
	check("out.a", true, false, "caller")
	check("dev.mode", false, true, "")
	check("dev.depth", true, false, "")
	// node is embedded in dev: a component, which inference skips. port
	// sits in hub's array but has its own mutex: a unit of locking.
	if !fa.components["node"] || fa.components["dev"] || fa.components["port"] {
		t.Errorf("components %v", fa.components)
	}
}

// A lock that is its struct's first member, locked through a pointer
// loaded from a void * member (netdev_priv, a driver's private data):
// the address has no type of its own, so the lock is named from the
// source variable the pointer is bound to. Its callers' lock then
// carries into a helper they all call under it.
func TestCollectAccessesVoidPrivLock(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "voidpriv.c")
	code := `#include <pthread.h>
struct priv { pthread_mutex_t lock; int q; int r; };
struct netdev { void *p; };
static void __attribute__((noinline)) start(struct priv *pv) { pv->q = 1; }
static void lock_priv(struct netdev *d) { struct priv *pv = d->p; pthread_mutex_lock((pthread_mutex_t *)pv); start(pv); pthread_mutex_unlock((pthread_mutex_t *)pv); }
void xmit(struct netdev *d) { lock_priv(d); }
void other(struct netdev *d) { struct priv *pv = d->p; pthread_mutex_lock((pthread_mutex_t *)pv); pv->r = 2; pthread_mutex_unlock((pthread_mutex_t *)pv); }
`
	if err := os.WriteFile(src, []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	bc, err := Compile(src, dir)
	if err != nil {
		t.Fatal(err)
	}
	fa, err := CollectAccesses(bc)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]bool{}
	for _, a := range fa.Accesses {
		if !a.Write {
			continue
		}
		for _, ref := range a.Refs {
			ok := false
			for _, h := range a.Held {
				ok = ok || h.ID == "priv.lock"
			}
			held[ref.String()] = ok
		}
	}
	for _, f := range []string{"priv.q", "priv.r"} {
		if ok, found := held[f]; !found || !ok {
			t.Errorf("%s: found %v, held priv.lock %v (got %v)", f, found, ok, held)
		}
	}
}

// dbgVarsOf numbers a function's values as the printer does: every
// instruction's slot name is the name it prints with.
func TestDbgVarsSlotNames(t *testing.T) {
	for _, tool := range []string{"clang", "opt"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not found", tool)
		}
	}
	bc, err := Compile("../../../examples/llvm/race/kcsan/seq_queue_owner.c", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inlined, cleanup, err := inlineForAnalysis(bc)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	buf, err := llvm.NewMemoryBufferFromFile(inlined)
	if err != nil {
		t.Fatal(err)
	}
	ctx := llvm.NewContext()
	m, err := ctx.ParseIR(buf)
	if err != nil {
		t.Fatal(err)
	}
	r := &resolver{}
	n := 0
	for f := m.FirstFunction(); !f.IsNil(); f = llvm.NextFunction(f) {
		if f.IsDeclaration() {
			continue
		}
		vars := r.dbgVarsOf(f)
		for b := f.FirstBasicBlock(); !b.IsNil(); b = llvm.NextBasicBlock(b) {
			for in := b.FirstInstruction(); !in.IsNil(); in = llvm.NextInstruction(in) {
				name, ok := vars.slot[in]
				if !ok {
					continue
				}
				if text := strings.TrimSpace(in.String()); !strings.HasPrefix(text, name+" = ") {
					t.Fatalf("%s: slot %s, prints %q", f.Name(), name, text)
				}
				n++
			}
		}
	}
	if n == 0 {
		t.Fatal("no instruction named")
	}
}
