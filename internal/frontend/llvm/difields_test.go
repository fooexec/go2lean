package llvm

import (
	"fmt"
	"testing"
)

// The debug information clang -g writes for workqueue_pwq_stats.c (trimmed),
// plus a struct with bitfields and a union.
const diText = `!3 = !DIFile(filename: "w.c", directory: "/src")
!9 = distinct !DICompositeType(tag: DW_TAG_structure_type, name: "pool_workqueue", file: !3, line: 31, size: 128, elements: !10)
!10 = !{!11, !30}
!11 = !DIDerivedType(tag: DW_TAG_member, name: "pool", scope: !9, file: !3, line: 32, baseType: !12, size: 64)
!12 = !DIDerivedType(tag: DW_TAG_pointer_type, baseType: !13, size: 64)
!13 = distinct !DICompositeType(tag: DW_TAG_structure_type, name: "pool", file: !3, line: 27, size: 320, elements: !14)
!14 = !{!15}
!15 = !DIDerivedType(tag: DW_TAG_member, name: "lock", scope: !13, file: !3, line: 28, baseType: !16, size: 320)
!16 = !DIDerivedType(tag: DW_TAG_typedef, name: "spinlock_t", file: !3, line: 74, baseType: !18)
!18 = distinct !DICompositeType(tag: DW_TAG_structure_type, file: !3, line: 72, size: 320, elements: !19)
!19 = !{!20}
!20 = !DIDerivedType(tag: DW_TAG_member, name: "g2l_mu", scope: !18, file: !3, line: 73, baseType: !26, size: 320)
!26 = !DICompositeType(tag: DW_TAG_array_type, baseType: !27, size: 320, elements: !28)
!27 = !DIBasicType(name: "char", size: 8, encoding: DW_ATE_signed_char)
!28 = !{!29}
!29 = !DISubrange(count: 40)
!30 = !DIDerivedType(tag: DW_TAG_member, name: "stats", scope: !9, file: !3, line: 33, baseType: !31, size: 32, offset: 64)
!31 = !DICompositeType(tag: DW_TAG_array_type, baseType: !32, size: 32, elements: !33)
!32 = !DIBasicType(name: "int", size: 32, encoding: DW_ATE_signed)
!33 = !{!34}
!34 = !DISubrange(count: 1)
!40 = distinct !DICompositeType(tag: DW_TAG_structure_type, name: "flags", file: !3, line: 5, size: 32, elements: !41)
!41 = !{!42, !43, !44}
!42 = !DIDerivedType(tag: DW_TAG_member, name: "a", scope: !40, file: !3, line: 6, baseType: !32, size: 1, flags: DIFlagBitField, extraData: i64 0)
!43 = !DIDerivedType(tag: DW_TAG_member, name: "b", scope: !40, file: !3, line: 7, baseType: !32, size: 1, offset: 1, flags: DIFlagBitField, extraData: i64 0)
!44 = !DIDerivedType(tag: DW_TAG_member, name: "c", scope: !40, file: !3, line: 8, baseType: !32, size: 16, offset: 16)
!50 = distinct !DICompositeType(tag: DW_TAG_union_type, name: "u", file: !3, line: 9, size: 64, elements: !51)
!51 = !{!52, !53}
!52 = !DIDerivedType(tag: DW_TAG_member, name: "x", scope: !50, file: !3, line: 10, baseType: !32, size: 32)
!53 = !DIDerivedType(tag: DW_TAG_member, name: "p", scope: !50, file: !3, line: 11, baseType: !12, size: 64)
!60 = distinct !DISubprogram(name: "main", scope: !3, file: !3, line: 61, spFlags: DISPFlagDefinition, unit: !2)
!61 = distinct !DISubprogram(name: "worker_a", scope: !3, file: !3, line: 49, spFlags: DISPFlagLocalToUnit | DISPFlagDefinition, unit: !2)
!62 = !DISubprogram(name: "decl_only", scope: !3, file: !3, line: 55, spFlags: DISPFlagOptimized)
`

func TestDIFields(t *testing.T) {
	d := parseDI(diText)
	for _, c := range []struct {
		s      string
		off, w int64
		want   string
	}{
		{"pool_workqueue", 8, 4, "[pool_workqueue.stats]"},
		{"pool_workqueue", 0, 8, "[pool_workqueue.pool]"},
		// The lock at offset 0 of struct pool, through an anonymous struct
		// known by its typedef.
		{"pool", 0, 1, "[pool.lock spinlock_t.g2l_mu]"},
		{"spinlock_t", 0, 1, "[spinlock_t.g2l_mu]"},
		// A byte store to the bitfields' storage unit names both.
		{"flags", 0, 1, "[flags.a flags.b]"},
		{"flags", 2, 2, "[flags.c]"},
		{"u", 0, 4, "[u.x u.p]"},
		{"nosuch", 0, 4, "[]"},
	} {
		if got := fmt.Sprint(d.fieldsAt(c.s, c.off, c.w)); got != c.want {
			t.Errorf("fieldsAt(%s, %d, %d) = %s, want %s", c.s, c.off, c.w, got, c.want)
		}
	}
	if got := d.pointeeAt("pool_workqueue", 0); got != "pool" {
		t.Errorf("pointeeAt(pool_workqueue, 0) = %q", got)
	}
	if got := d.pointeeAt("pool_workqueue", 8); got != "" {
		t.Errorf("pointeeAt(pool_workqueue, 8) = %q", got)
	}
	for _, c := range []struct {
		line int
		want string
	}{{48, ""}, {49, "worker_a"}, {58, "worker_a"}, {61, "main"}, {90, "main"}} {
		if got := d.funcAt("w.c", c.line); got != c.want {
			t.Errorf("funcAt(w.c, %d) = %q, want %q", c.line, got, c.want)
		}
	}
	for llvmName, want := range map[string]string{"struct.pool": "pool", "struct.pool.12": "pool", "union.u": "u", "struct.spinlock_t": "spinlock_t", "struct.anon": ""} {
		if got := d.structOf(llvmName); got != want {
			t.Errorf("structOf(%s) = %q, want %q", llvmName, got, want)
		}
	}
}
