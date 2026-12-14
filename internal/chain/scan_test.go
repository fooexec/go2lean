package chain

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testBinding() *Binding {
	size, arg := 2, 0
	return &Binding{
		SchemaVersion: SchemaVersion,
		Project:       "test",
		Sources: []Feature{
			{Class: "declared-length", Names: []string{"avio_rl32", "get_bits", "bytestream2_get_le32"}},
			{Class: "bitstream-index", Names: []string{"get_bits"}},
		},
		Sinks: []SinkFeature{
			{Class: "copy-length", Names: []string{"llvm.memcpy", "memcpy"}, SizeArg: &size, Effect: "write"},
			{Class: "array-store", Kind: "store", Effect: "write"},
			{Class: "allocation-size", Names: []string{"av_malloc"}, SizeArg: &arg, Effect: "alloc"},
		},
		Guards: []Feature{{Class: "dimension-check", Names: []string{"av_image_check_size"}}},
	}
}

func testCatalog() *Catalog {
	return &Catalog{SchemaVersion: SchemaVersion, Chains: []Chain{{
		ID: "media.test", Title: "test", Layer: LayerFormat, Impact: []string{"oob-write"},
		Slots: Slots{Source: []string{"declared-length", "bitstream-index"}, Sink: []string{"copy-length", "array-store", "allocation-size"}},
	}}}
}

const sizeIR = `
define i32 @copy(ptr noundef %s, ptr noundef %buf) #0 !dbg !10 {
entry:
  %n = call i32 @avio_rl32(ptr noundef %s), !dbg !20
  %sz = mul nsw i32 %n, 4, !dbg !21
  %conv = sext i32 %sz to i64, !dbg !21
  %p = call ptr @av_malloc(i64 noundef %conv), !dbg !22
  call void @llvm.memcpy.p0.p0.i64(ptr align 1 %p, ptr align 1 %buf, i64 %conv, i1 false), !dbg !23
  ret i32 0, !dbg !24
}

!llvm.dbg.cu = !{!0}
!0 = distinct !DICompileUnit(language: DW_LANG_C11, file: !1, producer: "clang")
!1 = !DIFile(filename: "copy.c", directory: "/src")
!10 = distinct !DISubprogram(name: "copy", scope: !1, file: !1, line: 3, type: !30, unit: !0)
!20 = !DILocation(line: 4, column: 8, scope: !10)
!21 = !DILocation(line: 5, column: 9, scope: !10)
!22 = !DILocation(line: 6, column: 12, scope: !10)
!23 = !DILocation(line: 7, column: 3, scope: !10)
!24 = !DILocation(line: 8, column: 3, scope: !10)
`

func writeTemp(t *testing.T, name, text string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestScanSizeFlow(t *testing.T) {
	ir := writeTemp(t, "copy.ll", sizeIR)
	res, err := ScanFile("copy.c", ScanOptions{Binding: testBinding(), Catalog: testCatalog(), IR: ir})
	if err != nil {
		t.Fatal(err)
	}
	if res.Functions != 1 {
		t.Fatalf("functions = %d, want 1", res.Functions)
	}
	var got *Candidate
	for i := range res.Candidates {
		if res.Candidates[i].SinkClass == "copy-length" {
			got = &res.Candidates[i]
		}
	}
	if got == nil {
		t.Fatalf("no copy-length candidate: %+v", res.Candidates)
	}
	if got.Role != "size" || got.Source != "avio_rl32" || got.SourceClass != "declared-length" {
		t.Errorf("candidate = %+v", got)
	}
	if got.Line != 7 || got.SourceLine != 4 {
		t.Errorf("lines = %d/%d, want 7/4", got.Line, got.SourceLine)
	}
	if !strings.Contains(got.File, "copy.c") {
		t.Errorf("file = %q", got.File)
	}
	if len(got.Chains) != 1 || got.Chains[0] != "media.test" {
		t.Errorf("chains = %v", got.Chains)
	}
	if got.Guarded {
		t.Errorf("guarded without a guard call")
	}
}

func TestScanGuardLowersScore(t *testing.T) {
	guarded := strings.Replace(sizeIR, "  %n = call", "  %ok = call i32 @av_image_check_size(i32 1, i32 1)\n  %n = call", 1)
	ir := writeTemp(t, "guard.ll", guarded)
	res, err := ScanFile("copy.c", ScanOptions{Binding: testBinding(), Catalog: testCatalog(), IR: ir})
	if err != nil {
		t.Fatal(err)
	}
	var got *Candidate
	for i := range res.Candidates {
		if res.Candidates[i].SinkClass == "copy-length" {
			got = &res.Candidates[i]
		}
	}
	if got == nil {
		t.Fatalf("no candidate")
	}
	if !got.Guarded {
		t.Errorf("guarded = false")
	}
	if got.Score >= 95 {
		t.Errorf("score = %d, a guard should lower it", got.Score)
	}
}

func TestScanTaintedIndexStore(t *testing.T) {
	irText := `
define void @put(ptr %s, ptr %dst) {
entry:
  %idx = call i32 @get_bits(ptr %s)
  %gep = getelementptr inbounds i32, ptr %dst, i32 %idx
  store i32 7, ptr %gep
  ret void
}
`
	ir := writeTemp(t, "put.ll", irText)
	res, err := ScanFile("put.c", ScanOptions{Binding: testBinding(), Catalog: testCatalog(), IR: ir})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Candidates) == 0 {
		t.Fatal("no candidates")
	}
	got := res.Candidates[0]
	if got.SinkClass != "array-store" || got.Role != "index" {
		t.Errorf("candidate = %+v", got)
	}
	if got.SourceClass != "declared-length" && got.SourceClass != "bitstream-index" {
		t.Errorf("source class = %q", got.SourceClass)
	}
}

func TestParseCallIntrinsic(t *testing.T) {
	callee, args, ok := parseCall("call void @llvm.memcpy.p0.p0.i64(ptr align 1 %d, ptr align 1 %s, i64 %n, i1 false)")
	if !ok {
		t.Fatal("parse failed")
	}
	if callee != "llvm.memcpy.p0.p0.i64" || len(args) != 4 {
		t.Fatalf("callee=%q args=%v", callee, args)
	}
}

func TestScanAllocaCarriesTaint(t *testing.T) {
	irText := `
define i32 @local(ptr %s, ptr %buf) {
entry:
  %n = alloca i32
  %0 = call i32 @avio_rl32(ptr %s)
  store i32 %0, ptr %n
  %1 = load i32, ptr %n
  %2 = mul i32 %1, 4
  %conv = sext i32 %2 to i64
  %p = call ptr @AV_MALLOC(i64 %conv)
  ret i32 0
}
`
	irText = strings.ReplaceAll(irText, "AV_MALLOC", "av_malloc")
	ir := writeTemp(t, "local.ll", irText)
	res, err := ScanFile("local.c", ScanOptions{Binding: testBinding(), Catalog: testCatalog(), IR: ir})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range res.Candidates {
		if c.Sink == "av_malloc" && c.Role == "size" {
			found = true
		}
	}
	if !found {
		t.Fatalf("alloca-carried taint did not reach av_malloc: %+v", res.Candidates)
	}
}

const fieldIR = `
%struct.S = type { i32, i32, ptr }

define i64 @f(ptr noundef %p) !dbg !10 {
entry:
  %g = getelementptr inbounds %struct.S, ptr %p, i32 0, i32 1, !dbg !11
  %n = load i32, ptr %g, align 4, !dbg !11
  %c = sext i32 %n to i64, !dbg !11
  %m = call ptr @av_malloc(i64 noundef %c), !dbg !12
  ret i64 %c, !dbg !13
}

!llvm.dbg.cu = !{!0}
!0 = distinct !DICompileUnit(language: DW_LANG_C11, file: !1, producer: "clang")
!1 = !DIFile(filename: "s.c", directory: "/src")
!10 = distinct !DISubprogram(name: "f", scope: !1, file: !1, line: 1, type: !30, unit: !0)
!11 = !DILocation(line: 3, column: 10, scope: !10)
!12 = !DILocation(line: 5, column: 9, scope: !10)
!13 = !DILocation(line: 6, column: 3, scope: !10)
!20 = !DIBasicType(name: "int", size: 32, encoding: DW_ATE_signed)
!21 = distinct !DICompositeType(tag: DW_TAG_structure_type, name: "S", file: !1, line: 1, size: 128, elements: !22)
!22 = !{!23, !24, !25}
!23 = !DIDerivedType(tag: DW_TAG_member, name: "kind", scope: !21, file: !1, line: 1, baseType: !20, size: 32, offset: 0)
!24 = !DIDerivedType(tag: DW_TAG_member, name: "size", scope: !21, file: !1, line: 1, baseType: !20, size: 32, offset: 32)
!25 = !DIDerivedType(tag: DW_TAG_member, name: "next", scope: !21, file: !1, line: 1, baseType: !40, size: 64, offset: 64)
!30 = !DISubroutineType(types: !31)
!31 = !{null}
!40 = !DIDerivedType(tag: DW_TAG_pointer_type, size: 64)
`

func TestFieldNameFromDebugInfo(t *testing.T) {
	ir := writeTemp(t, "field.ll", fieldIR)
	res, err := ScanFile("s.c", ScanOptions{Binding: testBinding(), Catalog: testCatalog(), IR: ir})
	if err != nil {
		t.Fatal(err)
	}
	var got *Candidate
	for i := range res.Candidates {
		if res.Candidates[i].Sink == "av_malloc" && res.Candidates[i].Role == "size" {
			got = &res.Candidates[i]
		}
	}
	if got == nil {
		t.Fatalf("no allocation candidate: %+v", res.Candidates)
	}
	if got.Source != "field size of parameter %p" {
		t.Errorf("source = %q, want the member name", got.Source)
	}
	if got.SourceNamed {
		t.Errorf("a field is not a named reader")
	}
	if got.SourceLine != 3 {
		t.Errorf("source line = %d, want 3", got.SourceLine)
	}
}

func TestFieldNameFallbackWithoutDebugInfo(t *testing.T) {
	irText := `
define i64 @g(ptr %p) {
entry:
  %g = getelementptr inbounds %struct.T, ptr %p, i32 0, i32 1
  %n = load i32, ptr %g
  %c = sext i32 %n to i64
  %m = call ptr @av_malloc(i64 %c)
  ret i64 %c
}
`
	ir := writeTemp(t, "nofield.ll", irText)
	res, err := ScanFile("t.c", ScanOptions{Binding: testBinding(), Catalog: testCatalog(), IR: ir})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Candidates) == 0 {
		t.Fatal("no candidates")
	}
	if got := res.Candidates[0].Source; got != "field from parameter %p" {
		t.Errorf("source = %q, want the fallback label", got)
	}
}

const sameFieldIR = `
define void @f(ptr %p, ptr %dst) {
entry:
  %g1 = getelementptr inbounds %struct.S, ptr %p, i32 0, i32 1
  %n1 = load i32, ptr %g1
  %cmp = icmp slt i32 %n1, 10
  %g2 = getelementptr inbounds %struct.S, ptr %p, i32 0, i32 1
  %n2 = load i32, ptr %g2
  %c = sext i32 %n2 to i64
  call void @llvm.memcpy.p0.p0.i64(ptr %dst, ptr %p, i64 %c, i1 false)
  ret void
}
`

func TestComparisonCoversLaterLoadOfSameField(t *testing.T) {
	ir := writeTemp(t, "samefield.ll", sameFieldIR)
	res, err := ScanFile("s.c", ScanOptions{Binding: testBinding(), Catalog: testCatalog(), IR: ir})
	if err != nil {
		t.Fatal(err)
	}
	var got *Candidate
	for i := range res.Candidates {
		if res.Candidates[i].SinkClass == "copy-length" {
			got = &res.Candidates[i]
		}
	}
	if got == nil {
		t.Fatalf("no copy-length candidate: %+v", res.Candidates)
	}
	if !got.Compared {
		t.Errorf("candidate should be compared: %+v", got)
	}
}

func TestStoreClearsFieldComparison(t *testing.T) {
	irText := strings.Replace(sameFieldIR,
		"  %g2 = getelementptr",
		"  store i32 5, ptr %g1\n  %g2 = getelementptr", 1)
	ir := writeTemp(t, "storefield.ll", irText)
	res, err := ScanFile("s.c", ScanOptions{Binding: testBinding(), Catalog: testCatalog(), IR: ir})
	if err != nil {
		t.Fatal(err)
	}
	var got *Candidate
	for i := range res.Candidates {
		if res.Candidates[i].SinkClass == "copy-length" {
			got = &res.Candidates[i]
		}
	}
	if got == nil {
		t.Fatalf("no copy-length candidate: %+v", res.Candidates)
	}
	if got.Compared {
		t.Errorf("a store between the compare and the load should clear it: %+v", got)
	}
}

func TestComparisonCoversLoadThroughReloadedPointer(t *testing.T) {
	irText := `
define void @f(ptr %p, ptr %dst) {
entry:
  %pp = alloca ptr
  store ptr %p, ptr %pp
  %a = load ptr, ptr %pp
  %g1 = getelementptr inbounds %struct.S, ptr %a, i32 0, i32 1
  %n1 = load i32, ptr %g1
  %cmp = icmp slt i32 %n1, 10
  %b = load ptr, ptr %pp
  %g2 = getelementptr inbounds %struct.S, ptr %b, i32 0, i32 1
  %n2 = load i32, ptr %g2
  %c = sext i32 %n2 to i64
  call void @llvm.memcpy.p0.p0.i64(ptr %dst, ptr %p, i64 %c, i1 false)
  ret void
}
`
	ir := writeTemp(t, "reload.ll", irText)
	res, err := ScanFile("s.c", ScanOptions{Binding: testBinding(), Catalog: testCatalog(), IR: ir})
	if err != nil {
		t.Fatal(err)
	}
	var got *Candidate
	for i := range res.Candidates {
		if res.Candidates[i].SinkClass == "copy-length" {
			got = &res.Candidates[i]
		}
	}
	if got == nil {
		t.Fatalf("no copy-length candidate: %+v", res.Candidates)
	}
	if !got.Compared {
		t.Errorf("the reloaded pointer names the same GEP; it should be compared: %+v", got)
	}
}
