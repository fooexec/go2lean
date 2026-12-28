package gossa

import (
	_ "embed"
	"fmt"
	"go/types"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// encoding/asn1 decodes through reflect, which the model does not follow,
// so asn1.Unmarshal used to be an unmodelled call: its error havoc, its
// target left as it was (#356). Instead, for each package that calls
// asn1.Unmarshal or asn1.UnmarshalWithParams on a pointer of a static
// type, the frontend generates Go source in that package: a decoder for
// each type, which follows encoding/asn1's parseField branch by branch
// with the type's reflection resolved when the decoder is generated, over
// encoding/asn1's own reflection-free helpers (asn1model/helpers.go.txt,
// copied from Go). The file joins the package as an overlay, the program
// is loaded again, and the calls of the package go to the generated
// dispatcher instead (asn1Retarget). A type the generator cannot name from
// the package, or a call whose parameters are not a constant, keeps the
// unmodelled call (the dispatcher's default case).

//go:embed asn1model/helpers.go.txt
var asn1Helpers string

const (
	asn1Pkg       = "encoding/asn1"
	asn1File      = "zz_countersign_asn1.go"
	asn1Dispatch  = "countersignASN1UnmarshalWithParams"
	asn1Dispatch2 = "countersignASN1Unmarshal"
)

// asn1Overlay returns the generated files of the packages of pkgs whose
// functions call asn1.Unmarshal (or UnmarshalWithParams) on a pointer,
// keyed by their path in the package directory. Empty when there is none.
func asn1Overlay(sprog *ssa.Program, pkgs []*packages.Package) map[string][]byte {
	asn1 := sprog.ImportedPackage(asn1Pkg)
	if asn1 == nil {
		return nil
	}
	unmarshal, withParams := asn1.Func("Unmarshal"), asn1.Func("UnmarshalWithParams")
	dirs := map[string]string{}
	for _, p := range pkgs {
		if len(p.GoFiles) > 0 && !isStdlib(p.PkgPath) {
			dirs[p.PkgPath] = filepath.Dir(p.GoFiles[0])
		}
	}
	type site struct {
		t      types.Type
		params string
	}
	sites := map[*types.Package][]site{}
	for f := range ssautil.AllFunctions(sprog) {
		if f.Pkg == nil || dirs[f.Pkg.Pkg.Path()] == "" {
			continue
		}
		for _, b := range f.Blocks {
			for _, in := range b.Instrs {
				c, ok := in.(*ssa.Call)
				if !ok {
					continue
				}
				callee := c.Call.StaticCallee()
				if callee == nil || (callee != unmarshal && callee != withParams) {
					continue
				}
				params := ""
				if callee == withParams {
					k, ok := c.Call.Args[2].(*ssa.Const)
					if !ok || k.Value == nil {
						continue
					}
					params = constantString(k)
				}
				mi, ok := c.Call.Args[1].(*ssa.MakeInterface)
				if !ok {
					continue
				}
				if _, ptr := mi.X.Type().Underlying().(*types.Pointer); !ptr {
					continue
				}
				sites[f.Pkg.Pkg] = append(sites[f.Pkg.Pkg], site{mi.X.Type(), params})
			}
		}
	}
	out := map[string][]byte{}
	for tpkg, ss := range sites {
		g := newASN1Gen(tpkg)
		roots := map[string]bool{}
		for _, s := range ss {
			key := types.TypeString(s.t, nil) + "\x00" + s.params
			if roots[key] {
				continue
			}
			roots[key] = true
			g.root(s.t, s.params)
		}
		if src := g.file(); src != "" {
			out[filepath.Join(dirs[tpkg.Path()], asn1File)] = []byte(src)
		}
	}
	return out
}

func constantString(k *ssa.Const) string {
	s, err := strconv.Unquote(k.Value.ExactString())
	if err != nil {
		return ""
	}
	return s
}

// asn1Retarget points the calls of asn1.Unmarshal and UnmarshalWithParams
// in a package with a generated dispatcher at it. The dispatcher's own
// fallback call stays.
func asn1Retarget(sprog *ssa.Program) {
	asn1 := sprog.ImportedPackage(asn1Pkg)
	if asn1 == nil {
		return
	}
	unmarshal, withParams := asn1.Func("Unmarshal"), asn1.Func("UnmarshalWithParams")
	for f := range ssautil.AllFunctions(sprog) {
		if f.Pkg == nil || strings.HasPrefix(f.Name(), "countersignASN1") {
			continue
		}
		d1, d2 := f.Pkg.Func(asn1Dispatch2), f.Pkg.Func(asn1Dispatch)
		if d1 == nil || d2 == nil {
			continue
		}
		for _, b := range f.Blocks {
			for _, in := range b.Instrs {
				c, ok := in.(ssa.CallInstruction)
				if !ok {
					continue
				}
				switch c.Common().Value {
				case unmarshal:
					c.Common().Value = d1
				case withParams:
					c.Common().Value = d2
				}
			}
		}
	}
}

// asn1Params is encoding/asn1's fieldParameters, parsed when the decoder
// is generated (parseFieldParameters).
type asn1Params struct {
	optional, explicit, application, private, set bool
	defaultValue                                  *int64
	tag                                           *int
	stringType, timeType                          int
}

// The universal tags and classes (encoding/asn1's constants).
const (
	tagBoolean         = 1
	tagInteger         = 2
	tagBitString       = 3
	tagOctetString     = 4
	tagOID             = 6
	tagEnum            = 10
	tagUTF8String      = 12
	tagSequence        = 16
	tagSet             = 17
	tagNumericString   = 18
	tagPrintableString = 19
	tagT61String       = 20
	tagIA5String       = 22
	tagUTCTime         = 23
	tagGeneralizedTime = 24
	tagGeneralString   = 27
	tagBMPString       = 30
	classUniversal     = 0
	classApplication   = 1
	classContext       = 2
	classPrivate       = 3
)

func parseASN1Params(str string) (ret asn1Params) {
	var part string
	for len(str) > 0 {
		part, str, _ = strings.Cut(str, ",")
		switch {
		case part == "optional":
			ret.optional = true
		case part == "explicit":
			ret.explicit = true
			if ret.tag == nil {
				ret.tag = new(int)
			}
		case part == "generalized":
			ret.timeType = tagGeneralizedTime
		case part == "utc":
			ret.timeType = tagUTCTime
		case part == "ia5":
			ret.stringType = tagIA5String
		case part == "printable":
			ret.stringType = tagPrintableString
		case part == "numeric":
			ret.stringType = tagNumericString
		case part == "utf8":
			ret.stringType = tagUTF8String
		case strings.HasPrefix(part, "default:"):
			if i, err := strconv.ParseInt(part[8:], 10, 64); err == nil {
				ret.defaultValue = &i
			}
		case strings.HasPrefix(part, "tag:"):
			if i, err := strconv.Atoi(part[4:]); err == nil {
				ret.tag = &i
			}
		case part == "set":
			ret.set = true
		case part == "application":
			ret.application = true
			if ret.tag == nil {
				ret.tag = new(int)
			}
		case part == "private":
			ret.private = true
			if ret.tag == nil {
				ret.tag = new(int)
			}
		}
	}
	return
}

type asn1Gen struct {
	pkg       *types.Package
	imports   map[string]string
	names     map[string]string // decoder key -> function name
	body      strings.Builder
	cases     map[string][]string // the dispatcher's cases: per pointer type, per params
	caseOrder []string
	bad       bool // a type cannot be imported: no file
	n         int
}

func newASN1Gen(pkg *types.Package) *asn1Gen {
	return &asn1Gen{pkg: pkg, imports: map[string]string{}, names: map[string]string{}, cases: map[string][]string{}}
}

func (g *asn1Gen) qual(p *types.Package) string {
	if p == g.pkg || p.Path() == g.pkg.Path() {
		return ""
	}
	if a, ok := g.imports[p.Path()]; ok {
		return a
	}
	if !importableFrom(g.pkg.Path(), p.Path()) {
		g.bad = true
	}
	a := fmt.Sprintf("csni%d", len(g.imports))
	g.imports[p.Path()] = a
	return a
}

// importableFrom says whether package from may import path: not a
// vendored copy, and an internal package only from under its parent.
func importableFrom(from, path string) bool {
	if strings.HasPrefix(path, "vendor/") || strings.Contains(path, "/vendor/") {
		return false
	}
	if i := strings.LastIndex(path, "/internal"); i >= 0 && (strings.HasSuffix(path, "/internal") || strings.Contains(path[i:], "/internal/")) {
		return strings.HasPrefix(from, path[:i]+"/") || from == path[:i]
	}
	if strings.HasPrefix(path, "internal/") {
		return false
	}
	return true
}

// nameable says whether t can be written in the package: every named type
// in it is the package's own or exported.
func (g *asn1Gen) nameable(t types.Type) bool {
	ok := true
	var walk func(t types.Type, depth int)
	walk = func(t types.Type, depth int) {
		if !ok || depth > 20 {
			return
		}
		switch x := types.Unalias(t).(type) {
		case *types.Named:
			if o := x.Obj(); o.Pkg() != nil && o.Pkg() != g.pkg && (!o.Exported() || !importableFrom(g.pkg.Path(), o.Pkg().Path())) {
				ok = false
			}
			if x.TypeArgs().Len() > 0 {
				ok = false
			}
		case *types.Pointer:
			walk(x.Elem(), depth+1)
		case *types.Slice:
			walk(x.Elem(), depth+1)
		case *types.Array:
			walk(x.Elem(), depth+1)
		case *types.Map:
			walk(x.Key(), depth+1)
			walk(x.Elem(), depth+1)
		case *types.Struct:
			for i := 0; i < x.NumFields(); i++ {
				walk(x.Field(i).Type(), depth+1)
			}
		case *types.Signature, *types.Chan, *types.TypeParam:
			ok = false
		}
	}
	walk(t, 0)
	return ok
}

func (g *asn1Gen) typ(t types.Type) string {
	return types.TypeString(t, g.qual)
}

func namedIs(t types.Type, path, name string) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == path && n.Obj().Name() == name
}

func isBigIntPtr(t types.Type) bool {
	p, ok := types.Unalias(t).(*types.Pointer)
	return ok && namedIs(p.Elem(), "math/big", "Int")
}

// universal is encoding/asn1's getUniversalType.
func universal(t types.Type) (matchAny bool, tag int, compound, ok bool) {
	switch {
	case namedIs(t, asn1Pkg, "RawValue"):
		return true, -1, false, true
	case namedIs(t, asn1Pkg, "ObjectIdentifier"):
		return false, tagOID, false, true
	case namedIs(t, asn1Pkg, "BitString"):
		return false, tagBitString, false, true
	case namedIs(t, "time", "Time"):
		return false, tagUTCTime, false, true
	case namedIs(t, asn1Pkg, "Enumerated"):
		return false, tagEnum, false, true
	case isBigIntPtr(t):
		return false, tagInteger, false, true
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch u.Kind() {
		case types.Bool:
			return false, tagBoolean, false, true
		case types.Int, types.Int8, types.Int16, types.Int32, types.Int64:
			return false, tagInteger, false, true
		case types.String:
			return false, tagPrintableString, false, true
		}
	case *types.Struct:
		return false, tagSequence, true, true
	case *types.Slice:
		if b, ok := u.Elem().Underlying().(*types.Basic); ok && b.Kind() == types.Uint8 {
			return false, tagOctetString, false, true
		}
		if n, ok := types.Unalias(t).(*types.Named); ok && strings.HasSuffix(n.Obj().Name(), "SET") {
			return false, tagSet, true, true
		}
		return false, tagSequence, true, true
	}
	return false, 0, false, false
}

func intKind(t types.Type) (types.BasicKind, bool) {
	b, ok := t.Underlying().(*types.Basic)
	if !ok {
		return 0, false
	}
	switch b.Kind() {
	case types.Int, types.Int8, types.Int16, types.Int32, types.Int64:
		return b.Kind(), true
	}
	return 0, false
}

// root adds the dispatcher's case for a pointer type ptr decoded with
// params, unless a type it needs cannot be named in the package.
func (g *asn1Gen) root(ptr types.Type, params string) {
	elem := ptr.Underlying().(*types.Pointer).Elem()
	if !g.nameable(ptr) || !g.reachableNameable(elem, map[string]bool{}) {
		return
	}
	name := g.decoder(elem, params)
	pt := g.typ(ptr)
	if _, ok := g.cases[pt]; !ok {
		g.caseOrder = append(g.caseOrder, pt)
	}
	g.cases[pt] = append(g.cases[pt], fmt.Sprintf("\t\tif params == %q {\n\t\t\toffset, err := %s(v, b, 0, 0)\n\t\t\tif err != nil {\n\t\t\t\treturn nil, err\n\t\t\t}\n\t\t\treturn b[offset:], nil\n\t\t}\n", params, name))
}

// reachableNameable checks every type the decoder of t would name.
func (g *asn1Gen) reachableNameable(t types.Type, seen map[string]bool) bool {
	k := types.TypeString(t, nil)
	if seen[k] {
		return true
	}
	seen[k] = true
	if !g.nameable(t) {
		return false
	}
	switch u := t.Underlying().(type) {
	case *types.Struct:
		if namedIs(t, "time", "Time") {
			return true
		}
		for i := 0; i < u.NumFields(); i++ {
			if !u.Field(i).Exported() {
				return true // decoding fails on it, no field is named
			}
		}
		for i := 0; i < u.NumFields(); i++ {
			if !g.reachableNameable(u.Field(i).Type(), seen) {
				return false
			}
		}
	case *types.Slice:
		return g.reachableNameable(u.Elem(), seen)
	}
	return true
}

func (g *asn1Gen) decoder(t types.Type, params string) string {
	key := types.TypeString(t, nil) + "\x00" + params
	if name, ok := g.names[key]; ok {
		return name
	}
	g.n++
	name := fmt.Sprintf("countersignASN1dec%d", g.n)
	g.names[key] = name
	var b strings.Builder
	g.emitDecoder(&b, name, t, parseASN1Params(params))
	g.body.WriteString(b.String())
	return name
}

func (g *asn1Gen) sequenceOf(t types.Type) string {
	key := types.TypeString(t, nil) + "\x00seq"
	if name, ok := g.names[key]; ok {
		return name
	}
	g.n++
	name := fmt.Sprintf("countersignASN1seq%d", g.n)
	g.names[key] = name
	elem := t.Underlying().(*types.Slice).Elem()
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	w("\nfunc %s(bytes []byte, depth int) (ret %s, err error) {\n", name, g.typ(t))
	matchAny, expectedTag, compound, ok := universal(elem)
	if !ok {
		w("\terr = csnasn1.StructuralError{Msg: \"unknown Go type for slice\"}\n\treturn\n}\n")
		g.body.WriteString(b.String())
		return name
	}
	w("\tnumElements := 0\n")
	w("\tfor offset := 0; offset < len(bytes); {\n")
	w("\t\tvar t csnATagAndLength\n\t\tt, offset, err = csnAParseTagAndLength(bytes, offset)\n\t\tif err != nil {\n\t\t\treturn\n\t\t}\n")
	w("\t\tswitch t.tag {\n\t\tcase %d, %d, %d, %d, %d, %d:\n\t\t\tt.tag = %d\n\t\tcase %d, %d:\n\t\t\tt.tag = %d\n\t\t}\n",
		tagIA5String, tagGeneralString, tagT61String, tagUTF8String, tagNumericString, tagBMPString, tagPrintableString,
		tagGeneralizedTime, tagUTCTime, tagUTCTime)
	if !matchAny {
		w("\t\tif t.class != %d || t.isCompound != %v || t.tag != %d {\n\t\t\terr = csnasn1.StructuralError{Msg: \"sequence tag mismatch\"}\n\t\t\treturn\n\t\t}\n", classUniversal, compound, expectedTag)
	}
	w("\t\tif csnAInvalidLength(offset, t.length, len(bytes)) {\n\t\t\terr = csnasn1.SyntaxError{Msg: \"truncated sequence\"}\n\t\t\treturn\n\t\t}\n")
	w("\t\toffset += t.length\n\t\tnumElements++\n\t}\n")
	dec := g.decoder(elem, "")
	w("\tret = make(%s, 0, numElements)\n", g.typ(t))
	w("\toffset := 0\n\tfor i := 0; i < numElements; i++ {\n\t\tvar zero %s\n\t\tret = append(ret, zero)\n", g.typ(elem))
	w("\t\toffset, err = %s(&ret[i], bytes, offset, depth)\n\t\tif err != nil {\n\t\t\treturn\n\t\t}\n\t}\n\treturn\n}\n", dec)
	g.body.WriteString(b.String())
	return name
}

// emitDecoder writes encoding/asn1's parseField for a value of type t with
// params p, every reflect test resolved now.
func (g *asn1Gen) emitDecoder(b *strings.Builder, name string, t types.Type, p asn1Params) {
	w := func(format string, args ...any) { fmt.Fprintf(b, format, args...) }
	T := g.typ(t)
	w("\nfunc %s(v *%s, bytes []byte, initOffset int, depth int) (offset int, err error) {\n", name, T)
	w("\tdepth++\n\tif depth > 10000 {\n\t\treturn initOffset, csnasn1.StructuralError{Msg: \"nesting depth exceeded\"}\n\t}\n")
	w("\toffset = initOffset\n")
	_, isIntKind := intKind(t)
	// setDefaultValue, as code: ok says whether the field was optional.
	setDefault := func(indent string) {
		if p.defaultValue != nil && isIntKind {
			w("%s*v = %s(%d)\n", indent, T, *p.defaultValue)
		}
	}
	w("\tif offset == len(bytes) {\n")
	if p.optional {
		setDefault("\t\t")
	} else {
		w("\t\terr = csnasn1.SyntaxError{Msg: \"sequence truncated\"}\n")
	}
	w("\t\treturn\n\t}\n")
	// optionalOrErr: the tags did not match; an optional field keeps its
	// default and the offset.
	optionalOrErr := func(indent, msg string) {
		if p.optional {
			setDefault(indent)
			w("%soffset = initOffset\n", indent)
		} else {
			w("%serr = csnasn1.StructuralError{Msg: %q}\n", indent, msg)
		}
		w("%sreturn\n", indent)
	}
	if it, ok := t.Underlying().(*types.Interface); ok && it.NumMethods() == 0 {
		w("\tvar t csnATagAndLength\n\tt, offset, err = csnAParseTagAndLength(bytes, offset)\n\tif err != nil {\n\t\treturn\n\t}\n")
		w("\tif csnAInvalidLength(offset, t.length, len(bytes)) {\n\t\terr = csnasn1.SyntaxError{Msg: \"data truncated\"}\n\t\treturn\n\t}\n")
		w("\tvar result any\n\tif !t.isCompound && t.class == %d {\n\t\tinnerBytes := bytes[offset : offset+t.length]\n\t\tswitch t.tag {\n", classUniversal)
		for _, c := range []struct {
			tag int
			fn  string
		}{{tagBoolean, "csnAParseBool"}, {tagPrintableString, "csnAParsePrintableString"}, {tagNumericString, "csnAParseNumericString"},
			{tagIA5String, "csnAParseIA5String"}, {tagT61String, "csnAParseT61String"}, {tagUTF8String, "csnAParseUTF8String"},
			{tagInteger, "csnAParseInt64"}, {tagBitString, "csnAParseBitString"}, {tagOID, "csnAParseObjectIdentifier"},
			{tagUTCTime, "csnAParseUTCTime"}, {tagGeneralizedTime, "csnAParseGeneralizedTime"}, {tagBMPString, "csnAParseBMPString"}} {
			w("\t\tcase %d:\n\t\t\tresult, err = %s(innerBytes)\n", c.tag, c.fn)
		}
		w("\t\tcase %d:\n\t\t\tresult = innerBytes\n\t\t}\n\t}\n", tagOctetString)
		w("\toffset += t.length\n\tif err != nil {\n\t\treturn\n\t}\n\tif result != nil {\n\t\t*v = %s(result)\n\t}\n\treturn\n}\n", T)
		return
	}
	w("\tvar t csnATagAndLength\n\tt, offset, err = csnAParseTagAndLength(bytes, offset)\n\tif err != nil {\n\t\treturn\n\t}\n")
	isRawValue := namedIs(t, asn1Pkg, "RawValue")
	isFlag := namedIs(t, asn1Pkg, "Flag")
	if p.explicit {
		expectedClass := classContext
		if p.application {
			expectedClass = classApplication
		}
		w("\tif offset == len(bytes) {\n\t\terr = csnasn1.StructuralError{Msg: \"explicit tag has no child\"}\n\t\treturn\n\t}\n")
		w("\tif t.class == %d && t.tag == %d && (t.length == 0 || t.isCompound) {\n", expectedClass, *p.tag)
		if !isRawValue {
			w("\t\tif t.length > 0 {\n\t\t\tt, offset, err = csnAParseTagAndLength(bytes, offset)\n\t\t\tif err != nil {\n\t\t\t\treturn\n\t\t\t}\n\t\t} else {\n")
			if isFlag {
				w("\t\t\t*v = true\n\t\t\treturn\n")
			} else {
				w("\t\t\terr = csnasn1.StructuralError{Msg: \"zero length explicit tag was not an asn1.Flag\"}\n\t\t\treturn\n")
			}
			w("\t\t}\n")
		}
		w("\t} else {\n")
		optionalOrErr("\t\t", "explicitly tagged member didn't match")
		w("\t}\n")
	}
	matchAny, universalTag, compound, ok := universal(t)
	if !ok {
		w("\terr = csnasn1.StructuralError{Msg: %q}\n\treturn\n}\n", "unknown Go type: "+types.TypeString(t, (*types.Package).Name))
		return
	}
	w("\tuniversalTag := %d\n", universalTag)
	if universalTag == tagPrintableString {
		w("\tif t.class == %d {\n\t\tswitch t.tag {\n\t\tcase %d, %d, %d, %d, %d, %d:\n\t\t\tuniversalTag = t.tag\n\t\t}\n\t}", classUniversal,
			tagIA5String, tagGeneralString, tagT61String, tagUTF8String, tagNumericString, tagBMPString)
		if p.stringType != 0 {
			w(" else {\n\t\tuniversalTag = %d\n\t}", p.stringType)
		}
		w("\n")
	}
	if universalTag == tagUTCTime {
		w("\tif t.class == %d {\n\t\tif t.tag == %d {\n\t\t\tuniversalTag = t.tag\n\t\t}\n\t}", classUniversal, tagGeneralizedTime)
		if p.timeType != 0 {
			w(" else {\n\t\tuniversalTag = %d\n\t}", p.timeType)
		}
		w("\n")
	}
	if p.set {
		w("\tuniversalTag = %d\n", tagSet)
	}
	matchAnyClassAndTag := matchAny
	expectedClass, expectedTag := strconv.Itoa(classUniversal), "universalTag"
	if !p.explicit && p.tag != nil {
		expectedClass, expectedTag, matchAnyClassAndTag = strconv.Itoa(classContext), strconv.Itoa(*p.tag), false
	}
	if !p.explicit && p.application && p.tag != nil {
		expectedClass, expectedTag, matchAnyClassAndTag = strconv.Itoa(classApplication), strconv.Itoa(*p.tag), false
	}
	if !p.explicit && p.private && p.tag != nil {
		expectedClass, expectedTag, matchAnyClassAndTag = strconv.Itoa(classPrivate), strconv.Itoa(*p.tag), false
	}
	var conds []string
	if !matchAnyClassAndTag {
		conds = append(conds, fmt.Sprintf("(t.class != %s || t.tag != %s)", expectedClass, expectedTag))
	}
	if !matchAny {
		conds = append(conds, fmt.Sprintf("t.isCompound != %v", compound))
	}
	w("\t_ = universalTag\n")
	if len(conds) > 0 {
		w("\tif %s {\n", strings.Join(conds, " || "))
		optionalOrErr("\t\t", "tags don't match")
		w("\t}\n")
	}
	w("\tif csnAInvalidLength(offset, t.length, len(bytes)) {\n\t\terr = csnasn1.SyntaxError{Msg: \"data truncated\"}\n\t\treturn\n\t}\n")
	w("\tinnerBytes := bytes[offset : offset+t.length]\n\toffset += t.length\n\t_ = innerBytes\n")
	switch {
	case isRawValue:
		w("\t*v = csnasn1.RawValue{Class: t.class, Tag: t.tag, IsCompound: t.isCompound, Bytes: innerBytes, FullBytes: bytes[initOffset:offset]}\n\treturn\n}\n")
		return
	case namedIs(t, asn1Pkg, "ObjectIdentifier"):
		w("\t*v, err = csnAParseObjectIdentifier(innerBytes)\n\treturn\n}\n")
		return
	case namedIs(t, asn1Pkg, "BitString"):
		w("\t*v, err = csnAParseBitString(innerBytes)\n\treturn\n}\n")
		return
	case namedIs(t, "time", "Time"):
		w("\tif universalTag == %d {\n\t\t*v, err = csnAParseUTCTime(innerBytes)\n\t\treturn\n\t}\n\t*v, err = csnAParseGeneralizedTime(innerBytes)\n\treturn\n}\n", tagUTCTime)
		return
	case namedIs(t, asn1Pkg, "Enumerated"):
		w("\tparsedInt, err1 := csnAParseInt32(innerBytes)\n\tif err1 == nil {\n\t\t*v = csnasn1.Enumerated(parsedInt)\n\t}\n\terr = err1\n\treturn\n}\n")
		return
	case isFlag:
		w("\t*v = true\n\treturn\n}\n")
		return
	case isBigIntPtr(t):
		w("\tparsedInt, err1 := csnAParseBigInt(innerBytes)\n\tif err1 == nil {\n\t\t*v = parsedInt\n\t}\n\terr = err1\n\treturn\n}\n")
		return
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch u.Kind() {
		case types.Bool:
			w("\tparsedBool, err1 := csnAParseBool(innerBytes)\n\tif err1 == nil {\n\t\t*v = %s(parsedBool)\n\t}\n\terr = err1\n\treturn\n}\n", T)
			return
		case types.Int32:
			w("\tparsedInt, err1 := csnAParseInt32(innerBytes)\n\tif err1 == nil {\n\t\t*v = %s(parsedInt)\n\t}\n\terr = err1\n\treturn\n}\n", T)
			return
		case types.Int, types.Int64:
			w("\tparsedInt, err1 := csnAParseInt64(innerBytes)\n\tif err1 == nil {\n\t\t*v = %s(parsedInt)\n\t}\n\terr = err1\n\treturn\n}\n", T)
			return
		case types.String:
			w("\tvar s string\n\tswitch universalTag {\n")
			for _, c := range []struct {
				tag int
				fn  string
			}{{tagPrintableString, "csnAParsePrintableString"}, {tagNumericString, "csnAParseNumericString"},
				{tagIA5String, "csnAParseIA5String"}, {tagT61String, "csnAParseT61String"}, {tagUTF8String, "csnAParseUTF8String"},
				{tagGeneralString, "csnAParseT61String"}, {tagBMPString, "csnAParseBMPString"}} {
				w("\tcase %d:\n\t\ts, err = %s(innerBytes)\n", c.tag, c.fn)
			}
			w("\tdefault:\n\t\terr = csnasn1.SyntaxError{Msg: \"internal error: unknown string type\"}\n\t}\n")
			w("\tif err == nil {\n\t\t*v = %s(s)\n\t}\n\treturn\n}\n", T)
			return
		}
	case *types.Struct:
		for i := 0; i < u.NumFields(); i++ {
			if !u.Field(i).Exported() {
				w("\terr = csnasn1.StructuralError{Msg: \"struct contains unexported fields\"}\n\treturn\n}\n")
				return
			}
		}
		start := 0
		if u.NumFields() > 0 && namedIs(u.Field(0).Type(), asn1Pkg, "RawContent") {
			w("\tv.%s = csnasn1.RawContent(bytes[initOffset:offset])\n", u.Field(0).Name())
			start = 1
		}
		w("\tinnerOffset := 0\n\t_ = innerOffset\n")
		for i := start; i < u.NumFields(); i++ {
			f := u.Field(i)
			dec := g.decoder(f.Type(), reflect.StructTag(u.Tag(i)).Get("asn1"))
			w("\tinnerOffset, err = %s(&v.%s, innerBytes, innerOffset, depth)\n\tif err != nil {\n\t\treturn\n\t}\n", dec, f.Name())
		}
		w("\treturn\n}\n")
		return
	case *types.Slice:
		if e, ok := u.Elem().Underlying().(*types.Basic); ok && e.Kind() == types.Uint8 {
			w("\t*v = make(%s, len(innerBytes))\n\tcopy(*v, innerBytes)\n\treturn\n}\n", T)
			return
		}
		seq := g.sequenceOf(t)
		w("\tnewSlice, err1 := %s(innerBytes, depth)\n\tif err1 == nil {\n\t\t*v = newSlice\n\t}\n\terr = err1\n\treturn\n}\n", seq)
		return
	}
	w("\terr = csnasn1.StructuralError{Msg: %q}\n\treturn\n}\n", "unsupported: "+types.TypeString(t, (*types.Package).Name))
}

// file is the generated source, or "" when no root type was kept.
func (g *asn1Gen) file() string {
	if len(g.cases) == 0 || g.bad {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "// Code generated by countersign for the model (#356). DO NOT EDIT.\n\npackage %s\n\nimport (\n", g.pkg.Name())
	std := map[string]string{"encoding/asn1": "csnasn1", "math/big": "csnbig", "errors": "csnerrors", "fmt": "csnfmt", "math": "csnmath", "time": "csntime", "unicode/utf16": "csnutf16", "unicode/utf8": "csnutf8"}
	var paths []string
	for p := range std {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		fmt.Fprintf(&b, "\t%s %q\n", std[p], p)
	}
	var others []string
	for p := range g.imports {
		others = append(others, p)
	}
	sort.Strings(others)
	for _, p := range others {
		fmt.Fprintf(&b, "\t%s %q\n", g.imports[p], p)
	}
	b.WriteString(")\n\n")
	// Every import is used once, whatever the decoders need.
	b.WriteString("var _ = csnfmt.Sprintf\nvar _ = csnmath.MaxInt\nvar _ csntime.Time\nvar _ = csnutf16.Decode\nvar _ = csnutf8.ValidString\nvar _ csnbig.Int\n\n")
	fmt.Fprintf(&b, "func %s(b []byte, val any) ([]byte, error) {\n\treturn %s(b, val, \"\")\n}\n\n", asn1Dispatch2, asn1Dispatch)
	fmt.Fprintf(&b, "func %s(b []byte, val any, params string) ([]byte, error) {\n\tswitch v := val.(type) {\n", asn1Dispatch)
	for _, pt := range g.caseOrder {
		fmt.Fprintf(&b, "\tcase %s:\n\t\tif v == nil {\n\t\t\treturn nil, csnerrors.New(\"asn1: Unmarshal recipient value is nil\")\n\t\t}\n", pt)
		for _, c := range g.cases[pt] {
			b.WriteString(c)
		}
	}
	b.WriteString("\t}\n\treturn csnasn1.UnmarshalWithParams(b, val, params)\n}\n")
	b.WriteString(g.body.String())
	b.WriteString("\n")
	// The helpers, after their header comment.
	h := asn1Helpers
	if i := strings.Index(h, "\ntype "); i >= 0 {
		h = h[i+1:]
	}
	b.WriteString(h)
	return b.String()
}
