package chain

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// States of a version-liveness question. "unknown" is not "safe": it means
// the checkout cannot answer (a commit is missing, or the range is in a
// version scheme the checkout does not carry).
const (
	StateAffected = "affected"
	StateFixed    = "fixed"
	StateUnknown  = "unknown"
)

// Liveness is the answer for one instance at one revision.
type Liveness struct {
	State  string       `json:"state"`
	Reason string       `json:"reason"`
	Ranges []RangeState `json:"ranges,omitempty"`
}

// RangeState is the answer for one OSV range.
type RangeState struct {
	Index  int    `json:"index"`
	Type   string `json:"type"`
	State  string `json:"state"`
	Reason string `json:"reason"`
}

// Git answers questions about a target's history. Its caches make a scan
// over many instances one walk, not one subprocess per commit.
type Git struct {
	Dir     string
	Remote  string // origin by default
	anc     map[[2]string]bool
	has     map[string]bool
	resolve map[string]string
}

// NewGit makes a history reader for a checkout.
func NewGit(dir string) *Git {
	return &Git{Dir: dir, Remote: "origin", anc: map[[2]string]bool{}, has: map[string]bool{}, resolve: map[string]string{}}
}

func (g *Git) run(args ...string) (string, int, error) {
	cmd := exec.Command("git", append([]string{"-C", g.Dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			return "", -1, err
		}
	}
	if code != 0 && code != 1 {
		return strings.TrimSpace(errb.String()), code, fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), code, nil
}

// Resolve turns a revision (a hash, a tag or a branch) into a full commit
// hash.
func (g *Git) Resolve(rev string) (string, error) {
	if s, ok := g.resolve[rev]; ok {
		return s, nil
	}
	out, code, err := g.run("rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return "", err
	}
	if code != 0 || out == "" {
		return "", fmt.Errorf("revision %q not found in %s", rev, g.Dir)
	}
	g.resolve[rev] = out
	return out, nil
}

// Has reports whether a commit is in the checkout.
func (g *Git) Has(sha string) bool {
	if v, ok := g.has[sha]; ok {
		return v
	}
	_, code, err := g.run("cat-file", "-e", sha+"^{commit}")
	ok := err == nil && code == 0
	g.has[sha] = ok
	return ok
}

// Fetch tries to bring a missing commit into a shallow checkout. It is the
// only operation that changes the target's repository.
func (g *Git) Fetch(sha string) error {
	if g.Has(sha) {
		return nil
	}
	_, _, err := g.run("fetch", "--depth=2", g.Remote, sha)
	if err != nil {
		return err
	}
	delete(g.has, sha)
	if !g.Has(sha) {
		return fmt.Errorf("fetch %s did not add the commit", sha)
	}
	return nil
}

// IsAncestor reports whether a is an ancestor of b (or equal).
func (g *Git) IsAncestor(a, b string) (bool, error) {
	key := [2]string{a, b}
	if v, ok := g.anc[key]; ok {
		return v, nil
	}
	_, code, err := g.run("merge-base", "--is-ancestor", a, b)
	if err != nil {
		return false, err
	}
	switch code {
	case 0:
		g.anc[key] = true
		return true, nil
	case 1:
		g.anc[key] = false
		return false, nil
	}
	return false, fmt.Errorf("merge-base --is-ancestor %s %s: exit %d", a, b, code)
}

// TagsContaining lists the tags whose history contains a commit. It is the
// matrix view: which releases got the fix.
func (g *Git) TagsContaining(sha string) ([]string, error) {
	out, code, err := g.run("tag", "--contains", sha)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("tag --contains %s: exit %d", sha, code)
	}
	if out == "" {
		return nil, nil
	}
	return strings.Fields(out), nil
}

// ResolveVersion tries the spellings a project uses for a release: the
// string as given, then n<v>, v<v> and <v> with a leading v or n stripped.
func (g *Git) ResolveVersion(v string) (string, string, error) {
	cands := []string{v}
	for _, p := range []string{"n", "v"} {
		if !strings.HasPrefix(v, p) {
			cands = append(cands, p+v)
		}
	}
	for _, c := range cands {
		if sha, err := g.Resolve(c); err == nil {
			return sha, c, nil
		}
	}
	return "", "", fmt.Errorf("version %q: no commit tag named it in %s", v, g.Dir)
}

// LiveAt answers whether an instance is present at a revision. GIT ranges
// are evaluated over the commit graph; SEMVER and ECOSYSTEM ranges can
// only be answered when the caller gives the target's version string and
// the instance lists it, because the checkout has no semver order.
func LiveAt(g *Git, target string, inst Instance, targetVersion string) Liveness {
	var rs []RangeState
	var affected, unknown bool
	for i, r := range inst.Ranges {
		st, reason, err := rangeState(g, target, r, targetVersion, inst.Versions)
		if err != nil {
			st, reason = StateUnknown, err.Error()
		}
		rs = append(rs, RangeState{Index: i, Type: r.Type, State: st, Reason: reason})
		switch st {
		case StateAffected:
			affected = true
		case StateUnknown:
			unknown = true
		}
	}
	l := Liveness{Ranges: rs}
	switch {
	case affected:
		l.State = StateAffected
		l.Reason = firstReason(rs, StateAffected)
	case unknown:
		l.State = StateUnknown
		l.Reason = firstReason(rs, StateUnknown)
	default:
		l.State = StateFixed
		l.Reason = firstReason(rs, StateFixed)
	}
	return l
}

func firstReason(rs []RangeState, state string) string {
	for _, r := range rs {
		if r.State == state && r.Reason != "" {
			return r.Reason
		}
	}
	return ""
}

func rangeState(g *Git, target string, r Range, targetVersion string, versions []string) (string, string, error) {
	if r.Type != "GIT" {
		if targetVersion == "" {
			return StateUnknown, "a " + r.Type + " range needs the target's version string", nil
		}
		for _, v := range versions {
			if v == targetVersion {
				return StateAffected, "version " + v + " is listed as affected", nil
			}
		}
		return StateUnknown, "version " + targetVersion + " is not in the instance's listed versions", nil
	}
	affected, known := false, true
	reason := "no event applies"
	for _, e := range r.Events {
		switch {
		case e.Introduced != "":
			if e.Introduced == "0" {
				affected, reason = true, "introduced at the beginning of history"
				continue
			}
			if !g.Has(e.Introduced) {
				known, reason = false, "introduced commit "+short(e.Introduced)+" is not in the checkout"
				continue
			}
			anc, err := g.IsAncestor(e.Introduced, target)
			if err != nil {
				return StateUnknown, "", err
			}
			affected = anc
			if anc {
				reason = "target contains introduced commit " + short(e.Introduced)
			} else {
				reason = "target predates or diverges from introduced commit " + short(e.Introduced)
			}
		case e.Fixed != "":
			if !affected {
				continue
			}
			if !g.Has(e.Fixed) {
				known, reason = false, "fix commit "+short(e.Fixed)+" is not in the checkout (fetch it)"
				continue
			}
			anc, err := g.IsAncestor(e.Fixed, target)
			if err != nil {
				return StateUnknown, "", err
			}
			if anc {
				affected, reason = false, "target contains fix commit "+short(e.Fixed)
			} else {
				reason = "target does not contain fix commit " + short(e.Fixed)
			}
		case e.LastAffected != "":
			if !affected {
				continue
			}
			if !g.Has(e.LastAffected) {
				known, reason = false, "last_affected commit "+short(e.LastAffected)+" is not in the checkout"
				continue
			}
			// last_affected ends the range: the target is in it when it is
			// that commit or an ancestor of it.
			if target == e.LastAffected {
				affected, reason = false, "target is the last affected commit"+short(e.LastAffected)
				continue
			}
			before, err := g.IsAncestor(target, e.LastAffected)
			if err != nil {
				return StateUnknown, "", err
			}
			if before {
				reason = "target precedes last_affected " + short(e.LastAffected)
			} else {
				affected, reason = false, "target is after last_affected "+short(e.LastAffected)
			}
		case e.Limit != "":
			if !affected {
				continue
			}
			if !g.Has(e.Limit) {
				known, reason = false, "limit commit "+short(e.Limit)+" is not in the checkout"
				continue
			}
			if target == e.Limit {
				affected, reason = false, "target is the limit commit "+short(e.Limit)
				continue
			}
			before, err := g.IsAncestor(target, e.Limit)
			if err != nil {
				return StateUnknown, "", err
			}
			if before {
				reason = "target precedes limit " + short(e.Limit)
			} else {
				affected, reason = false, "target is at or after limit "+short(e.Limit)
			}
		}
	}
	if !known {
		return StateUnknown, reason, nil
	}
	if affected {
		return StateAffected, reason, nil
	}
	return StateFixed, reason, nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// Tags lists the tags in version order.
func (g *Git) Tags() ([]string, error) {
	out, code, err := g.run("tag", "--sort=version:refname")
	if err != nil {
		return nil, err
	}
	if code != 0 || out == "" {
		return nil, nil
	}
	return strings.Fields(out), nil
}

// ReleaseTags lists the tags that look like releases: n4.4, n7.1.6, v2.0.
// It is the matrix's default column set.
func (g *Git) ReleaseTags() ([]string, error) {
	all, err := g.Tags()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range all {
		t = strings.TrimPrefix(t, "v")
		if len(t) > 1 && t[0] == 'n' && t[1] >= '0' && t[1] <= '9' {
			out = append(out, "n"+t[1:])
		}
	}
	return out, nil
}

// Matrix answers an instance at each tag. A tag is "affected" when the
// instance's range covers it, "fixed" when a fix is in its history, and
// "unknown" when a commit is missing from the checkout.
func Matrix(g *Git, inst Instance, tags []string) map[string]string {
	out := make(map[string]string, len(tags))
	for _, tag := range tags {
		target, err := g.Resolve(tag)
		if err != nil {
			out[tag] = StateUnknown
			continue
		}
		out[tag] = LiveAt(g, target, inst, tag).State
	}
	return out
}

// MajorMinorTags lists release tags of the form n<major>.<minor>: the
// default columns of a matrix, one per release line.
func (g *Git) MajorMinorTags() ([]string, error) {
	all, err := g.Tags()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range all {
		t = strings.TrimPrefix(t, "n")
		dot := strings.IndexByte(t, '.')
		if dot <= 0 || dot == len(t)-1 {
			continue
		}
		major, minor := t[:dot], t[dot+1:]
		if allDigits(major) && allDigits(minor) {
			out = append(out, "n"+t)
		}
	}
	return out, nil
}

func allDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}
