// Package lockspec reads lock-discipline specs (#410): the property a race
// fix restores, written so that it outlives the fix's own lines. A rule
// says that every write (or every read, or every access) to a struct field
// holds the lock that guards it:
//
//	# SpecMcIfcCount: candidate c001. mc_ifc_count changes only under mc_lock.
//	SpecMcIfcCount: write inet6_dev.mc_ifc_count guarded_by inet6_dev.mc_lock in mcast.c except ipv6_mc_init_dev
//
// The field and the lock are named by type (struct.field), or the lock by
// the name of a global, never by a line: the same rule is checked before
// and after a fix, and on every function of the files it names. Files are
// relative to the spec file, which is installed in the package it checks,
// as a C spec is. The comment lines right above a rule are its doc; a
// "candidate cNNN" there ties it to the candidate it was written for.
package lockspec

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

// Access kinds a rule covers.
const (
	Write  = "write"
	Read   = "read"
	Access = "access" // reads and writes
)

// Rule is one lock discipline.
type Rule struct {
	Name   string
	Doc    string
	Kind   string
	Struct string
	Field  string
	Lock   Lock
	Files  []string
	Except []string
	Line   int // in the spec file
}

// Lock is the lock a rule requires: a field of a struct, or a global.
type Lock struct {
	Struct, Field string
	Global        string
}

func (l Lock) String() string {
	if l.Global != "" {
		return l.Global
	}
	return l.Struct + "." + l.Field
}

// Writes says whether the rule covers stores.
func (r Rule) Writes() bool { return r.Kind != Read }

// Reads says whether the rule covers loads.
func (r Rule) Reads() bool { return r.Kind != Write }

// Target is the field the rule is about, as struct.field.
func (r Rule) Target() string { return r.Struct + "." + r.Field }

const ident = `[A-Za-z_]\w*`

var ruleRE = regexp.MustCompile(`^(` + ident + `):\s+(write|read|access)\s+(` + ident + `)\.(` + ident + `)\s+guarded_by\s+(` + ident + `(?:\.` + ident + `)?)\s+in\s+(\S+)(?:\s+except\s+(\S+))?$`)

// Parse reads a spec file's rules.
func Parse(src []byte) ([]Rule, error) {
	var rules []Rule
	var doc []string
	seen := map[string]int{}
	for i, raw := range strings.Split(string(src), "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case line == "":
			doc = nil
			continue
		case strings.HasPrefix(line, "#"):
			doc = append(doc, strings.TrimSpace(strings.TrimPrefix(line, "#")))
			continue
		}
		m := ruleRE.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("line %d: want \"Name: write|read|access struct.field guarded_by struct.lock|global in file[,file] [except func[,func]]\", got %q", i+1, line)
		}
		if prev, ok := seen[m[1]]; ok {
			return nil, fmt.Errorf("line %d: rule %s already defined on line %d", i+1, m[1], prev)
		}
		seen[m[1]] = i + 1
		r := Rule{Name: m[1], Doc: strings.Join(doc, "\n"), Kind: m[2], Struct: m[3], Field: m[4], Line: i + 1}
		if s, f, ok := strings.Cut(m[5], "."); ok {
			r.Lock = Lock{Struct: s, Field: f}
		} else {
			r.Lock = Lock{Global: m[5]}
		}
		r.Files = splitComma(m[6])
		r.Except = splitComma(m[7])
		if len(r.Files) == 0 {
			return nil, fmt.Errorf("line %d: rule %s names no file", i+1, r.Name)
		}
		rules = append(rules, r)
		doc = nil
	}
	return rules, nil
}

// ParseFile reads the rules of a spec file.
func ParseFile(path string) ([]Rule, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	rules, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rules, nil
}

func splitComma(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// String is the rule as a spec file line, without its doc; Parse reads it
// back.
func (r Rule) String() string {
	s := fmt.Sprintf("%s: %s %s guarded_by %s in %s", r.Name, r.Kind, r.Target(), r.Lock, strings.Join(r.Files, ","))
	if len(r.Except) > 0 {
		s += " except " + strings.Join(r.Except, ",")
	}
	return s
}

// Format writes rules as a spec file: each rule under its doc, as comment
// lines, with a blank line between rules.
func Format(rules []Rule) string {
	var b strings.Builder
	for i, r := range rules {
		if i > 0 {
			b.WriteString("\n")
		}
		if r.Doc != "" {
			for _, l := range strings.Split(r.Doc, "\n") {
				b.WriteString(strings.TrimRight("# "+l, " ") + "\n")
			}
		}
		b.WriteString(r.String() + "\n")
	}
	return b.String()
}
