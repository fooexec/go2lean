package gossa

import (
	"strings"
	"testing"

	"github.com/fooexec/countersign/internal/ir"
)

// A package whose functions start goroutines and use a variable its
// initializer builds gets the initializer's slice as an Init function, run
// before the search, and loads of the variable go through its cell (#55).
func TestInitCells(t *testing.T) {
	progs, _, err := TranslateAllOpts("../../..", Options{}, "./examples/initcells")
	if err != nil {
		t.Fatal(err)
	}
	if len(progs) != 1 {
		t.Fatalf("%d programs, want 1", len(progs))
	}
	p := progs[0]
	// The variable initializers' slice, then the func init()'s, in Go's
	// order.
	if len(p.Inits) != 2 || p.Funcs[p.Inits[0]].Name != "init" || p.Funcs[p.Inits[1]].Name != "init#1" {
		t.Fatalf("Inits %v, want init then init#1", p.Inits)
	}
	init := p.Funcs[p.Inits[0]]
	if !init.Init || init.Status != "complete" {
		t.Fatalf("init function: Init %v, status %s, issues %v", init.Init, init.Status, init.Issues)
	}
	if !p.Funcs[p.Inits[1]].Init {
		t.Fatalf("init#1 is not an Init function")
	}
	cells := func(f *ir.Func) int {
		n := 0
		for _, b := range f.Blocks {
			for _, in := range b.Instrs {
				if _, ok := in.Op.(ir.GlobalAddr); ok {
					n++
				}
			}
		}
		return n
	}
	if cells(init) == 0 {
		t.Errorf("the initializer's slice stores no cell")
	}
	for _, f := range p.Funcs {
		if f.Name == "RegisterRacy" && cells(f) == 0 {
			t.Errorf("RegisterRacy loads defaultReg without its cell")
		}
	}
}

// A variable whose part of the initializer does not translate (a buffer
// larger than the model allocates) is not an init cell; the others still
// are, and the initializer's slice translates without it (#120).
func TestInitCellsDropUntranslatable(t *testing.T) {
	progs, _, err := TranslateAllOpts("../../..", Options{}, "./testdata/initbig")
	if err != nil {
		t.Fatal(err)
	}
	p := progs[0]
	if len(p.Inits) != 1 {
		t.Fatalf("Inits %v, want one", p.Inits)
	}
	init := p.Funcs[p.Inits[0]]
	if init.Status == "rejected" {
		t.Fatalf("initializer slice rejected: %v", init.Issues)
	}
	stores := 0
	for _, b := range init.Blocks {
		for _, in := range b.Instrs {
			if _, ok := in.Op.(ir.GlobalAddr); ok {
				stores++
			}
		}
	}
	if stores != 1 {
		t.Errorf("the slice addresses %d cells, want 1 (reg)", stores)
	}
}

// A package variable the initializer builds as a map of func literals
// (miekg/dns's TypeToRR) gets those literals translated, so a call through
// an entry runs the constructor instead of an unknown func value (#353).
func TestInitCellsFuncTable(t *testing.T) {
	progs, _, err := TranslateAllOpts("../../..", Options{}, "./testdata/funcmap")
	if err != nil {
		t.Fatal(err)
	}
	p := progs[0]
	names := map[string]string{}
	for _, f := range p.Funcs {
		names[f.Name] = string(f.Status)
		for _, is := range f.Issues {
			if strings.Contains(is, "is opaque") {
				t.Errorf("%s: %s", f.Name, is)
			}
		}
	}
	for _, n := range []string{"init$1", "init$2"} {
		if names[n] != "complete" {
			t.Errorf("%s: status %q, want complete", n, names[n])
		}
	}
}
