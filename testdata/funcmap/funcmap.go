// Package funcmap is a table of constructors built by the package
// initializer, as miekg/dns's TypeToRR (#353).
package funcmap

type RR interface {
	Len() int
	Hdr() *Header
}

type Header struct{ T uint16 }

type A struct {
	H  Header
	IP [4]byte
}

func (a *A) Len() int      { return 4 }
func (a *A) Hdr() *Header  { return &a.H }

type MX struct {
	H    Header
	Pref uint16
	Host string
}

func (m *MX) Len() int     { return 2 + len(m.Host) + 1 }
func (m *MX) Hdr() *Header { return &m.H }

var TypeToRR = map[uint16]func() RR{
	1:  func() RR { return new(A) },
	15: func() RR { return new(MX) },
}

// Size returns the length of an empty record of type t, or -1.
func Size(t uint16) int {
	f, ok := TypeToRR[t]
	if !ok {
		return -1
	}
	r := f()
	r.Hdr().T = t
	return r.Len()
}
