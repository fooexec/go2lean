package fuzzexport

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fooexec/countersign/internal/contract"
	"github.com/fooexec/countersign/internal/repo"
)

// TestExportBuildsAndFinds exports a postcondition over strings and a
// sequence spec over a slice of structs (decoded from bytes), builds them
// into a scratch copy of examples/strs and checks that the fuzzer finds
// the planted violation and passes the true spec.
func TestExportBuildsAndFinds(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test -fuzz")
	}
	root, err := repo.Root()
	if err != nil {
		t.Fatal(err)
	}
	extra := []byte(`package strs

type countersignStep struct {
	Op   int
	Text string
}

// countersign:sequence Before
func SeqBeforeNeverBoth(steps []countersignStep) bool {
	for _, s := range steps {
		if Before(s.Text, "m") && Before("m", s.Text) {
			return false
		}
	}
	return true
}

// countersign:spec Before
func SpecBeforePlantedWrong(a, b string, ret bool) bool { return !ret || len(a) < 3 }
`)
	dir := filepath.Join(root, "examples", "strs")
	overlay := map[string][]byte{filepath.Join(dir, "zz_extra_test.go"): extra}
	src, targets, skipped, err := Export(root, "github.com/fooexec/countersign/examples/strs", overlay, []Spec{
		{Property: "p_true", Kind: contract.KindSequence, Spec: "SeqBeforeNeverBoth"},
		{Property: "p_wrong", Kind: contract.KindPostcondition, Spec: "SpecBeforePlantedWrong", Target: "Before"},
		{Property: "p_missing", Kind: contract.KindPostcondition, Spec: "SpecNoSuch", Target: "Before"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2 || len(skipped) != 1 || !strings.Contains(src, "countersignFuzzReader{b: countersignData}") {
		t.Fatalf("targets %v skipped %v\n%s", targets, skipped, src)
	}
	// Build and fuzz in a scratch copy, so the package directory stays as it is.
	tmp := t.TempDir()
	cp := exec.Command("cp", "-r", dir, filepath.Join(tmp, "strs"))
	if out, err := cp.CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	os.WriteFile(filepath.Join(tmp, "go.mod"), []byte("module scratch\n\ngo 1.24\n"), 0o644)
	sdir := filepath.Join(tmp, "strs")
	os.WriteFile(filepath.Join(sdir, "zz_extra_test.go"), extra, 0o644)
	os.WriteFile(filepath.Join(sdir, FileName), []byte(src), 0o644)
	for _, c := range []struct {
		fuzz string
		fail bool
	}{{"FuzzCountersign_SpecBeforePlantedWrong", true}, {"FuzzCountersign_SeqBeforeNeverBoth", false}} {
		cmd := exec.Command("go", "test", "-run=^$", "-fuzz=^"+c.fuzz+"$", "-fuzztime=5s", ".")
		cmd.Dir = sdir
		out, err := cmd.CombinedOutput()
		if err != nil && timedOut(string(out)) {
			err = nil
		}
		if (err != nil) != c.fail {
			t.Errorf("%s: failed=%v, want %v\n%s", c.fuzz, err != nil, c.fail, out)
		}
	}
}

// TestExportVariadicTarget passes the spec's slice to a variadic target as
// its variadic parameter.
func TestExportVariadicTarget(t *testing.T) {
	root, err := repo.Root()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "examples", "strs")
	overlay := map[string][]byte{
		filepath.Join(dir, "zz_join.go"): []byte(`package strs

func JoinAll(sep string, parts ...string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += sep
		}
		out += p
	}
	return out
}
`),
		filepath.Join(dir, "zz_join_test.go"): []byte(`package strs

// countersign:spec JoinAll
func SpecJoinAllLen(sep string, parts []string, ret string) bool { return len(parts) > 0 || ret == "" }
`),
	}
	src, targets, skipped, err := Export(root, "github.com/fooexec/countersign/examples/strs", overlay, []Spec{
		{Property: "p_join", Kind: contract.KindPostcondition, Spec: "SpecJoinAllLen", Target: "JoinAll"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || len(skipped) != 0 || !strings.Contains(src, "JoinAll(p0, p1...)") {
		t.Fatalf("targets %v skipped %v\n%s", targets, skipped, src)
	}
}

// TestExportDropsImportsOfSkippedTargets: a target that cannot be built
// leaves no import behind, and a decoder that reads nothing leaves r used
// (both made the file fail to compile on grpc-go's encoding/proto, #220).
func TestExportDropsImportsOfSkippedTargets(t *testing.T) {
	root, err := repo.Root()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "examples", "strs")
	overlay := map[string][]byte{
		filepath.Join(dir, "zz_skip_test.go"): []byte(`package strs

import "strings"

type countersignEmpty struct{}

// countersign:sequence Before
func SeqSkipped(b *strings.Builder, f func()) bool { return true }

// countersign:sequence Before
func SeqEmpty(e countersignEmpty) bool { return Before("a", "b") }
`),
	}
	src, targets, skipped, err := Export(root, "github.com/fooexec/countersign/examples/strs", overlay, []Spec{
		{Property: "p_skip", Kind: contract.KindSequence, Spec: "SeqSkipped"},
		{Property: "p_empty", Kind: contract.KindSequence, Spec: "SeqEmpty"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The skipped target's import ("strings" as countersignI0_strings) is
	// dropped; the generated file's own countersignStrings stays.
	if len(targets) != 1 || len(skipped) != 1 || strings.Contains(src, `_strings "strings"`) {
		t.Fatalf("targets %v skipped %v\n%s", targets, skipped, src)
	}
	tmp := t.TempDir()
	f := filepath.Join(tmp, "x_test.go")
	if err := os.WriteFile(f, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	ov := filepath.Join(tmp, "overlay.json")
	files := map[string]string{filepath.Join(dir, "zz_skip_test.go"): filepath.Join(tmp, "skip_test.go"), filepath.Join(dir, "zz_fuzz_test.go"): f}
	if err := os.WriteFile(filepath.Join(tmp, "skip_test.go"), overlay[filepath.Join(dir, "zz_skip_test.go")], 0o644); err != nil {
		t.Fatal(err)
	}
	var js strings.Builder
	js.WriteString(`{"Replace":{`)
	first := true
	for k, v := range files {
		if !first {
			js.WriteString(",")
		}
		first = false
		js.WriteString(`"` + k + `":"` + v + `"`)
	}
	js.WriteString("}}")
	if err := os.WriteFile(ov, []byte(js.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "vet", "-overlay", ov, ".")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated file does not build: %v\n%s\n%s", err, out, src)
	}
}

// TestExportSeedsReachWideIntegers: the seed corpus alone (go test -run,
// no fuzzing) falsifies a spec only values far from zero violate, which an
// empty corpus seldom reaches (#290); seeds of every fuzz argument kind
// compile, and a true spec passes them.
func TestExportSeedsReachWideIntegers(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test")
	}
	root, err := repo.Root()
	if err != nil {
		t.Fatal(err)
	}
	extra := []byte(`package strs

type countersignEv struct {
	N uint64
	S string
}

// countersign:sequence Before
func SeqWideIsSmall(x uint64, y int32) bool { return x < 1<<40 }

// countersign:sequence Before
func SeqNoInput() bool { return Before("a", "b") }

// countersign:sequence Before
func SeqAllKinds(a int8, b uint16, c float32, d float64, e bool, f string, g []byte, h int, evs []countersignEv) bool {
	return true
}
`)
	dir := filepath.Join(root, "examples", "strs")
	overlay := map[string][]byte{filepath.Join(dir, "zz_extra_test.go"): extra}
	src, targets, skipped, err := Export(root, "github.com/fooexec/countersign/examples/strs", overlay, []Spec{
		{Property: "p_wide", Kind: contract.KindSequence, Spec: "SeqWideIsSmall"},
		{Property: "p_kinds", Kind: contract.KindSequence, Spec: "SeqAllKinds"},
		{Property: "p_none", Kind: contract.KindSequence, Spec: "SeqNoInput"},
	})
	if err != nil || len(targets) != 3 || len(skipped) != 0 {
		t.Fatalf("err %v targets %v skipped %v", err, targets, skipped)
	}
	if n := strings.Count(src, "f.Add("); n < 2*(1+len(boundaries)) {
		t.Errorf("%d seeds:\n%s", n, src)
	}
	tmp := t.TempDir()
	if out, err := exec.Command("cp", "-r", dir, filepath.Join(tmp, "strs")).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	os.WriteFile(filepath.Join(tmp, "go.mod"), []byte("module scratch\n\ngo 1.24\n"), 0o644)
	sdir := filepath.Join(tmp, "strs")
	os.WriteFile(filepath.Join(sdir, "zz_extra_test.go"), extra, 0o644)
	os.WriteFile(filepath.Join(sdir, FileName), []byte(src), 0o644)
	for _, c := range []struct {
		fuzz string
		fail bool
	}{{"FuzzCountersign_SeqWideIsSmall", true}, {"FuzzCountersign_SeqAllKinds", false}, {"FuzzCountersign_SeqNoInput", false}} {
		cmd := exec.Command("go", "test", "-run=^"+c.fuzz+"$", ".")
		cmd.Dir = sdir
		out, err := cmd.CombinedOutput()
		if (err != nil) != c.fail || (c.fail && !strings.Contains(string(out), "countersign: SeqWideIsSmall is false")) {
			t.Errorf("%s on the seeds: failed=%v, want %v\n%s", c.fuzz, err != nil, c.fail, out)
		}
	}
	// A spec of no argument fuzzes too (Go rejects a fuzz function of none).
	cmd := exec.Command("go", "test", "-run=^$", "-fuzz=^FuzzCountersign_SeqNoInput$", "-fuzztime=1s", ".")
	cmd.Dir = sdir
	if out, err := cmd.CombinedOutput(); err != nil && !timedOut(string(out)) {
		t.Errorf("fuzzing a spec of no argument: %v\n%s", err, out)
	}
}

// A seed corpus entry that fails is reported by Go without a corpus file;
// seedRe and seedArgs recover which entry and its arguments.
func TestSeedFailureParsing(t *testing.T) {
	out := "        zz_countersign_fuzz_test.go:70: countersign: SeqAckDelayScaling is false\n    \nFAIL\n" +
		"fuzz: elapsed: 0s, gathering baseline coverage: 0/16 completed\n" +
		"failure while testing seed corpus entry: FuzzCountersign_SeqAckDelayScaling/seed#2\n"
	m := seedRe.FindStringSubmatch(out)
	if m == nil || m[1] != "seed#2" || m[2] != "2" || !reportRe.MatchString(out) {
		t.Fatalf("match %v", m)
	}
	src := "func FuzzCountersign_Other(f *testing.F) {\n\tf.Add(uint64(9))\n}\n" +
		"func FuzzCountersign_SeqAckDelayScaling(f *testing.F) {\n\tf.Add(uint64(0), uint8(0))\n\tf.Add(uint64(1), uint8(1))\n\tf.Add(uint64(18446744073709551615), uint8(255))\n\tf.Fuzz(func(t *testing.T, a0 uint64, a1 uint8) {\n"
	if got := seedArgs(src, "FuzzCountersign_SeqAckDelayScaling", 2); got != "uint64(18446744073709551615), uint8(255)" {
		t.Errorf("seedArgs = %q", got)
	}
	if seedArgs(src, "FuzzCountersign_SeqAckDelayScaling", 5) != "" || seedArgs(src, "FuzzCountersign_None", 0) != "" {
		t.Error("absent seed not empty")
	}
}

// A spec that fails two ways (#355): its failures carry the line of the
// return that gave false, and with the first class passed in
// COUNTERSIGN_FUZZ_SEEN the same seeds report the second. A panic carries its
// site. The instrumented spec file keeps its lines.
func TestExportFailureClasses(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go test")
	}
	root, err := repo.Root()
	if err != nil {
		t.Fatal(err)
	}
	extra := []byte(`package strs

// countersign:sequence Before
func SeqTwoWays(x uint8) bool {
	if x == 0 {
		return false
	}
	if x == 255 {
		return Before("a", "b") == false
	}
	f := func() bool { return false }
	_ = f
	return true
}

// countersign:sequence Before
// countersign:class func() int { if len(s.b) > 0 { return int(s.b[0]) }; return 0 }()
func SeqNested(x uint8) bool {
	s := struct{ b []byte }{b: []byte{x}}
	return len(s.b) == 1
}

// countersign:class k
func SeqByKind(x uint8) bool {
	if x == 1 {
		return false
	}
	k := x % 2
	return k == 1 || x == 4
}

// countersign:sequence Before
func SeqPanics(x uint8) bool {
	var m map[string]int
	if x == 0 {
		m["a"] = 1
	}
	return true
}
`)
	dir := filepath.Join(root, "examples", "strs")
	overlay := map[string][]byte{filepath.Join(dir, "zz_classes_test.go"): extra}
	src, files, targets, skipped, err := ExportAll(root, "github.com/fooexec/countersign/examples/strs", overlay, []Spec{
		{Property: "p_two", Kind: contract.KindSequence, Spec: "SeqTwoWays"},
		{Property: "p_panic", Kind: contract.KindSequence, Spec: "SeqPanics"},
		{Property: "p_kind", Kind: contract.KindSequence, Spec: "SeqByKind"},
		{Property: "p_nested", Kind: contract.KindSequence, Spec: "SeqNested"},
	})
	if err != nil || len(targets) != 4 || len(skipped) != 0 {
		t.Fatalf("err %v targets %v skipped %v", err, targets, skipped)
	}
	inst, ok := files["zz_classes_test.go"]
	if !ok {
		t.Fatalf("spec file not instrumented: %v", files)
	}
	if strings.Count(string(inst), "\n") != strings.Count(string(extra), "\n") ||
		!strings.Contains(string(inst), "return countersignRet(6, false)") ||
		!strings.Contains(string(inst), `return countersignRet(9, Before("a", "b") == false)`) ||
		!strings.Contains(string(inst), "func() bool { return false }") ||
		!strings.Contains(string(inst), "return countersignRetC(20, func() int {") ||
		!strings.Contains(string(inst), "return countersignRet(26, false)") ||
		!strings.Contains(string(inst), "return countersignRetC(29, k, k == 1 || x == 4)") {
		t.Fatalf("instrumented spec file:\n%s", inst)
	}
	tmp := t.TempDir()
	if out, err := exec.Command("cp", "-r", dir, filepath.Join(tmp, "strs")).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	os.WriteFile(filepath.Join(tmp, "go.mod"), []byte("module scratch\n\ngo 1.24\n"), 0o644)
	sdir := filepath.Join(tmp, "strs")
	os.WriteFile(filepath.Join(sdir, "zz_classes_test.go"), inst, 0o644)
	os.WriteFile(filepath.Join(sdir, FileName), []byte(src), 0o644)
	run := func(fuzz, seen string) string {
		cmd := exec.Command("go", "test", "-run=^"+fuzz+"$", ".")
		cmd.Dir = sdir
		cmd.Env = append(os.Environ(), "COUNTERSIGN_FUZZ_SEEN="+seen)
		out, _ := cmd.CombinedOutput()
		return string(out)
	}
	if out := run("FuzzCountersign_SeqTwoWays", ""); classRe.FindStringSubmatch(out) == nil || classRe.FindStringSubmatch(out)[1] != "false@6" {
		t.Errorf("first run: want class false@6\n%s", out)
	}
	if out := run("FuzzCountersign_SeqTwoWays", "false@6"); classRe.FindStringSubmatch(out) == nil || classRe.FindStringSubmatch(out)[1] != "false@9" {
		t.Errorf("with false@6 seen: want class false@9\n%s", out)
	}
	if out := run("FuzzCountersign_SeqTwoWays", "false@6\nfalse@9"); !strings.Contains(out, "ok") {
		t.Errorf("with both seen: want the seeds to pass\n%s", out)
	}
	// The class directive's k is not declared at the first return.
	if out := run("FuzzCountersign_SeqByKind", "false@26"); classRe.FindStringSubmatch(out) == nil || classRe.FindStringSubmatch(out)[1] != "false@29/0" {
		t.Errorf("class directive: want false@29/0\n%s", out)
	}
	out := run("FuzzCountersign_SeqPanics", "")
	m := classRe.FindStringSubmatch(out)
	if m == nil || !strings.HasPrefix(m[1], "panic@") || !strings.Contains(m[1], "SeqPanics:") || !reportRe.MatchString(out) {
		t.Errorf("panic: want a panic@...SeqPanics:<line> class\n%s", out)
	}
}
