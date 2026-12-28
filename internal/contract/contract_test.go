package contract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFlexValue(t *testing.T) {
	for in, want := range map[string]FlexValue{
		`"ptr(ref=1)"`:                        "ptr(ref=1)",
		`["1", "true"]`:                       "[1, true]",
		`{"type": 1, "value": "ptr(ref=10)"}`: `{"type":1,"value":"ptr(ref=10)"}`,
	} {
		var v FlexValue
		if err := json.Unmarshal([]byte(in), &v); err != nil || v != want {
			t.Errorf("%s: got %q, %v; want %q", in, v, err, want)
		}
	}
}

func TestSchemaVersion(t *testing.T) {
	w := Workspace{Root: t.TempDir()}
	if err := w.Init(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(w.Root, "workspace.json"))
	if err != nil || string(b) != "{\n  \"schema_version\": \"1\"\n}\n" {
		t.Fatalf("workspace.json = %q, %v", b, err)
	}
	if err := w.WriteVerdict(&Verdict{Counterexample: "cx1"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(w.Root, "verdicts", "cx1.json")
	b, _ = os.ReadFile(path)
	if !strings.HasPrefix(string(b), "{\n  \"schema_version\": \"1\",\n  \"") {
		t.Fatalf("verdict does not start with its schema_version:\n%s", b)
	}
	if v := w.Verdict("cx1"); v == nil || v.Counterexample != "cx1" {
		t.Fatalf("Verdict = %+v", v)
	}
	// A record written before records had versions reads as version 1.
	os.WriteFile(path, []byte(`{"counterexample": "cx1"}`), 0o644)
	if v := w.Verdict("cx1"); v == nil || v.Counterexample != "cx1" {
		t.Fatalf("unversioned Verdict = %+v", v)
	}
	// Another version is refused, the record and the workspace alike.
	os.WriteFile(path, []byte(`{"schema_version": "2", "counterexample": "cx1"}`), 0o644)
	var v Verdict
	if err := ReadRecord(path, &v); err == nil || !strings.Contains(err.Error(), `schema_version "2"`) {
		t.Fatalf("ReadRecord of version 2: %v", err)
	}
	os.WriteFile(filepath.Join(w.Root, "workspace.json"), []byte(`{"schema_version": "2"}`), 0o644)
	if err := w.Init(); err == nil {
		t.Fatal("Init accepted a version 2 workspace")
	}
}
