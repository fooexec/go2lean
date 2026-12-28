package chain

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// LivenessRow is one instance's answer at the target revision.
type LivenessRow struct {
	Instance string `json:"instance"`
	Chain    string `json:"chain"`
	Defect   string `json:"defect"`
	State    string `json:"state"`
	Reason   string `json:"reason"`
}

// Report is a run: what was live, what was selected, what the scan found.
type Report struct {
	Project  string        `json:"project"`
	Repo     string        `json:"repo,omitempty"`
	Revision string        `json:"revision,omitempty"`
	At       string        `json:"at,omitempty"`
	Chains   []string      `json:"chains"`
	Live     []LivenessRow `json:"liveness,omitempty"`
	Files    []ScanResult  `json:"files,omitempty"`
}

// Candidates flattens the files' candidates, ranked.
func (r Report) Candidates() []Candidate {
	var out []Candidate
	for _, f := range r.Files {
		out = append(out, f.Candidates...)
	}
	sortCandidates(out)
	return out
}

// Write writes candidates.json and summary.md under dir.
func (r Report) Write(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "candidates.json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "summary.md"), []byte(r.Markdown(dir)), 0o644)
}

// Markdown renders the run's summary. dir is where candidates.json lives;
// it is shown in the header so a reader can find the machine record.
func (r Report) Markdown(dir string) string {
	var b strings.Builder
	b.WriteString("# Attack-chain scan\n\n")
	if r.Project != "" || r.Revision != "" {
		fmt.Fprintf(&b, "- target: `%s`", r.Project)
		if r.At != "" {
			fmt.Fprintf(&b, " at `%s`", r.At)
		}
		fmt.Fprintf(&b, " (`%s`)\n", r.Revision)
	}
	fmt.Fprintf(&b, "- chains selected: %d\n", len(r.Chains))
	fmt.Fprintf(&b, "- candidates: %d (full record: `%s`)\n\n", len(r.Candidates()), filepath.Join(dir, "candidates.json"))
	if len(r.Live) > 0 {
		b.WriteString("## Version liveness\n\n")
		b.WriteString("A fixed-by commit that is an ancestor of the target means the fix is in; an `unknown` state means a commit was missing, not that the target is safe.\n\n")
		b.WriteString("| instance | chain | defect | state | reason |\n|---|---|---|---|---|\n")
		for _, l := range r.Live {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", l.Instance, l.Chain, l.Defect, l.State, l.Reason)
		}
		b.WriteString("\n")
	}
	var skipped []ScanResult
	for _, f := range r.Files {
		if f.Diagnostic != "" {
			skipped = append(skipped, f)
		}
	}
	if len(skipped) > 0 {
		b.WriteString("## Not scanned\n\n")
		b.WriteString("| file | diagnostic |\n|---|---|\n")
		for _, f := range skipped {
			fmt.Fprintf(&b, "| %s | %s |\n", shortFile(f.File), strings.ReplaceAll(f.Diagnostic, "|", "\\|"))
		}
		b.WriteString("\n")
	}
	cs := r.Candidates()
	if len(cs) == 0 {
		b.WriteString("No source-to-sink candidate matched the selected chains.\n")
		return b.String()
	}
	b.WriteString("## Candidates\n\n")
	b.WriteString("| score | chain | function | site | source → sink | role | guard |\n|---|---|---|---|---|---|---|\n")
	for _, c := range cs {
		guard := ""
		if c.Guarded {
			guard = "named guard"
		}
		if c.Compared {
			if guard != "" {
				guard += ", "
			}
			guard += "compared"
		}
		site := fmt.Sprintf("%s:%d", shortFile(c.File), c.Line)
		if c.SinkFunction != "" {
			site += fmt.Sprintf(" → %s:%d", c.SinkFunction, c.SinkLine)
		}
		fmt.Fprintf(&b, "| %d | %s | `%s` | %s | `%s` → `%s` | %s | %s |\n",
			c.Score, strings.Join(c.Chains, ", "), c.Function, site, c.Source, c.Sink, c.Role, guard)
	}
	b.WriteString("\nScores are a ranking aid, not a verdict: read the site, then let the Lean model check the path (`countersign llvm`).\n")
	return b.String()
}

func shortFile(p string) string {
	parts := strings.Split(filepath.ToSlash(p), "/")
	if len(parts) <= 3 {
		return p
	}
	return strings.Join(parts[len(parts)-3:], "/")
}
