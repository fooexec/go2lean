// Package chain stores attack chains and instantiates them on a target.
//
// A chain is a repository- and function-independent description of how
// attacker-controlled data reaches a dangerous operation: a source, the
// transformations that carry it, the guards that are supposed to stop it,
// and a sink. The slots name classes of sources, transforms, guards and
// sinks, never a project's functions. A binding maps those classes to one
// target's concrete features (function names, parameter roles and kinds),
// and the scanner looks for the instantiated source-to-sink paths in the
// target's LLVM IR.
//
// An instance records a known defect (a CVE, a fix commit, an issue) as a
// chain, with OSV's range model: the commits or versions where it was
// introduced and fixed. See the attack-chains repository's media/versioning.md.
package chain

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

// SchemaVersion is the version of the records this package reads.
const SchemaVersion = "1"

// Layers a chain belongs to. They mirror docs/specs: a general chain is
// about any language, a format chain about the structure of a container or
// bitstream, a language chain about a language's memory model, and a
// binding chain about how one target spells the slots.
const (
	LayerGeneral = "general"
	LayerFormat  = "format"
	LayerLang    = "language"
	LayerBinding = "binding"
)

// Catalog is the set of chains, with no project and no function in them.
type Catalog struct {
	SchemaVersion string  `json:"schema_version"`
	Chains        []Chain `json:"chains"`
}

// Chain is one attack chain in abstract terms.
type Chain struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Layer       string   `json:"layer"`
	AppliesTo   []string `json:"applies_to,omitempty"`
	Impact      []string `json:"impact"`
	CWE         []string `json:"cwe,omitempty"`
	Harm        string   `json:"harm"`
	Slots       Slots    `json:"slots"`
	ThreatModel string   `json:"threat_model"`
	Oracle      string   `json:"oracle"`
	SpecSketch  string   `json:"spec_sketch,omitempty"`
	Pitfalls    []string `json:"pitfalls,omitempty"`
}

// Slots are the abstract roles of a chain. A source produces the value, a
// transform changes it (an index, a length, a size), a guard is the check
// that must dominate the sink, and a sink consumes it.
type Slots struct {
	Source    []string `json:"source"`
	Transform []string `json:"transform,omitempty"`
	Guard     []string `json:"guard,omitempty"`
	Sink      []string `json:"sink"`
}

// Binding maps the slot classes to a target's concrete features.
type Binding struct {
	SchemaVersion string        `json:"schema_version"`
	Project       string        `json:"project"`
	Repo          string        `json:"repo,omitempty"`
	CFlags        []string      `json:"cflags,omitempty"`
	Sources       []Feature     `json:"sources"`
	Sinks         []SinkFeature `json:"sinks"`
	Guards        []Feature     `json:"guards"`
}

// Feature is a named source or guard. Kind is a scanner-level feature
// ("pointer-param", "int-param") for sources that are not function calls.
type Feature struct {
	Class string   `json:"class"`
	Names []string `json:"names,omitempty"`
	Kind  string   `json:"kind,omitempty"`
}

// SinkFeature is a named sink and which argument carries the dangerous
// value. The argument fields are pointers because 0 is a valid argument
// index: nil means "not this role". Effect is one of write, read, alloc or
// free.
type SinkFeature struct {
	Class   string   `json:"class"`
	Names   []string `json:"names,omitempty"`
	Kind    string   `json:"kind,omitempty"`
	SizeArg *int     `json:"size_arg,omitempty"`
	DstArg  *int     `json:"dst_arg,omitempty"`
	SrcArg  *int     `json:"src_arg,omitempty"`
	Arg     *int     `json:"arg,omitempty"`
	Effect  string   `json:"effect"`
}

// ArgIndex returns the index of the configured argument role.
func (s SinkFeature) ArgIndex(role string) (int, bool) {
	var p *int
	switch role {
	case "size":
		p = s.SizeArg
	case "dst":
		p = s.DstArg
	case "src":
		p = s.SrcArg
	case "arg":
		p = s.Arg
	}
	if p == nil {
		return 0, false
	}
	return *p, true
}

// Instances is the evidence for one target: known defects, each tied to a
// chain and to the ranges without and with its fix.
type Instances struct {
	SchemaVersion string     `json:"schema_version"`
	Project       string     `json:"project"`
	Repo          string     `json:"repo,omitempty"`
	Instances     []Instance `json:"instances"`
}

// Instance is one known defect as a chain.
type Instance struct {
	ID       string            `json:"id"`
	Chain    string            `json:"chain"`
	Defect   Defect            `json:"defect"`
	Bindings map[string]string `json:"bindings,omitempty"`
	Ranges   []Range           `json:"ranges"`
	// Versions are the affected versions OSV lists for a SEMVER or
	// ECOSYSTEM range. GIT ranges are answered from the commit graph and
	// do not use them.
	Versions     []string      `json:"versions,omitempty"`
	FixRefs      []string      `json:"fix_refs,omitempty"`
	Verification *Verification `json:"verification,omitempty"`
	Provenance   Provenance    `json:"provenance"`
}

// Defect identifies the known bug.
type Defect struct {
	IDs        []string `json:"ids"`
	Kind       string   `json:"kind,omitempty"` // advisory, issue, commit, manual
	CWE        []string `json:"cwe,omitempty"`
	Impact     []string `json:"impact,omitempty"`
	Summary    string   `json:"summary,omitempty"`
	References []string `json:"references,omitempty"`
}

// Range is OSV's affected range, with the same type and event names.
type Range struct {
	Type   string  `json:"type"` // GIT, SEMVER or ECOSYSTEM
	Repo   string  `json:"repo,omitempty"`
	Events []Event `json:"events"`
}

// Event is one OSV range event. Commit hashes for GIT, versions for the
// other range types; "0" introduced means the beginning of history.
type Event struct {
	Introduced   string `json:"introduced,omitempty"`
	Fixed        string `json:"fixed,omitempty"`
	LastAffected string `json:"last_affected,omitempty"`
	Limit        string `json:"limit,omitempty"`
}

// Verification records the calibration of the chain: the revision on which
// it must be present and the one on which it is fixed.
type Verification struct {
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
	Note   string `json:"note,omitempty"`
}

// Provenance says where an instance came from.
type Provenance struct {
	Source    string `json:"source,omitempty"`
	FetchedAt string `json:"fetched_at,omitempty"`
	Note      string `json:"note,omitempty"`
}

// LoadCatalog reads and validates a catalog.
func LoadCatalog(path string) (*Catalog, error) {
	var c Catalog
	if err := loadJSON(path, &c); err != nil {
		return nil, err
	}
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

// LoadBinding reads and validates a binding.
func LoadBinding(path string) (*Binding, error) {
	var b Binding
	if err := loadJSON(path, &b); err != nil {
		return nil, err
	}
	if err := b.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &b, nil
}

// LoadInstances reads and validates the instances of a target.
func LoadInstances(path string) (*Instances, error) {
	var in Instances
	if err := loadJSON(path, &in); err != nil {
		return nil, err
	}
	if err := in.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &in, nil
}

func loadJSON(path string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// Validate checks what a typo would otherwise hide: unique ids, known
// layers, non-empty slots, and sinks whose arguments are not all -1.
func (c *Catalog) Validate() error {
	if c.SchemaVersion != SchemaVersion {
		return fmt.Errorf("catalog: schema_version %q, want %q", c.SchemaVersion, SchemaVersion)
	}
	if len(c.Chains) == 0 {
		return fmt.Errorf("catalog: no chains")
	}
	seen := map[string]bool{}
	for i := range c.Chains {
		ch := &c.Chains[i]
		if ch.ID == "" {
			return fmt.Errorf("catalog: chain %d has no id", i)
		}
		if seen[ch.ID] {
			return fmt.Errorf("catalog: duplicate chain %q", ch.ID)
		}
		seen[ch.ID] = true
		switch ch.Layer {
		case LayerGeneral, LayerFormat, LayerLang, LayerBinding:
		default:
			return fmt.Errorf("catalog: chain %q: unknown layer %q", ch.ID, ch.Layer)
		}
		if len(ch.Slots.Source) == 0 || len(ch.Slots.Sink) == 0 {
			return fmt.Errorf("catalog: chain %q: source and sink slots are required", ch.ID)
		}
		if len(ch.Impact) == 0 {
			return fmt.Errorf("catalog: chain %q: impact is required", ch.ID)
		}
	}
	return nil
}

// Validate checks a binding.
func (b *Binding) Validate() error {
	if b.SchemaVersion != SchemaVersion {
		return fmt.Errorf("binding: schema_version %q, want %q", b.SchemaVersion, SchemaVersion)
	}
	if b.Project == "" {
		return fmt.Errorf("binding: project is required")
	}
	if len(b.Sources) == 0 || len(b.Sinks) == 0 {
		return fmt.Errorf("binding: sources and sinks are required")
	}
	for i, s := range b.Sources {
		if s.Class == "" {
			return fmt.Errorf("binding: source %d has no class", i)
		}
		if len(s.Names) == 0 && s.Kind == "" {
			return fmt.Errorf("binding: source %q has neither names nor kind", s.Class)
		}
	}
	for i, s := range b.Sinks {
		if s.Class == "" {
			return fmt.Errorf("binding: sink %d has no class", i)
		}
		if len(s.Names) == 0 && s.Kind == "" {
			return fmt.Errorf("binding: sink %q has neither names nor kind", s.Class)
		}
		switch s.Effect {
		case "write", "read", "alloc", "free":
		default:
			return fmt.Errorf("binding: sink %q: effect %q (want write, read, alloc or free)", s.Class, s.Effect)
		}
		if s.SizeArg == nil && s.DstArg == nil && s.SrcArg == nil && s.Arg == nil && s.Kind == "" {
			return fmt.Errorf("binding: sink %q: no argument role (size_arg, dst_arg, src_arg or arg)", s.Class)
		}
	}
	return nil
}

// Validate checks the instances against the chain ids they name.
func (in *Instances) Validate() error {
	if in.SchemaVersion != SchemaVersion {
		return fmt.Errorf("instances: schema_version %q, want %q", in.SchemaVersion, SchemaVersion)
	}
	seen := map[string]bool{}
	for i, inst := range in.Instances {
		if inst.ID == "" {
			return fmt.Errorf("instances: instance %d has no id", i)
		}
		if seen[inst.ID] {
			return fmt.Errorf("instances: duplicate instance %q", inst.ID)
		}
		seen[inst.ID] = true
		if inst.Chain == "" {
			return fmt.Errorf("instances: %q: chain is required", inst.ID)
		}
		if len(inst.Ranges) == 0 {
			return fmt.Errorf("instances: %q: at least one range is required", inst.ID)
		}
		for j, r := range inst.Ranges {
			switch r.Type {
			case "GIT", "SEMVER", "ECOSYSTEM":
			default:
				return fmt.Errorf("instances: %q: range %d: type %q", inst.ID, j, r.Type)
			}
			if len(r.Events) == 0 {
				return fmt.Errorf("instances: %q: range %d has no events", inst.ID, j)
			}
			introduced := false
			for k, e := range r.Events {
				if e.Introduced != "" {
					introduced = true
				}
				if e.Introduced == "" && e.Fixed == "" && e.LastAffected == "" && e.Limit == "" {
					return fmt.Errorf("instances: %q: range %d event %d is empty", inst.ID, j, k)
				}
			}
			if !introduced {
				return fmt.Errorf("instances: %q: range %d has no introduced event", inst.ID, j)
			}
		}
	}
	return nil
}

// Chain returns the chain with id, or nil.
func (c *Catalog) Chain(id string) *Chain {
	for i := range c.Chains {
		if c.Chains[i].ID == id {
			return &c.Chains[i]
		}
	}
	return nil
}

// CheckInstances refuses an instances file that names a chain the catalog
// does not have.
func (c *Catalog) CheckInstances(in *Instances) error {
	for _, inst := range in.Instances {
		if c.Chain(inst.Chain) == nil {
			return fmt.Errorf("instances: %q names unknown chain %q", inst.ID, inst.Chain)
		}
	}
	return nil
}

// NameMatches reports whether an IR symbol name is a feature: exact, or a
// prefix followed by a dot, which covers LLVM intrinsics such as
// llvm.memcpy.p0.p0.i64 for the feature llvm.memcpy.
func NameMatches(name, feature string) bool {
	return name == feature || strings.HasPrefix(name, feature+".")
}

// SourceRegistry maps an IR symbol to the source classes it can seed.
func (b *Binding) SourceRegistry() map[string][]string {
	m := map[string][]string{}
	for _, s := range b.Sources {
		for _, n := range s.Names {
			m[n] = appendUnique(m[n], s.Class)
		}
	}
	return m
}

// SinkRegistry maps an IR symbol to the sink features it can be.
func (b *Binding) SinkRegistry() map[string][]SinkFeature {
	m := map[string][]SinkFeature{}
	for _, s := range b.Sinks {
		for _, n := range s.Names {
			m[n] = append(m[n], s)
		}
	}
	return m
}

// GuardRegistry maps an IR symbol to the guard classes it can be.
func (b *Binding) GuardRegistry() map[string][]string {
	m := map[string][]string{}
	for _, g := range b.Guards {
		for _, n := range g.Names {
			m[n] = appendUnique(m[n], g.Class)
		}
	}
	return m
}

func appendUnique(xs []string, x string) []string {
	for _, y := range xs {
		if y == x {
			return xs
		}
	}
	return append(xs, x)
}

// ImpactMatches reports whether a chain with have can answer want. "rce" is
// an alias for a write that can corrupt memory: a crash alone does not
// prove code execution, and the report says so.
func ImpactMatches(have []string, want string) bool {
	for _, h := range have {
		if h == want {
			return true
		}
		if want == "rce" && (h == "oob-write" || h == "memory-write" || h == "code-execution-precondition") {
			return true
		}
	}
	return false
}

// ChainIDs returns the ids of chains that can answer want and have a
// source and a sink the binding instantiates.
func (c *Catalog) ChainIDs(b *Binding, wantImpact, only string) []string {
	src := b.SourceRegistry()
	classes := map[string]bool{}
	for _, cs := range src {
		for _, cl := range cs {
			classes[cl] = true
		}
	}
	for _, s := range b.Sinks {
		classes[s.Class] = true
	}
	var ids []string
	for _, ch := range c.Chains {
		if only != "" && ch.ID != only {
			continue
		}
		if wantImpact != "" && !ImpactMatches(ch.Impact, wantImpact) {
			continue
		}
		ok := false
		for _, s := range ch.Slots.Source {
			if classes[s] {
				ok = true
			}
		}
		if !ok {
			continue
		}
		ok = false
		for _, s := range ch.Slots.Sink {
			if classes[s] {
				ok = true
			}
		}
		if ok {
			ids = append(ids, ch.ID)
		}
	}
	sort.Strings(ids)
	return ids
}
