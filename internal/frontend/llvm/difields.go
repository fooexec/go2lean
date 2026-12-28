package llvm

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/fooexec/countersign/internal/lockspec"
)

// Lock disciplines (#410): every access of a kind to a struct field holds
// the lock that guards it. CheckDisciplines (lockdom.go) answers a
// lockspec.Rule on a compiled file; these are the parts that need no LLVM:
// the report types and the reading of the module's debug information.

// FieldRef is one struct member an address lies in.
type FieldRef struct{ Struct, Field string }

func (f FieldRef) String() string { return f.Struct + "." + f.Field }

// Verdicts of one access under a rule.
const (
	Guarded   = "guarded"    // the rule's lock is held on every path
	WrongLock = "wrong-lock" // other locks are held, not the rule's
	Unguarded = "unguarded"  // no lock is held
)

// DisciplineAccess is one access (a load or a store at a source line) a
// rule covers, with the verdict merged over every copy inlining made of it:
// the worst copy wins, since each is a real path.
type DisciplineAccess struct {
	File string
	Line int
	Func string // the source function it is written in
	// Via is the function the worst copy was inlined into, when not Func:
	// the path that reaches the access without the lock.
	Via     string
	Write   bool
	Verdict string
	Held    []string // the locks held there, readable
	// Beyond: found only in a file the rule does not name (lockdom
	// -scope, #411): a site the fix's own files did not show.
	Beyond bool
	// Exposed: in a function whose callers the file does not all show
	// (#415).
	Exposed bool
}

// DisciplineReport is one rule's result on one compiled file.
type DisciplineReport struct {
	Rule     lockspec.Rule
	Accesses []DisciplineAccess
	// Diagnostic says why the rule could not apply (its struct is not in
	// the file's debug information).
	Diagnostic string
}

// Violations are the accesses not under the rule's lock.
func (r DisciplineReport) Violations() []DisciplineAccess {
	var v []DisciplineAccess
	for _, a := range r.Accesses {
		if a.Verdict != Guarded {
			v = append(v, a)
		}
	}
	return v
}

// diInfo is the debug information of a module, read from its text: struct
// layouts (member names, offsets, sizes and types) and where each function
// is defined. With opaque pointers and the inliner folding a field-0
// address into its base, the IR alone often cannot tell which field an
// address names; the layout can, given the struct and the byte offset.
type diInfo struct {
	nodes map[string]diNode
	lists map[string][]string
	// byName maps a struct, union or typedef name to its composite.
	byName map[string]string
	// display is the name a composite is known by: its own, or the first
	// typedef naming it (an anonymous struct behind a typedef).
	display map[string]string
	funcs   map[string][]diFunc // by file name, sorted by line
}

type diNode struct {
	kind string
	f    map[string]string
}

type diFunc struct {
	name string
	line int
}

var (
	diNodeRE = regexp.MustCompile(`^(![0-9]+)\s*=\s*(?:distinct\s+)?!([A-Za-z]+)\((.*)\)\s*$`)
	diListRE = regexp.MustCompile(`^(![0-9]+)\s*=\s*(?:distinct\s+)?!\{(.*)\}\s*$`)
)

func parseDI(text string) *diInfo {
	d := &diInfo{nodes: map[string]diNode{}, lists: map[string][]string{}, byName: map[string]string{}, display: map[string]string{}, funcs: map[string][]diFunc{}}
	for _, raw := range strings.Split(text, "\n") {
		if !strings.HasPrefix(raw, "!") {
			continue
		}
		line := strings.TrimSpace(raw)
		if m := diListRE.FindStringSubmatch(line); m != nil {
			var ids []string
			for _, p := range splitArgs(m[2]) {
				ids = append(ids, strings.TrimSpace(p))
			}
			d.lists[m[1]] = ids
			continue
		}
		m := diNodeRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		n := diNode{kind: m[2], f: map[string]string{}}
		for _, a := range splitArgs(m[3]) {
			k, v, ok := strings.Cut(a, ":")
			if !ok {
				continue
			}
			v = strings.TrimSpace(v)
			if uq, err := strconv.Unquote(v); err == nil {
				v = uq
			}
			n.f[strings.TrimSpace(k)] = v
		}
		d.nodes[m[1]] = n
	}
	for id, n := range d.nodes {
		switch {
		case n.kind == "DICompositeType" && isRecord(n) && n.f["name"] != "" && !strings.Contains(n.f["flags"], "DIFlagFwdDecl"):
			d.byName[n.f["name"]] = id
			d.display[id] = n.f["name"]
		case n.kind == "DISubprogram" && strings.Contains(n.f["spFlags"], "DISPFlagDefinition"):
			file := d.nodes[n.f["file"]].f["filename"]
			line, _ := strconv.Atoi(n.f["line"])
			d.funcs[file] = append(d.funcs[file], diFunc{n.f["name"], line})
		}
	}
	for _, n := range d.nodes {
		if n.kind != "DIDerivedType" || n.f["tag"] != "DW_TAG_typedef" || n.f["name"] == "" {
			continue
		}
		c := d.resolve(n.f["baseType"])
		if !isRecord(d.nodes[c]) {
			continue
		}
		if _, ok := d.byName[n.f["name"]]; !ok {
			d.byName[n.f["name"]] = c
		}
		if _, ok := d.display[c]; !ok {
			d.display[c] = n.f["name"]
		}
	}
	for f := range d.funcs {
		sort.Slice(d.funcs[f], func(i, j int) bool { return d.funcs[f][i].line < d.funcs[f][j].line })
	}
	return d
}

// splitArgs splits at the commas outside quotes and brackets.
func splitArgs(s string) []string {
	var out []string
	depth, start := 0, 0
	inq := false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case inq && c == '\\':
			i++
		case c == '"':
			inq = !inq
		case inq:
		case c == '(' || c == '{' || c == '[':
			depth++
		case c == ')' || c == '}' || c == ']':
			depth--
		case c == ',' && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if strings.TrimSpace(s[start:]) != "" {
		out = append(out, s[start:])
	}
	return out
}

func isRecord(n diNode) bool {
	return n.kind == "DICompositeType" && (n.f["tag"] == "DW_TAG_structure_type" || n.f["tag"] == "DW_TAG_union_type")
}

// resolve follows typedefs and qualifiers to the type they name.
func (d *diInfo) resolve(id string) string {
	for i := 0; i < 16; i++ {
		n, ok := d.nodes[id]
		if !ok || n.kind != "DIDerivedType" {
			return id
		}
		switch n.f["tag"] {
		case "DW_TAG_typedef", "DW_TAG_const_type", "DW_TAG_volatile_type", "DW_TAG_atomic_type", "DW_TAG_restrict_type":
			id = n.f["baseType"]
		default:
			return id
		}
	}
	return id
}

func (d *diInfo) num(n diNode, key string) int64 {
	v, _ := strconv.ParseInt(n.f[key], 10, 64)
	return v
}

// hasStruct says whether the debug information describes a struct, union
// or typedef of that name.
func (d *diInfo) hasStruct(name string) bool {
	_, ok := d.byName[name]
	return ok
}

// structOf maps an LLVM struct type name (struct.inet6_dev, union.u,
// struct.foo.12 for a renamed duplicate) to the debug name, or "".
func (d *diInfo) structOf(llvmName string) string {
	name := strings.TrimPrefix(strings.TrimPrefix(llvmName, "struct."), "union.")
	for name != "" {
		if d.hasStruct(name) {
			return name
		}
		i := strings.LastIndexByte(name, '.')
		if i < 0 {
			return ""
		}
		if _, err := strconv.Atoi(name[i+1:]); err != nil {
			return ""
		}
		name = name[:i]
	}
	return ""
}

// fieldsAt names every member, at every level of nesting, that the bytes
// [off, off+width) of a struct lie in: a write of a bitfield's storage
// unit names each bitfield in it, an address in a union each member.
func (d *diInfo) fieldsAt(structName string, off, width int64) []FieldRef {
	id, ok := d.byName[structName]
	if !ok {
		return nil
	}
	if width <= 0 {
		width = 1
	}
	return d.fieldsIn(d.resolve(id), off*8, width*8, 0)
}

func (d *diInfo) fieldsIn(id string, off, width int64, depth int) []FieldRef {
	n := d.nodes[id]
	if !isRecord(n) || depth > 8 {
		return nil
	}
	name := d.display[id]
	var out []FieldRef
	for _, mid := range d.lists[n.f["elements"]] {
		m := d.nodes[mid]
		if m.kind != "DIDerivedType" || m.f["tag"] != "DW_TAG_member" {
			continue
		}
		mo, ms := d.num(m, "offset"), d.num(m, "size")
		if ms == 0 || mo >= off+width || off >= mo+ms {
			continue
		}
		if mname := m.f["name"]; mname != "" && name != "" {
			out = append(out, FieldRef{name, mname})
		}
		rel := off - mo
		if rel < 0 {
			rel = 0
		}
		t := d.resolve(m.f["baseType"])
		if tn := d.nodes[t]; tn.kind == "DICompositeType" && tn.f["tag"] == "DW_TAG_array_type" {
			t = d.resolve(tn.f["baseType"])
			if es := d.num(d.nodes[t], "size"); es > 0 {
				rel %= es
			}
		}
		out = append(out, d.fieldsIn(t, rel, width, depth+1)...)
	}
	return out
}

// pointeeAt is the struct a pointer member at byte off of a struct points
// to, through nested members, or "".
func (d *diInfo) pointeeAt(structName string, off int64) string {
	id, ok := d.byName[structName]
	if !ok {
		return ""
	}
	return d.pointeeIn(d.resolve(id), off*8, 0)
}

func (d *diInfo) pointeeIn(id string, off int64, depth int) string {
	n := d.nodes[id]
	if !isRecord(n) || depth > 8 {
		return ""
	}
	for _, mid := range d.lists[n.f["elements"]] {
		m := d.nodes[mid]
		if m.kind != "DIDerivedType" || m.f["tag"] != "DW_TAG_member" {
			continue
		}
		mo, ms := d.num(m, "offset"), d.num(m, "size")
		if off < mo || off >= mo+ms {
			continue
		}
		t := d.resolve(m.f["baseType"])
		tn := d.nodes[t]
		if off == mo && tn.kind == "DIDerivedType" && tn.f["tag"] == "DW_TAG_pointer_type" {
			return d.display[d.resolve(tn.f["baseType"])]
		}
		if s := d.pointeeIn(t, off-mo, depth+1); s != "" {
			return s
		}
	}
	return ""
}

// funcAt is the function whose definition a source line of a file lies in:
// the last one starting at or before it. Inlining moves an access into its
// caller, but its line, and so this, stays the source function's.
func (d *diInfo) funcAt(file string, line int) string {
	fs := d.funcs[file]
	i := sort.Search(len(fs), func(i int) bool { return fs[i].line > line })
	if i == 0 {
		return ""
	}
	return fs[i-1].name
}

// lockAt is the member that is a lock at byte off of a struct: the
// outermost member there whose type (or a typedef on the way to it) is
// named like a lock. A lock call's argument points at the lock, often
// deeper (the inner mutex of a kernel spinlock_t, a wrapper's own field),
// and the rule names the member of the object that holds it.
func (d *diInfo) lockAt(structName string, off int64) (FieldRef, bool) {
	id, ok := d.byName[structName]
	if !ok {
		return FieldRef{}, false
	}
	return d.lockIn(d.resolve(id), off*8, 0)
}

func (d *diInfo) lockIn(id string, off int64, depth int) (FieldRef, bool) {
	n := d.nodes[id]
	if !isRecord(n) || depth > 8 {
		return FieldRef{}, false
	}
	name := d.display[id]
	for _, mid := range d.lists[n.f["elements"]] {
		m := d.nodes[mid]
		if m.kind != "DIDerivedType" || m.f["tag"] != "DW_TAG_member" {
			continue
		}
		mo, ms := d.num(m, "offset"), d.num(m, "size")
		if off < mo || off >= mo+ms {
			continue
		}
		if name != "" && m.f["name"] != "" && d.typeNamed(m.f["baseType"], lockish) {
			return FieldRef{name, m.f["name"]}, true
		}
		t, rel := d.resolve(m.f["baseType"]), off-mo
		if tn := d.nodes[t]; tn.kind == "DICompositeType" && tn.f["tag"] == "DW_TAG_array_type" {
			t = d.resolve(tn.f["baseType"])
			if es := d.num(d.nodes[t], "size"); es > 0 {
				rel %= es
			}
		}
		if r, ok := d.lockIn(t, rel, depth+1); ok {
			return r, true
		}
	}
	return FieldRef{}, false
}

// typeNamed says whether a type, or a typedef on the way to it, has a
// name pred accepts.
func (d *diInfo) typeNamed(id string, pred func(string) bool) bool {
	for i := 0; i < 16; i++ {
		n, ok := d.nodes[id]
		if !ok {
			return false
		}
		if name := n.f["name"]; name != "" && pred(name) {
			return true
		}
		if n.kind != "DIDerivedType" {
			return false
		}
		switch n.f["tag"] {
		case "DW_TAG_typedef", "DW_TAG_const_type", "DW_TAG_volatile_type", "DW_TAG_atomic_type":
			id = n.f["baseType"]
		default:
			return false
		}
	}
	return false
}

// structNames is every struct, union and typedef name described.
func (d *diInfo) structNames() map[string]bool {
	s := make(map[string]bool, len(d.byName))
	for n := range d.byName {
		s[n] = true
	}
	return s
}

// member is a struct's member of that name, at the top level.
func (d *diInfo) member(f FieldRef) (diNode, bool) {
	id, ok := d.byName[f.Struct]
	if !ok {
		return diNode{}, false
	}
	for _, mid := range d.lists[d.nodes[d.resolve(id)].f["elements"]] {
		if m := d.nodes[mid]; m.kind == "DIDerivedType" && m.f["tag"] == "DW_TAG_member" && m.f["name"] == f.Field {
			return m, true
		}
	}
	return diNode{}, false
}

// memberPointee is the struct a pointer member points to, or "".
func (d *diInfo) memberPointee(f FieldRef) string {
	m, ok := d.member(f)
	if !ok {
		return ""
	}
	if t := d.nodes[d.resolve(m.f["baseType"])]; t.kind == "DIDerivedType" && t.f["tag"] == "DW_TAG_pointer_type" {
		return d.display[d.resolve(t.f["baseType"])]
	}
	return ""
}

// varPointee is the struct a pointer variable (a DILocalVariable)
// points to, or "".
func (d *diInfo) varPointee(id string) string {
	n, ok := d.nodes[id]
	if !ok || n.kind != "DILocalVariable" {
		return ""
	}
	if t := d.nodes[d.resolve(n.f["type"])]; t.kind == "DIDerivedType" && t.f["tag"] == "DW_TAG_pointer_type" {
		return d.display[d.resolve(t.f["baseType"])]
	}
	return ""
}

// memberLockish says whether a member's type is named like a lock or an
// atomic: a field accessed through its own primitives, not guarded by
// another lock.
func (d *diInfo) memberLockish(f FieldRef) bool {
	m, ok := d.member(f)
	return ok && d.typeNamed(m.f["baseType"], lockish)
}

// ownLockRE: a member type that is a lock proper (not an atomic or a
// reference count): a struct with one is a unit of locking of its own.
var ownLockRE = regexp.MustCompile(`(?i)(lock_t$|^(raw_)?spinlock$|mutex(_t)?$|semaphore$)`)

// hasOwnLock says whether a record has a lock among its top-level
// members.
func (d *diInfo) hasOwnLock(id string) bool {
	for _, mid := range d.lists[d.nodes[id].f["elements"]] {
		if m := d.nodes[mid]; m.kind == "DIDerivedType" && m.f["tag"] == "DW_TAG_member" && d.typeNamed(m.f["baseType"], ownLockRE.MatchString) {
			return true
		}
	}
	return false
}

// components are the structs and unions embedded by value in another
// (a member of that type, or an array of it). A struct with a lock of
// its own is no component: it is a unit of locking wherever it sits (a
// port in a device's array of ports, with its own mutex).
func (d *diInfo) components() map[string]bool {
	out := map[string]bool{}
	for _, n := range d.nodes {
		if n.kind != "DIDerivedType" || n.f["tag"] != "DW_TAG_member" {
			continue
		}
		t := d.resolve(n.f["baseType"])
		if tn := d.nodes[t]; tn.kind == "DICompositeType" && tn.f["tag"] == "DW_TAG_array_type" {
			t = d.resolve(tn.f["baseType"])
		}
		if isRecord(d.nodes[t]) && !d.hasOwnLock(t) {
			if name := d.display[t]; name != "" {
				out[name] = true
			}
		}
	}
	return out
}
