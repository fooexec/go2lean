package lockspec

import (
	"strings"
	"testing"
)

const spec = `# Lock disciplines.

# SpecCount: candidate c001. count changes only under lock.
SpecCount: write dev.count guarded_by dev.lock in a.c,b.c except dev_init,dev_free
# A global lock, every access.
SpecTable: access table.n guarded_by table_lock in t.c
`

func TestParse(t *testing.T) {
	rules, err := Parse([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 2 {
		t.Fatalf("got %d rules", len(rules))
	}
	r := rules[0]
	if r.Name != "SpecCount" || r.Kind != Write || r.Target() != "dev.count" || r.Lock.String() != "dev.lock" ||
		strings.Join(r.Files, " ") != "a.c b.c" || strings.Join(r.Except, " ") != "dev_init dev_free" || r.Line != 4 {
		t.Errorf("rule 0: %+v", r)
	}
	if !strings.Contains(r.Doc, "candidate c001") || strings.Contains(r.Doc, "Lock disciplines") {
		t.Errorf("rule 0 doc: %q", r.Doc)
	}
	if !r.Writes() || r.Reads() {
		t.Errorf("rule 0 kinds")
	}
	g := rules[1]
	if g.Lock.Global != "table_lock" || g.Lock.String() != "table_lock" || !g.Writes() || !g.Reads() || len(g.Except) != 0 {
		t.Errorf("rule 1: %+v", g)
	}
}

func TestParseErrors(t *testing.T) {
	for _, bad := range []string{
		"SpecX: write dev.count guarded_by dev.lock",                                                          // no files
		"SpecX: modify dev.count guarded_by dev.lock in a.c",                                                  // unknown kind
		"SpecX: write count guarded_by dev.lock in a.c",                                                       // field without struct
		"SpecX: write dev.count guarded_by dev.lock in a.c\nSpecX: read dev.count guarded_by dev.lock in a.c", // duplicate
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestFormatRoundTrip(t *testing.T) {
	rules, err := Parse([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	again, err := Parse([]byte(Format(rules)))
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != len(rules) {
		t.Fatalf("got %d rules back", len(again))
	}
	for i := range rules {
		a, b := rules[i], again[i]
		if a.String() != b.String() || a.Doc != b.Doc {
			t.Errorf("rule %d: %q / %q, doc %q / %q", i, a, b, a.Doc, b.Doc)
		}
	}
}
