// Package kharness writes the main() of a kernel driver model (#396): it
// reads the model's C source (clang's JSON AST), finds the entry points
// the kernel calls in other execution contexts -- the driver's probe and
// remove, the members of its file_operations, dev_pm_ops and other ops
// tables, and the callbacks it registers at run time (interrupt handlers,
// works, timers, tasklets) -- and writes a harness that includes the
// source and runs each entry on a thread of its own, against the shim of
// examples/llvm/race/lht_kernel.h. It is the half of a driver harness
// that is about recognising the kernel's registration idioms; arguments
// that need judgement (an ioctl command, a buffer's contents) are left
// at simple values the harness's reader can edit.
package kharness

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Options say what the harness runs.
type Options struct {
	// CFlags are the source's compilation flags (-I, -D).
	CFlags []string
	// Entries, when not empty, keeps only the entry functions named (the
	// probe and the remove always run).
	Entries []string
	// RaceTeardown runs the remove alongside the ops-table, sysfs and PM
	// entries too, not only alongside the file operations, interrupts and
	// deferred callbacks.
	RaceTeardown bool
	// NoTeardown leaves the remove out.
	NoTeardown bool
}

// Func is a function the source defines.
type Func struct {
	Name   string
	Ret    string // the return type, as written
	Params []Param
}

// Param is one parameter of a Func.
type Param struct {
	Name    string
	Type    string // as written
	Desugar string // with typedefs resolved
}

// Entry is one entry point of the harness.
type Entry struct {
	Kind  string // probe, remove, fops, pm, ops, irq, work, timer, hrtimer, tasklet
	Func  string
	Table string // the ops table's type (struct file_operations), or ""
	Field string // the member it fills (read), or ""
	// Via is the expression of the table entry that holds it (&my_fops),
	// for a parameter of the table's own type.
	Via string
}

// Model is what the generator found in a source.
type Model struct {
	Src     string
	Funcs   map[string]*Func
	Entries []Entry
	// Records maps each complete struct type to its members, in order.
	Records map[string][]field
	// Threads says whether the source includes lht.h (threads and locks);
	// Fire, Devres and Drain whether it has lht_kernel.h's
	// lht_irq_fire_all, lht_devres_release and lht_work_drain (a model
	// with kernel stubs of its own, or an older copy of the shim, may
	// lack them).
	Threads, Fire, Devres, Drain, HasMain, IRQ bool
}

type field struct {
	Name, Type string // Type desugared
}

// serialised lists the ops tables whose callbacks the kernel's subsystem
// calls under a lock of its own, one at a time per device: the harness
// takes a lock of its own around each of them.
var serialised = map[string]string{
	"struct rtc_class_ops":  "the RTC core's ops_lock",
	"struct v4l2_ctrl_ops":  "the control handler's lock",
	"struct watchdog_ops":   "the watchdog core's lock",
	"struct hwmon_ops":      "the hwmon core's lock (since 6.17)",
	"struct regulator_ops":  "the regulator's lock",
	"struct pwm_ops":        "the PWM chip's lock",
	"struct iio_buffer_ops": "the IIO buffer's lock",
}

// pmPairs are the dev_pm_ops members the PM thread runs, each suspend
// followed by its resume.
var pmPairs = [][2]string{
	{"prepare", "complete"},
	{"suspend", "resume"},
	{"suspend_late", "resume_early"},
	{"suspend_noirq", "resume_noirq"},
	{"freeze", "thaw"},
	{"poweroff", "restore"},
	{"runtime_suspend", "runtime_resume"},
}

// fopsSkip are the file_operations members that are no entry of their
// own: open and release bracket the others, and the rest only move the
// file position or duplicate another member.
var fopsSkip = map[string]bool{"open": true, "release": true, "llseek": true, "compat_ioctl": true, "owner": true}

// kindRank orders the entries by kind.
var kindRank = map[string]int{"probe": 0, "remove": 1, "fops": 2, "ops": 3, "pm": 4, "irq": 5, "work": 6, "timer": 7, "hrtimer": 8, "tasklet": 9}

// Analyse reads src and finds its entry points.
func Analyse(src string, opts Options) (*Model, error) {
	tu, err := parseAST(src, opts.CFlags)
	if err != nil {
		return nil, err
	}
	m := &Model{Src: src, Funcs: map[string]*Func{}, Records: map[string][]field{}}
	var tr fileTracker
	var tables []*node // the source's own variables with an initialiser
	seenDyn := map[string]bool{}
	addDyn := func(kind, fn string) {
		if fn == "" || seenDyn[fn] {
			return
		}
		seenDyn[fn] = true
		m.Entries = append(m.Entries, Entry{Kind: kind, Func: fn})
	}
	for _, d := range tu.Inner {
		tr.node(d)
		file := tr.cur
		for _, c := range d.Inner {
			tr.walk(c)
		}
		user := file != "" && !shimFile(file)
		switch d.Kind {
		case "RecordDecl":
			if d.CompleteDefinition && d.Name != "" && (d.TagUsed == "struct" || d.TagUsed == "") {
				var fs []field
				for _, c := range d.Inner {
					if c.Kind == "FieldDecl" {
						fs = append(fs, field{c.Name, c.Type.desugared()})
					}
				}
				m.Records["struct "+d.Name] = fs
			}
		case "FunctionDecl":
			switch d.Name {
			case "__lht_thread_create":
				m.Threads = true
			case "lht_irq_fire_all":
				m.Fire = true
			case "lht_devres_release":
				m.Devres = true
			case "lht_work_drain":
				m.Drain = true
			}
			if !user || !hasBody(d) {
				continue
			}
			if d.Name == "main" {
				m.HasMain = true
			}
			f := &Func{Name: d.Name, Ret: retType(d.Type.written())}
			for _, c := range d.Inner {
				if c.Kind == "ParmVarDecl" {
					f.Params = append(f.Params, Param{c.Name, c.Type.written(), c.Type.desugared()})
				}
			}
			m.Funcs[d.Name] = f
			visit(d, func(n *node) {
				switch n.Kind {
				case "CallExpr":
					if len(n.Inner) == 0 {
						return
					}
					switch callee := funcRef(n.Inner[0]); callee {
					case "request_threaded_irq":
						m.IRQ = true
						for _, a := range n.Inner[1:] {
							addDyn("irq", funcRef(a))
						}
					case "tasklet_init", "tasklet_setup":
						for _, a := range n.Inner[1:] {
							addDyn("tasklet", funcRef(a))
						}
					}
				case "BinaryOperator":
					if n.Opcode != "=" || len(n.Inner) != 2 {
						return
					}
					lhs := unwrap(n.Inner[0])
					fn := funcRef(n.Inner[1])
					if fn == "" || lhs.Kind != "MemberExpr" || len(lhs.Inner) != 1 {
						return
					}
					base := strings.TrimSuffix(strings.TrimSpace(unwrap(lhs.Inner[0]).Type.desugared()), "*")
					base = strings.TrimSpace(strings.TrimPrefix(base, "const "))
					switch {
					case lhs.Name == "func" && base == "struct work_struct":
						addDyn("work", fn)
					case lhs.Name == "function" && base == "struct timer_list":
						addDyn("timer", fn)
					case lhs.Name == "function" && base == "struct hrtimer":
						addDyn("hrtimer", fn)
					}
				}
			})
		case "VarDecl":
			if user && len(d.Inner) > 0 {
				tables = append(tables, d)
			}
		}
	}
	if !m.Threads {
		return nil, fmt.Errorf("%s: the source does not include the shim (examples/llvm/race/lht.h, or lht_kernel.h)", src)
	}
	m.IRQ = m.IRQ && m.Fire
	// The callbacks registered at run time are the source's own functions
	// (timer_setup() also registers a function of the shim).
	seen := map[string]bool{}
	var dyn []Entry
	for _, e := range m.Entries {
		if _, ok := m.Funcs[e.Func]; ok {
			seen[e.Func] = true
			dyn = append(dyn, e)
		}
	}
	m.Entries = dyn
	for _, v := range tables {
		init := v.Inner[len(v.Inner)-1]
		m.walkInit(init, recordType(v.Type.desugared()), v.Name, seen)
	}
	sort.SliceStable(m.Entries, func(i, j int) bool { return kindRank[m.Entries[i].Kind] < kindRank[m.Entries[j].Kind] })
	if len(opts.Entries) > 0 {
		keep := map[string]bool{}
		for _, e := range opts.Entries {
			keep[e] = true
		}
		var es []Entry
		for _, e := range m.Entries {
			if e.Kind == "probe" || e.Kind == "remove" || keep[e.Func] {
				es = append(es, e)
			}
		}
		m.Entries = es
	}
	return m, nil
}

// walkInit records the functions an initialiser of a variable of type
// typ puts in its members; path is the expression of the object.
func (m *Model) walkInit(init *node, typ, path string, seen map[string]bool) {
	init = unwrap(init)
	if init == nil || init.Kind != "InitListExpr" {
		return
	}
	if strings.HasSuffix(typ, "]") { // an array of tables
		elem := strings.TrimSpace(typ[:strings.LastIndex(typ, "[")])
		for i, c := range init.Inner {
			m.walkInit(c, elem, fmt.Sprintf("%s[%d]", path, i), seen)
		}
		return
	}
	fields, ok := m.Records[typ]
	if !ok {
		return
	}
	for i, c := range init.Inner {
		if i >= len(fields) {
			break
		}
		f := fields[i]
		if fn := funcRef(c); fn != "" {
			if _, defined := m.Funcs[fn]; !defined {
				continue
			}
			m.addTableEntry(typ, f.Name, fn, path, seen)
			continue
		}
		m.walkInit(c, recordType(f.Type), path+"."+f.Name, seen)
	}
}

func (m *Model) addTableEntry(typ, field, fn, path string, seen map[string]bool) {
	kind := ""
	switch {
	case strings.HasSuffix(typ, "_driver"):
		switch field {
		case "probe":
			kind = "probe"
		case "remove", "remove_new", "disconnect":
			kind = "remove"
		default:
			return
		}
	case typ == "struct dev_pm_ops":
		kind = "pm"
	case typ == "struct file_operations":
		kind = "fops"
	default:
		kind = "ops"
	}
	// open and release are kept (they bracket the file operations); the
	// PM thread pairs its members itself.
	if seen[fn] && kind != "pm" && !(kind == "fops" && (field == "open" || field == "release")) {
		return
	}
	seen[fn] = true
	m.Entries = append(m.Entries, Entry{Kind: kind, Func: fn, Table: typ, Field: field, Via: "&" + path})
}

func hasBody(d *node) bool {
	for _, c := range d.Inner {
		if c.Kind == "CompoundStmt" {
			return true
		}
	}
	return false
}

// retType is the return type of a function type "int (struct x *)".
func retType(fnType string) string {
	if i := strings.Index(fnType, "("); i > 0 {
		return strings.TrimSpace(fnType[:i])
	}
	return "int"
}

var quals = regexp.MustCompile(`\b(const|volatile|restrict|__restrict)\b`)

// recordType is the struct type of a variable's type, without qualifiers.
func recordType(t string) string {
	return strings.Join(strings.Fields(quals.ReplaceAllString(t, "")), " ")
}

// pointee returns the type a pointer type points to, or "" for a
// non-pointer or a pointer to a function.
func pointee(t string) string {
	t = strings.TrimSpace(t)
	t = strings.TrimSpace(quals.ReplaceAllString(t, ""))
	if !strings.HasSuffix(t, "*") || strings.Contains(t, "(*") {
		return ""
	}
	return strings.Join(strings.Fields(strings.TrimSuffix(t, "*")), " ")
}

// harness builds the text of the generated file.
type harness struct {
	m       *Model
	opts    Options
	decls   []string          // singletons
	objs    map[string]string // type -> singleton expression
	device  string            // the probe's device singleton, or ""
	devType string
	buf     bool // __lht_hx_buf is used
	blob    bool // __lht_hx_blob is used
}

func (h *harness) object(typ string) string {
	if e, ok := h.objs[typ]; ok {
		return e
	}
	// A member of the probe's device object stands for its own type (the
	// struct device inside a platform_device), so the device a callback
	// gets is the one probe set up.
	if h.device != "" {
		for _, f := range h.m.Records[h.devType] {
			if recordType(f.Type) == typ {
				e := "&" + h.device + "." + f.Name
				h.objs[typ] = e
				return e
			}
		}
	}
	name := fmt.Sprintf("__lht_hx_o%d", len(h.decls))
	h.decls = append(h.decls, fmt.Sprintf("static %s %s;", typ, name))
	h.objs[typ] = "&" + name
	return "&" + name
}

var intType = regexp.MustCompile(`^(unsigned |signed )?(char|short|int|long|long long|long int|unsigned|_Bool|bool)$|^(unsigned )?(long )?long( int)?$`)

// args are the arguments of a call to f from entry e.
func (h *harness) args(f *Func, e Entry) []string {
	var out []string
	afterBuf := false
	for _, p := range f.Params {
		pt := pointee(p.Desugar)
		written := strings.TrimSpace(p.Type)
		switch {
		case pt == "":
			d := recordType(p.Desugar)
			if strings.HasPrefix(d, "struct ") && !strings.Contains(d, "(") {
				out = append(out, "("+d+"){0}")
			} else if afterBuf && intType.MatchString(d) {
				out = append(out, "1")
			} else {
				out = append(out, "0")
			}
			afterBuf = false
			continue
		case pt == "char" || pt == "unsigned char" || pt == "signed char":
			out = append(out, "("+written+")__lht_hx_buf")
			h.buf = true
			afterBuf = true
			continue
		}
		afterBuf = false
		switch {
		case pt == "void" || strings.Contains(pt, "(") || strings.Contains(p.Type, "(unnamed") || strings.Contains(p.Type, "(anonymous"):
			out = append(out, "0")
		case e.Table != "" && pt == e.Table:
			out = append(out, e.Via)
		case strings.HasPrefix(pt, "struct "):
			if _, ok := h.m.Records[pt]; ok {
				out = append(out, h.object(pt))
			} else {
				out = append(out, "("+written+")(void *)__lht_hx_blob")
				h.blob = true
			}
		default:
			wpt := pointee(written)
			if wpt == "" {
				wpt = pt
			}
			out = append(out, h.object(wpt))
		}
	}
	return out
}

func call(f *Func, args []string) string {
	return f.Name + "(" + strings.Join(args, ", ") + ")"
}

func isInt(ret string) bool {
	r := recordType(ret)
	return intType.MatchString(r) || r == "ssize_t" || r == "irqreturn_t" || r == "vm_fault_t"
}

// Generate writes the harness: include is how it names the source in its
// #include.
func Generate(m *Model, opts Options, include string) (string, error) {
	if m.HasMain {
		return "", fmt.Errorf("%s: the source has a main() of its own", m.Src)
	}
	h := &harness{m: m, opts: opts, objs: map[string]string{}}
	byKind := map[string][]Entry{}
	for _, e := range m.Entries {
		byKind[e.Kind] = append(byKind[e.Kind], e)
	}
	var probe, remove *Func
	var probeE, removeE Entry
	if es := byKind["probe"]; len(es) > 0 {
		probeE, probe = es[0], m.Funcs[es[0].Func]
		if len(probe.Params) > 0 {
			if pt := pointee(probe.Params[0].Desugar); strings.HasPrefix(pt, "struct ") {
				if _, ok := m.Records[pt]; ok {
					h.devType = pt
					h.device = "__lht_hx_dev"
					h.objs[pt] = "&__lht_hx_dev"
				}
			}
		}
	}
	if es := byKind["remove"]; len(es) > 0 && !opts.NoTeardown {
		removeE, remove = es[0], m.Funcs[es[0].Func]
	}

	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	w("/* Generated by `leanhunter harness` (#396) from %s.\n", filepath.Base(m.Src))
	w(" * main() probes the device, runs each entry point of the driver's\n")
	w(" * tables on a thread of its own and unbinds the device (remove(), then\n")
	w(" * devres) on another; one more thread fires every requested interrupt\n")
	w(" * line (lht_irq_fire_all), from before the probe. Works, timers and\n")
	w(" * tasklets run when the code queues them. Arguments are fixed values:\n")
	w(" * edit them for the case at hand (an ioctl's command, a store's buffer).\n")
	w(" *\n")
	for _, e := range m.Entries {
		where := ""
		if e.Table != "" {
			where = fmt.Sprintf(" (%s.%s)", e.Table, e.Field)
		}
		w(" *   %-8s %s%s\n", e.Kind, e.Func, where)
	}
	w(" */\n")
	w("#include %q\n\n", include)

	type thread struct {
		name string
		body []string
		late bool // races with the teardown
	}
	var threads []thread
	var body strings.Builder
	locks := map[string]string{}
	lockOf := func(table string) string {
		if _, ok := serialised[table]; !ok {
			return ""
		}
		if l, ok := locks[table]; ok {
			return l
		}
		l := fmt.Sprintf("__lht_hx_mu%d", len(locks))
		locks[table] = l
		return l
	}
	var lockOrder []string

	// The file operations: one file, opened after the probe and released
	// at the end; each operation on a thread of its own.
	var open, release *Func
	var openE, releaseE Entry
	for _, e := range byKind["fops"] {
		switch e.Field {
		case "open":
			open, openE = m.Funcs[e.Func], e
		case "release":
			release, releaseE = m.Funcs[e.Func], e
		}
	}
	for _, e := range byKind["fops"] {
		if fopsSkip[e.Field] {
			continue
		}
		f := m.Funcs[e.Func]
		threads = append(threads, thread{name: e.Func, body: []string{"if (__lht_hx_opened)", "  " + call(f, h.args(f, e)) + ";"}, late: true})
	}
	// Ops tables and sysfs attributes.
	for _, e := range byKind["ops"] {
		f := m.Funcs[e.Func]
		c := call(f, h.args(f, e)) + ";"
		if l := lockOf(e.Table); l != "" {
			if !contains(lockOrder, l) {
				lockOrder = append(lockOrder, l)
			}
			threads = append(threads, thread{name: e.Func, body: []string{"lht_mutex_lock(&" + l + ");", c, "lht_mutex_unlock(&" + l + ");"}, late: opts.RaceTeardown})
		} else {
			threads = append(threads, thread{name: e.Func, body: []string{c}, late: opts.RaceTeardown})
		}
	}
	// Power management: one thread runs each suspend and then its resume.
	if es := byKind["pm"]; len(es) > 0 {
		set := map[string]Entry{}
		for _, e := range es {
			set[e.Field] = e
		}
		done := map[string]bool{}
		var pm []string
		for _, p := range pmPairs {
			s, okS := set[p[0]]
			r, okR := set[p[1]]
			key := s.Func + "/" + r.Func
			if (!okS && !okR) || done[key] {
				continue
			}
			done[key] = true
			switch {
			case okS && okR:
				fs, fr := m.Funcs[s.Func], m.Funcs[r.Func]
				if isInt(fs.Ret) {
					pm = append(pm, "if ("+call(fs, h.args(fs, s))+" == 0)", "  "+call(fr, h.args(fr, r))+";")
				} else {
					pm = append(pm, call(fs, h.args(fs, s))+";", call(fr, h.args(fr, r))+";")
				}
			case okS:
				fs := m.Funcs[s.Func]
				pm = append(pm, call(fs, h.args(fs, s))+";")
			default:
				fr := m.Funcs[r.Func]
				pm = append(pm, call(fr, h.args(fr, r))+";")
			}
		}
		threads = append(threads, thread{name: "pm", body: pm, late: opts.RaceTeardown})
	}

	// Thread functions.
	for i := range threads {
		t := &threads[i]
		t.name = fmt.Sprintf("__lht_hx_t%d_%s", i, t.name)
		fmt.Fprintf(&body, "static void *%s(void *__lht_hx_arg) {\n  (void)__lht_hx_arg;\n", t.name)
		for _, l := range t.body {
			fmt.Fprintf(&body, "  %s\n", l)
		}
		body.WriteString("  return 0;\n}\n")
	}
	if m.IRQ {
		body.WriteString("static void *__lht_hx_irq(void *__lht_hx_arg) {\n  (void)__lht_hx_arg;\n  lht_irq_fire_all();\n  return 0;\n}\n")
	}
	teardown := remove != nil || m.Devres
	if teardown {
		body.WriteString("static void *__lht_hx_teardown(void *__lht_hx_arg) {\n  (void)__lht_hx_arg;\n")
		if remove != nil {
			fmt.Fprintf(&body, "  %s;\n", call(remove, h.args(remove, removeE)))
		}
		if m.Devres {
			body.WriteString("  lht_devres_release();\n")
		}
		body.WriteString("  return 0;\n}\n")
	}

	// main.
	var mb strings.Builder
	mw := func(format string, a ...any) { fmt.Fprintf(&mb, "  "+format+"\n", a...) }
	mb.WriteString("int main(void) {\n")
	if len(threads) > 0 {
		mw("lht_thread_t __lht_hx_th[%d];", len(threads))
	}
	if m.IRQ {
		mw("lht_thread_t __lht_hx_irq_th;")
	}
	if teardown {
		mw("lht_thread_t __lht_hx_down_th;")
	}
	for _, l := range lockOrder {
		mw("lht_mutex_init(&%s);", l)
	}
	if m.IRQ {
		mw("lht_thread_create(&__lht_hx_irq_th, __lht_hx_irq, 0); /* the device: any time from now */")
	}
	if probe != nil {
		c := call(probe, h.args(probe, probeE))
		if isInt(probe.Ret) {
			mw("if (%s != 0) { /* probe failed */", c)
			if m.Devres {
				mw("  lht_devres_release();")
			}
			if m.IRQ {
				mw("  lht_thread_join(&__lht_hx_irq_th);")
			}
			if m.Drain {
				mw("  lht_work_drain();")
			}
			mw("  return 0;")
			mw("}")
		} else {
			mw("%s;", c)
		}
	}
	if open != nil {
		c := call(open, h.args(open, openE))
		if isInt(open.Ret) {
			mw("__lht_hx_opened = %s == 0;", c)
		} else {
			mw("%s;", c)
			mw("__lht_hx_opened = 1;")
		}
	} else if len(byKind["fops"]) > 0 {
		mw("__lht_hx_opened = 1;")
	}
	for i, t := range threads {
		mw("lht_thread_create(&__lht_hx_th[%d], %s, 0);", i, t.name)
	}
	for i, t := range threads {
		if !t.late {
			mw("lht_thread_join(&__lht_hx_th[%d]);", i)
		}
	}
	if teardown {
		mw("lht_thread_create(&__lht_hx_down_th, __lht_hx_teardown, 0); /* unbind */")
	}
	for i, t := range threads {
		if t.late {
			mw("lht_thread_join(&__lht_hx_th[%d]);", i)
		}
	}
	if teardown {
		mw("lht_thread_join(&__lht_hx_down_th);")
	}
	if m.IRQ {
		mw("lht_thread_join(&__lht_hx_irq_th);")
	}
	if m.Drain {
		mw("lht_work_drain(); /* works, timers and tasklets still queued */")
	}
	if release != nil {
		mw("if (__lht_hx_opened)")
		mw("  %s; /* the last close, after the unbind */", call(release, h.args(release, releaseE)))
	}
	mw("return 0;")
	mb.WriteString("}\n")

	if h.buf {
		b.WriteString("static char __lht_hx_buf[64] = \"1\";\n")
	}
	if h.blob {
		b.WriteString("static unsigned char __lht_hx_blob[256] __attribute__((aligned(16)));\n")
	}
	if h.devType != "" {
		fmt.Fprintf(&b, "static %s __lht_hx_dev;\n", h.devType)
	}
	for _, d := range h.decls {
		b.WriteString(d + "\n")
	}
	if len(byKind["fops"]) > 0 {
		b.WriteString("static int __lht_hx_opened;\n")
	}
	ls := make([]string, 0, len(locks))
	for t, l := range locks {
		ls = append(ls, fmt.Sprintf("static lht_mutex_t %s; /* %s: %s */", l, t, serialised[t]))
	}
	sort.Strings(ls)
	for _, l := range ls {
		b.WriteString(l + "\n")
	}
	b.WriteString("\n" + body.String() + "\n" + mb.String())
	return b.String(), nil
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
