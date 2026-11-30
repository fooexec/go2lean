// Package asn1model decodes types that cover encoding/asn1's cases, for
// the generated decoders' differential test (#356, TestASN1Model).
package asn1model

import (
	"encoding/asn1"
	"math/big"
	"time"
)

type Inner struct {
	Raw     asn1.RawContent
	N       int
	Small   int32
	Big     *big.Int
	OK      bool
	Name    string
	IA5     string `asn1:"ia5"`
	UTF     string `asn1:"utf8,optional"`
	Octets  []byte
	OID     asn1.ObjectIdentifier
	Bits    asn1.BitString
	Enum    asn1.Enumerated
	When    time.Time
	Gen     time.Time `asn1:"generalized,optional"`
	Version int       `asn1:"optional,explicit,default:1,tag:0"`
	Flag    asn1.Flag `asn1:"optional,tag:1"`
	Any     any       `asn1:"optional"`
}

type IntSET []int

type Outer struct {
	Inner  Inner
	List   []Inner         `asn1:"optional,explicit,tag:2"`
	Names  []string        `asn1:"optional,tag:3"`
	Set    IntSET          `asn1:"optional"`
	SetTag []int           `asn1:"set,optional"`
	Value  asn1.RawValue   `asn1:"optional"`
	App    int             `asn1:"optional,application,tag:5"`
	Priv   int             `asn1:"optional,private,tag:6"`
	Exp    asn1.RawValue   `asn1:"optional,explicit,tag:7"`
	Tail   []asn1.RawValue `asn1:"optional"`
}

type hidden struct {
	A int
	b int
}

// Decode decodes b as each root type, as a caller of asn1.Unmarshal does.
func Decode(b []byte) []error {
	var o Outer
	var i Inner
	var h hidden
	var n int
	var s []byte
	_, e1 := asn1.Unmarshal(b, &o)
	_, e2 := asn1.Unmarshal(b, &i)
	_, e3 := asn1.Unmarshal(b, &h)
	_, e4 := asn1.UnmarshalWithParams(b, &n, "tag:4")
	_, e5 := asn1.UnmarshalWithParams(b, &s, "explicit,tag:0")
	return []error{e1, e2, e3, e4, e5}
}
