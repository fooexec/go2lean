package chain

import (
	"os"
	"path/filepath"
	"testing"
)

// The committed records must agree with each other: every instance names a
// chain the catalog has, and every chain has at least one instantiable
// source and sink in the FFmpeg binding. This is the gate that keeps the
// catalog, the binding and the evidence from drifting apart.
func TestCommittedRecords(t *testing.T) {
	root := os.Getenv("COUNTERSIGN_CHAINS")
	if root == "" {
		t.Skip("set COUNTERSIGN_CHAINS to the attack-chains/media checkout to validate its records")
	}
	cat, err := LoadCatalog(filepath.Join(root, "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadBinding(filepath.Join(root, "bindings", "ffmpeg.json"))
	if err != nil {
		t.Fatal(err)
	}
	in, err := LoadInstances(filepath.Join(root, "instances", "ffmpeg.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := cat.CheckInstances(in); err != nil {
		t.Fatal(err)
	}
	insts := map[string]bool{}
	for _, x := range in.Instances {
		insts[x.Chain] = true
		if len(x.FixRefs) == 0 {
			t.Errorf("instance %s: no fix ref", x.ID)
		}
		if x.Verification == nil || x.Verification.Before == "" || x.Verification.After == "" {
			t.Errorf("instance %s: no calibration revisions", x.ID)
		}
	}
	src := b.SourceRegistry()
	srcClasses := map[string]bool{}
	for _, cs := range src {
		for _, c := range cs {
			srcClasses[c] = true
		}
	}
	for _, f := range b.Sources {
		if f.Kind != "" {
			srcClasses[f.Class] = true // a kind such as pointer-param
		}
	}
	sinkClasses := map[string]bool{}
	for _, s := range b.Sinks {
		sinkClasses[s.Class] = true
	}
	for _, ch := range cat.Chains {
		ok := false
		for _, c := range ch.Slots.Source {
			ok = ok || srcClasses[c]
		}
		if !ok {
			t.Errorf("chain %s: no source slot is instantiated by the binding", ch.ID)
		}
		ok = false
		for _, c := range ch.Slots.Sink {
			ok = ok || sinkClasses[c]
		}
		if !ok {
			t.Errorf("chain %s: no sink slot is instantiated by the binding", ch.ID)
		}
		if !insts[ch.ID] {
			t.Logf("chain %s: no known instance (a pattern without evidence yet)", ch.ID)
		}
	}
}
