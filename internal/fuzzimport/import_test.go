package fuzzimport

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fooexec/countersign/internal/sandbox"
)

// buildAndCheck builds dir's package with the fuzzimport overlay plus a
// companion TestCountersignCheck (its own source, calling the generated
// CountersignFuzz_ functions and t.Fatal-ing on a wrong result), and runs it:
// this proves the generated spec not only compiles but behaves as the
// original fuzz target would, not just that translation accepted it.
func buildAndCheck(t *testing.T, dir string, overlay map[string][]byte, check string) {
	t.Helper()
	if len(overlay) != 1 {
		t.Fatalf("expected exactly one generated file, got %d", len(overlay))
	}
	var src []byte
	for _, s := range overlay {
		src = s
	}
	files := map[string][]byte{FileName: src, "zz_check_test.go": []byte(check)}
	bin := filepath.Join(t.TempDir(), "check.test")
	stderr, exit, err := sandbox.BuildTest(dir, ".", dir, files, bin)
	if err != nil || exit != 0 {
		t.Fatalf("build: exit=%d err=%v\n%s", exit, err, stderr)
	}
	stdout, stderr, exit, err := sandbox.Run(bin, dir, []string{"-test.run", "^TestCountersignCheck$", "-test.v"}, nil, sandbox.Default)
	if err != nil || exit != 0 || !strings.Contains(stdout, "PASS") {
		t.Fatalf("run: exit=%d err=%v\nstdout:\n%s\nstderr:\n%s", exit, err, stdout, stderr)
	}
}

// A fuzz target that is not read as a spec leaves none of its imports in
// the generated file: Go rejects an unused import, and the whole package
// would then fail to load (evaluation 7, containerd).
func TestRejectedTargetLeavesNoImport(t *testing.T) {
	dir := t.TempDir()
	write := func(name, src string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.com/m\n\ngo 1.22\n")
	write("m.go", "package m\n\nfunc Echo(s string) string { return s }\n")
	write("m_test.go", `package m

import (
	"bytes"
	"strings"
	"testing"
)

func FuzzUpper(f *testing.F) {
	f.Fuzz(func(t *testing.T, s string) {
		if strings.ToUpper(Echo(s)) != strings.ToUpper(s) {
			t.Fatal("differs")
		}
	})
}

func FuzzOuter(f *testing.F) {
	prefix := []byte("x")
	f.Fuzz(func(t *testing.T, b []byte) {
		if !bytes.HasPrefix(append(prefix, b...), prefix) {
			t.Fatal("no prefix")
		}
	})
}
`)
	overlay, skipped, err := Specs(dir, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if len(overlay) != 1 || len(skipped) != 1 {
		t.Fatalf("overlay %d files, skipped %v", len(overlay), skipped)
	}
	for _, src := range overlay {
		if !strings.Contains(string(src), `"strings"`) || strings.Contains(string(src), `"bytes"`) {
			t.Fatalf("generated file:\n%s", src)
		}
		// No any: a module without a go directive (google/uuid) is Go 1.16,
		// and the whole package would fail to load.
		if strings.Contains(string(src), "...any") {
			t.Fatalf("generated file uses any:\n%s", src)
		}
	}
}

func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, src := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// #317's quic-go FuzzFrames reads a `const version = ...` declared in
// FuzzFrames itself, above the f.Fuzz call: this is the common shape
// that read used to reject outright.
func TestHoistsSelfContainedDeclaration(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.22\n",
		"m_test.go": `package m

import "testing"

func FuzzMagic(f *testing.F) {
	const magic = 7
	f.Fuzz(func(t *testing.T, x int) {
		if x == magic {
			t.Fatal("hit magic")
		}
	})
}
`,
	})
	overlay, skipped, err := Specs(dir, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 0 {
		t.Fatalf("skipped: %v", skipped)
	}
	for _, src := range overlay {
		if !strings.Contains(string(src), "const magic = 7") {
			t.Fatalf("generated file does not hoist magic:\n%s", src)
		}
	}
	buildAndCheck(t, dir, overlay, `package m

import "testing"

func TestCountersignCheck(t *testing.T) {
	if CountersignFuzz_FuzzMagic(7) {
		t.Fatal("expected fail for x=7, the hoisted magic constant")
	}
	if !CountersignFuzz_FuzzMagic(8) {
		t.Fatal("expected pass for x=8")
	}
}
`)
}

// A `:=` short declaration of a FuzzXxx variable is not hoisted (unlike a
// const or var declaration): hoisting only copies a self-contained
// declaration verbatim, and a `:=` may depend on anything in scope.
// TestRejectedTargetLeavesNoImport already covers this (its FuzzOuter);
// this only documents the specific reason now reported.
func TestDoesNotHoistShortDeclaration(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.22\n",
		"m_test.go": `package m

import "testing"

func FuzzOuter(f *testing.F) {
	n := 7
	f.Fuzz(func(t *testing.T, x int) {
		if x == n {
			t.Fatal("hit n")
		}
	})
}
`,
	})
	_, skipped, err := Specs(dir, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0].Reason, "reads n, a variable of FuzzOuter") {
		t.Fatalf("skipped: %v", skipped)
	}
}

// #317's quic-go FuzzHeaderParser passes t to testify's require.Equal,
// require.NoError, require.EqualError and require.NotEmpty, alongside
// direct t.Fatal/t.Fatalf calls: a common shape that countersignT, the
// stand-in for the fuzz target's *testing.T, keeps working for real
// (require's own comparison and its real FailNow/Errorf), not a no-op.
func TestKeepsAssertionCallsWorking(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"go.mod": `module example.com/m

go 1.22

require github.com/stretchr/testify v0.0.0-00010101000000-000000000000

replace github.com/stretchr/testify => ./teststub
`,
		"teststub/go.mod": "module github.com/stretchr/testify\n\ngo 1.22\n",
		"teststub/require/require.go": `// Package require stands in for testify's own, just enough of it for
// this test: a TestingT satisfied by countersignT, and the one assertion
// FuzzDoubled uses.
package require

type TestingT interface {
	Errorf(format string, args ...interface{})
	FailNow()
}

func Equal(t TestingT, want, got interface{}, msgAndArgs ...interface{}) {
	if want != got {
		t.Errorf("not equal: %v != %v", want, got)
		t.FailNow()
	}
}
`,
		"m_test.go": `package m

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func FuzzDoubled(f *testing.F) {
	f.Fuzz(func(t *testing.T, x int) {
		require.Equal(t, 4, x)
	})
}
`,
	})
	overlay, skipped, err := Specs(dir, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 0 {
		t.Fatalf("skipped: %v", skipped)
	}
	for _, src := range overlay {
		if !strings.Contains(string(src), "require.Equal(t, 4, x)") {
			t.Fatalf("generated file does not keep the assertion:\n%s", src)
		}
	}
	buildAndCheck(t, dir, overlay, `package m

import "testing"

func TestCountersignCheck(t *testing.T) {
	if !CountersignFuzz_FuzzDoubled(4) {
		t.Fatal("expected pass for x=4")
	}
	if CountersignFuzz_FuzzDoubled(5) {
		t.Fatal("expected fail for x=5: require.Equal should have failed")
	}
}
`)
}

// #317's quic-go FuzzFrames and FuzzTransportParameters each pass t to a
// locally declared helper with a concrete *testing.T parameter
// (checkFrameInvariants, fuzzTransportParameters): countersignT cannot stand
// in for t there (the helper's signature demands the real type), so the
// target stays skipped, naming the helper rather than a generic reason.
func TestReportsHelperFunctionByName(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.22\n",
		"m_test.go": `package m

import "testing"

func checkInvariant(t *testing.T, x int) {
	if x == 0 {
		t.Fatal("zero")
	}
}

func FuzzHelper(f *testing.F) {
	f.Fuzz(func(t *testing.T, x int) {
		checkInvariant(t, x)
	})
}
`,
	})
	_, skipped, err := Specs(dir, "./...")
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0].Reason, "passes t to checkInvariant") {
		t.Fatalf("skipped: %v", skipped)
	}
}
