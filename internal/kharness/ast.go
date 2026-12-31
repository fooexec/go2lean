package kharness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// node is one node of clang's JSON AST (-Xclang -ast-dump=json), with the
// fields the generator reads.
type node struct {
	Kind               string    `json:"kind"`
	Name               string    `json:"name"`
	TagUsed            string    `json:"tagUsed"`
	CompleteDefinition bool      `json:"completeDefinition"`
	Opcode             string    `json:"opcode"`
	Type               *qualType `json:"type"`
	Loc                *loc      `json:"loc"`
	Range              *srcRange `json:"range"`
	ReferencedDecl     *node     `json:"referencedDecl"`
	Inner              []*node   `json:"inner"`
}

type qualType struct {
	QualType          string `json:"qualType"`
	DesugaredQualType string `json:"desugaredQualType"`
}

// desugared is the type with its typedefs resolved.
func (q *qualType) desugared() string {
	if q == nil {
		return ""
	}
	if q.DesugaredQualType != "" {
		return q.DesugaredQualType
	}
	return q.QualType
}

func (q *qualType) written() string {
	if q == nil {
		return ""
	}
	return q.QualType
}

type bareLoc struct {
	File string `json:"file"`
}

type loc struct {
	File         string   `json:"file"`
	SpellingLoc  *bareLoc `json:"spellingLoc"`
	ExpansionLoc *bareLoc `json:"expansionLoc"`
}

type srcRange struct {
	Begin *loc `json:"begin"`
	End   *loc `json:"end"`
}

// parseAST runs clang on src and returns its translation unit.
func parseAST(src string, cflags []string) (*node, error) {
	args := append([]string{"-Xclang", "-ast-dump=json", "-fsyntax-only", "-w"}, cflags...)
	args = append(args, src)
	cmd := exec.Command("clang", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("clang %s: %v\n%s", src, err, errb.String())
	}
	var tu node
	if err := json.Unmarshal(out.Bytes(), &tu); err != nil {
		return nil, fmt.Errorf("clang %s: AST: %v", src, err)
	}
	return &tu, nil
}

// fileTracker follows the file of the nodes in the dump's order: clang
// writes a location's file only where it differs from the one written
// before it, so the file of a node is the last one written at or before
// its own location.
type fileTracker struct{ cur string }

func (t *fileTracker) bare(l *bareLoc) {
	if l != nil && l.File != "" {
		t.cur = l.File
	}
}

func (t *fileTracker) loc(l *loc) {
	if l == nil {
		return
	}
	if l.SpellingLoc != nil || l.ExpansionLoc != nil {
		t.bare(l.SpellingLoc)
		t.bare(l.ExpansionLoc)
		return
	}
	if l.File != "" {
		t.cur = l.File
	}
}

// node advances over n's own locations (its location, then its range),
// in the order clang writes them.
func (t *fileTracker) node(n *node) {
	t.loc(n.Loc)
	if n.Range != nil {
		t.loc(n.Range.Begin)
		t.loc(n.Range.End)
	}
}

// walk advances over n and everything under it.
func (t *fileTracker) walk(n *node) {
	t.node(n)
	for _, c := range n.Inner {
		t.walk(c)
	}
}

// shimFile reports whether path is one of the shim's headers or a system
// header: declarations there are not the model's.
func shimFile(path string) bool {
	base := filepath.Base(path)
	return base == "lht.h" || base == "lht_kernel.h" || strings.HasPrefix(path, "/usr/") || strings.HasPrefix(path, "<")
}

// unwrap drops the implicit casts and parentheses around an expression.
func unwrap(n *node) *node {
	for n != nil && (n.Kind == "ImplicitCastExpr" || n.Kind == "ParenExpr" || n.Kind == "CStyleCastExpr") && len(n.Inner) == 1 {
		n = n.Inner[0]
	}
	return n
}

// funcRef is the name of the function an expression names, or "".
func funcRef(n *node) string {
	n = unwrap(n)
	if n == nil {
		return ""
	}
	if n.Kind == "UnaryOperator" && n.Opcode == "&" && len(n.Inner) == 1 {
		n = unwrap(n.Inner[0])
	}
	if n != nil && n.Kind == "DeclRefExpr" && n.ReferencedDecl != nil && n.ReferencedDecl.Kind == "FunctionDecl" {
		return n.ReferencedDecl.Name
	}
	return ""
}

// visit calls f on n and every node under it.
func visit(n *node, f func(*node)) {
	if n == nil {
		return
	}
	f(n)
	for _, c := range n.Inner {
		visit(c, f)
	}
}
