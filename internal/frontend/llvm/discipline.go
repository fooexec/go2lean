package llvm

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/fooexec/countersign/internal/lockspec"
)

// The accesses of a compiled file, and what is read from them: a rule's
// verdict (JudgeDisciplines, #410) and the rules the code itself suggests
// (InferDisciplines, #411). CollectAccesses (lockdom.go) does the LLVM
// part; this part needs none, so it is tested on plain data.

// FieldAccess is one load or store at a source line, in one copy of it
// (inlining makes one per caller), with the locks held on every path to it.
type FieldAccess struct {
	Refs  []FieldRef // the fields its bytes lie in, outermost first
	File  string
	Line  int
	Func  string // the source function
	Via   string // the function this copy was inlined into, when not Func
	Write bool
	// Reached is false in a block the entry does not reach: nothing is
	// known held there.
	Reached bool
	Held    []HeldLock
	// Unshared says the object is not yet shared, as far as this function
	// shows: "local" (a stack object) or "fresh" (returned by an
	// allocator in this function, written before it is published).
	// Inference leaves such accesses out; a rule still covers them.
	// "caller": every caller passes such an object (#415).
	Unshared string
	// Exposed: the function's callers are not all in the file (it is
	// external, or its address escapes), so nothing is known held at its
	// entry; in a function whose callers are all seen, Held has what
	// they all hold at the call (#415).
	Exposed bool
}

// HeldLock is one lock held at an access.
type HeldLock struct {
	Refs   []FieldRef // every field the lock's address lies in
	Global string     // the global it is in, if any
	// ID is the lock as a rule names it, for inference: the struct
	// member that is the lock (inet6_dev.mc_lock), or a global lock's
	// name; "" when neither is known.
	ID   string
	Name string // readable
}

// is says whether the held lock is a rule's lock.
func (h HeldLock) is(want lockspec.Lock) bool {
	if want.Global != "" {
		return h.Global == want.Global
	}
	return hasRef(h.Refs, want.Struct, want.Field)
}

// FileAccesses are the accesses of one compiled file.
type FileAccesses struct {
	// Path names the file: the source path the caller compiled, which an
	// inferred rule lists in its files.
	Path     string
	Accesses []FieldAccess
	structs  map[string]bool
	// pointees: the struct a pointer field points to, for the fields
	// accessed.
	pointees map[FieldRef]string
	// lockFields: the fields accessed whose type is a lock or an atomic.
	lockFields map[FieldRef]bool
	// components: the structs embedded by value in another struct.
	components map[string]bool
}

// HasStruct says whether the file's debug information describes a struct,
// union or typedef of that name.
func (f *FileAccesses) HasStruct(name string) bool { return f.structs[name] }

var verdictRank = map[string]int{Guarded: 0, WrongLock: 1, Unguarded: 2}

func hasRef(refs []FieldRef, s, f string) bool {
	for _, r := range refs {
		if r.Struct == s && r.Field == f {
			return true
		}
	}
	return false
}

type siteKey struct {
	file  string
	line  int
	write bool
}

// JudgeDisciplines answers each rule on the accesses of the files given:
// every access the rule covers, merged per source line over its copies
// (and over files, for a line of a shared header), the worst copy winning.
func JudgeDisciplines(rules []lockspec.Rule, files ...*FileAccesses) []DisciplineReport {
	reports := make([]DisciplineReport, len(rules))
	for i, rule := range rules {
		reports[i].Rule = rule
		merged := map[siteKey]*DisciplineAccess{}
		found := false
		for _, fa := range files {
			found = found || fa.HasStruct(rule.Struct)
			for _, a := range fa.Accesses {
				if a.Write && !rule.Writes() || !a.Write && !rule.Reads() || !hasRef(a.Refs, rule.Struct, rule.Field) || slices.Contains(rule.Except, a.Func) {
					continue
				}
				d := DisciplineAccess{File: a.File, Line: a.Line, Func: a.Func, Via: a.Via, Write: a.Write, Verdict: Unguarded}
				if a.Reached {
					for _, h := range a.Held {
						d.Held = append(d.Held, h.Name)
						if h.is(rule.Lock) {
							d.Verdict = Guarded
						}
					}
					sort.Strings(d.Held)
					if d.Verdict != Guarded && len(d.Held) > 0 {
						d.Verdict = WrongLock
					}
				}
				k := siteKey{a.File, a.Line, a.Write}
				if prev, ok := merged[k]; !ok || verdictRank[d.Verdict] > verdictRank[prev.Verdict] {
					merged[k] = &d
				}
			}
		}
		if !found {
			var names []string
			for _, fa := range files {
				names = append(names, fa.Path)
			}
			reports[i].Diagnostic = fmt.Sprintf("no struct %s in the debug information of %s", rule.Struct, strings.Join(names, ", "))
		}
		for _, d := range merged {
			reports[i].Accesses = append(reports[i].Accesses, *d)
		}
		sortAccesses(reports[i].Accesses)
	}
	return reports
}

func sortAccesses(as []DisciplineAccess) {
	sort.Slice(as, func(x, y int) bool {
		a, b := as[x], as[y]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return !a.Write && b.Write
	})
}

// InferOptions tune InferDisciplines.
type InferOptions struct {
	// Reads: a read without the lock deviates too (an "access" rule);
	// by default only a write does (a "write" rule), as lockless reads
	// of a locked field are common and often meant.
	Reads bool
	// MinGuarded is the fewest sites under the lock that make it the
	// field's discipline (default 1).
	MinGuarded int
}

// Inference is one rule the code suggests: most paths to a field hold a
// lock, a few do not.
type Inference struct {
	Rule    lockspec.Rule
	Guarded []DisciplineAccess // the sites under the lock: the evidence
	Deviant []DisciplineAccess // the sites the rule says are races
}

// lockishRE: a struct that is itself a lock (or a lock's insides). Its
// members are not fields a lock guards, and an address in one is the
// lock, not a field of the object holding it.
var lockishRE = regexp.MustCompile(`(?i)(lock|mutex|semaphore|^sem$|^atomic|refcount|^kref$)`)

func lockish(name string) bool { return lockishRE.MatchString(name) }

// InferDisciplines reads lock disciplines off the code, the way a race fix
// states one but with no fix: a field whose sites hold a lock (any access
// counts as evidence: a reader that locks says the field needs it) and
// some write that does not. Each field gets the lock held at most of its
// sites; the sites without it are the candidates. Sites are merged over
// inlined copies and files, a lock counting as held at a site only when
// every copy holds it. This finds by struct type what scripts/race-funnel.sh's
// stage 1 joins by field name within one file (#408), and in any shape: a
// writer that never locks, a counter bumped outside the lock, a setter that
// does not lock while the reader does.
func InferDisciplines(files []*FileAccesses, opts InferOptions) []Inference {
	if opts.MinGuarded < 1 {
		opts.MinGuarded = 1
	}
	// A copy is one function's instance of a field access: inlining
	// copies a helper into each caller, and each caller is a path with
	// its own locks, so each copy is one vote (a helper written once and
	// called with and without the lock is the commonest real shape).
	type copyAt struct {
		DisciplineAccess
		ids  map[string]bool
		path string // the file it was compiled in
	}
	type key struct {
		ref FieldRef
		siteKey
		file int    // which compiled file
		fn   string // the function the copy is in
	}
	copies := map[key]*copyAt{}
	lockIDs := map[string]bool{}
	pointee := map[FieldRef]string{}
	lockField := map[FieldRef]bool{}
	component := map[string]bool{}
	// seen: a site with a copy in a function whose callers are all in
	// the file; its copies in exposed functions are left out (#415).
	seen := map[key]bool{}
	var order []key
	for _, fa := range files {
		for c := range fa.components {
			component[c] = true
		}
	}
	for fi, fa := range files {
		for r, p := range fa.pointees {
			pointee[r] = p
		}
		for r := range fa.lockFields {
			lockField[r] = true
		}
		for _, a := range fa.Accesses {
			if !a.Reached || a.Unshared != "" {
				continue
			}
			ids := map[string]bool{}
			var held []string
			for _, h := range a.Held {
				held = append(held, h.Name)
				if h.ID != "" {
					ids[h.ID] = true
					lockIDs[h.ID] = true
				}
			}
			sort.Strings(held)
			fn := a.Via
			if fn == "" {
				fn = a.Func
			}
			for _, ref := range a.Refs {
				// A struct embedded in another (a list_head, an event
				// carried in a cell) is named through its owner: one
				// owner's lock is no discipline of the type.
				if lockish(ref.Struct) || component[ref.Struct] {
					continue
				}
				k := key{ref, siteKey{a.File, a.Line, a.Write}, fi, fn}
				if !a.Exposed {
					seen[key{ref: ref, siteKey: k.siteKey}] = true
				}
				c, ok := copies[k]
				if !ok {
					copies[k] = &copyAt{DisciplineAccess{File: a.File, Line: a.Line, Func: a.Func, Via: a.Via, Write: a.Write, Held: held, Exposed: a.Exposed}, ids, fa.Path}
					order = append(order, k)
					continue
				}
				// Two instructions of one line in one function: what both
				// hold.
				for id := range c.ids {
					if !ids[id] {
						delete(c.ids, id)
					}
				}
				if len(held) < len(c.Held) {
					c.Held = held
				}
			}
		}
	}
	byField := map[FieldRef][]*copyAt{}
	var fields []FieldRef
	for _, k := range order {
		if lockIDs[k.ref.String()] || lockField[k.ref] {
			continue // a lock, or an atomic: not a field a lock guards
		}
		// A function whose callers are not all seen, at a site also
		// reached from one whose callers are: its unknown entry says
		// nothing the seen paths do not.
		if copies[k].Exposed && seen[key{ref: k.ref, siteKey: k.siteKey}] {
			continue
		}
		if _, ok := byField[k.ref]; !ok {
			fields = append(fields, k.ref)
		}
		byField[k.ref] = append(byField[k.ref], copies[k])
	}
	var out []Inference
	type sig struct{ lock, guarded, deviant string }
	emitted := map[sig]bool{}
	for _, f := range fields {
		cs := byField[f]
		count := map[string]int{}
		for _, c := range cs {
			for id := range c.ids {
				count[id]++
			}
		}
		best := ""
		for id, n := range count {
			// Not the field itself, and not a lock the field leads to
			// (pwq->pool is read to reach pool.lock, under it or not).
			if id == f.String() || pointee[f] != "" && strings.HasPrefix(id, pointee[f]+".") {
				continue
			}
			if best == "" || n > count[best] || n == count[best] && betterLock(id, best, f) {
				best = id
			}
		}
		if best == "" || count[best] < opts.MinGuarded {
			continue
		}
		// A lock held on every path, readers' included, already orders
		// them all: the writer that lacks the commonest lock holds that
		// one instead (a reader under the field's lock and a writer under
		// another stay a candidate: they do race).
		covered := false
		for id := range count {
			covered = covered || count[id] == len(cs)
		}
		if covered {
			continue
		}
		var inf Inference
		in := map[string]bool{}
		deviant := map[siteKey]bool{}
		for _, c := range cs {
			switch {
			case c.ids[best]:
				g := c.DisciplineAccess
				g.Verdict = Guarded
				inf.Guarded = append(inf.Guarded, g)
			case c.Write || opts.Reads:
				k := siteKey{c.File, c.Line, c.Write}
				if deviant[k] {
					continue
				}
				deviant[k] = true
				d := c.DisciplineAccess
				d.Verdict = Unguarded
				if len(d.Held) > 0 {
					d.Verdict = WrongLock
				}
				inf.Deviant = append(inf.Deviant, d)
			default:
				continue
			}
			in[c.path] = true
		}
		if len(inf.Deviant) == 0 {
			continue
		}
		sortAccesses(inf.Guarded)
		sortAccesses(inf.Deviant)
		// The same sites under the same lock through another name of
		// the same bytes (a bitfield's neighbour, a union member, the
		// member enclosing a nested one): one rule is enough.
		sg := sig{best, siteList(inf.Guarded), siteList(inf.Deviant)}
		if emitted[sg] {
			continue
		}
		emitted[sg] = true
		kind := lockspec.Write
		if opts.Reads {
			kind = lockspec.Access
		}
		lock := lockspec.Lock{Global: best}
		if s, fl, ok := strings.Cut(best, "."); ok {
			lock = lockspec.Lock{Struct: s, Field: fl}
		}
		var names []string
		for p := range in {
			names = append(names, p)
		}
		sort.Strings(names)
		inf.Rule = lockspec.Rule{
			Name:   "Infer" + camel(f.Struct) + camel(f.Field),
			Kind:   kind,
			Struct: f.Struct,
			Field:  f.Field,
			Lock:   lock,
			Files:  names,
			Doc: fmt.Sprintf("inferred: %s under %s on %d of %d paths; not at %s",
				f, best, len(inf.Guarded), len(inf.Guarded)+len(inf.Deviant), siteList(firstN(inf.Deviant, 5))+more(len(inf.Deviant), 5)),
		}
		out = append(out, inf)
	}
	// A deviant path from a seen entry is a stronger candidate than one
	// in a function whose callers are not all shown (#415).
	strong := func(inf Inference) bool {
		for _, d := range inf.Deviant {
			if !d.Exposed {
				return true
			}
		}
		return false
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if sa, sb := strong(a), strong(b); sa != sb {
			return sa
		}
		ra := float64(len(a.Guarded)) / float64(len(a.Guarded)+len(a.Deviant))
		rb := float64(len(b.Guarded)) / float64(len(b.Guarded)+len(b.Deviant))
		if ra != rb {
			return ra > rb
		}
		if len(a.Guarded) != len(b.Guarded) {
			return len(a.Guarded) > len(b.Guarded)
		}
		return a.Rule.Name < b.Rule.Name
	})
	// Rule names are unique in a spec file.
	used := map[string]int{}
	for i := range out {
		n := out[i].Rule.Name
		if used[n]++; used[n] > 1 {
			out[i].Rule.Name = fmt.Sprintf("%s%d", n, used[n])
		}
	}
	return out
}

// betterLock breaks a tie between two locks held equally often at a
// field's sites: a lock of the field's own struct, then a struct member
// over a global, then by name.
func betterLock(a, b string, f FieldRef) bool {
	own := func(id string) bool { return strings.HasPrefix(id, f.Struct+".") }
	member := func(id string) bool { return strings.Contains(id, ".") }
	if own(a) != own(b) {
		return own(a)
	}
	if member(a) != member(b) {
		return member(a)
	}
	return a < b
}

func siteList(as []DisciplineAccess) string {
	var parts []string
	for _, a := range as {
		kind := "read"
		if a.Write {
			kind = "write"
		}
		where := a.Func
		if a.Via != "" {
			where += " via " + a.Via
		}
		if a.Exposed {
			where += ", callers not seen"
		}
		parts = append(parts, fmt.Sprintf("%s:%d (%s, %s)", a.File, a.Line, kind, where))
	}
	return strings.Join(parts, ", ")
}

func firstN(as []DisciplineAccess, n int) []DisciplineAccess {
	if len(as) > n {
		return as[:n]
	}
	return as
}

func more(have, shown int) string {
	if have > shown {
		return fmt.Sprintf(" and %d more", have-shown)
	}
	return ""
}

// camel makes a rule-name part of an identifier: mc_ifc_count, McIfcCount.
func camel(s string) string {
	var b strings.Builder
	up := true
	for _, r := range s {
		switch {
		case r == '_' || !unicode.IsLetter(r) && !unicode.IsDigit(r):
			up = true
		case up:
			b.WriteRune(unicode.ToUpper(r))
			up = false
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
