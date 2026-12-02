package gossa

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// The decoders generated for asn1.Unmarshal parse as encoding/asn1 does:
// on mutations of DER encodings of types covering its cases (optional,
// explicit, implicit, application and private tags, defaults, SET OF,
// RawContent, RawValue, ANY, the string and time types), both accept the
// same inputs and produce the same values (#356).
func TestASN1Model(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test on the generated package")
	}
	src, err := filepath.Abs("../../../testdata/asn1model")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &packages.Config{Mode: packages.LoadAllSyntax | packages.NeedModule, Dir: src}
	loaded, err := packages.Load(cfg, ".")
	if err != nil {
		t.Fatal(err)
	}
	sprog, _ := ssautil.AllPackages(loaded, ssa.InstantiateGenerics)
	sprog.Build()
	ov := asn1Overlay(sprog, loaded)
	gen, ok := ov[filepath.Join(src, asn1File)]
	if !ok || len(ov) != 1 {
		t.Fatalf("overlay %v, want one file in %s", keys(ov), src)
	}
	// hidden has an unexported field: decoding it fails, as in encoding/asn1.
	for _, want := range []string{"case *Outer:", "case *Inner:", "case *hidden:", "case *int:", "case *[]byte:", `params == "tag:4"`} {
		if !strings.Contains(string(gen), want) {
			t.Errorf("the dispatcher has no %q", want)
		}
	}
	dir := t.TempDir()
	files := map[string][]byte{"go.mod": []byte("module asn1model\n\ngo 1.24\n"), asn1File: gen}
	for _, f := range []string{"asn1model.go", "diff_test.go.txt"} {
		b, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatal(err)
		}
		files[strings.TrimSuffix(f, ".txt")] = b
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "test", "-count=1", "-v", ".")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go test of the generated decoders: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
