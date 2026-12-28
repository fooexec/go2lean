package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fooexec/countersign/internal/chain"
)

// cmdChain queries the attack-chain catalog for a target revision and scans
// source files for the instantiated source-to-sink paths.
func cmdChain(args []string) error {
	fs := flag.NewFlagSet("chain", flag.ExitOnError)
	// The records live in the attack-chains repository, not here. A
	// checkout is named by COUNTERSIGN_CHAINS; the flags override it.
	root := os.Getenv("COUNTERSIGN_CHAINS")
	def := func(rel string) string {
		if root == "" {
			return ""
		}
		return filepath.Join(root, rel)
	}
	catalogPath := fs.String("catalog", def("catalog.json"), "the abstract chain catalog (default $COUNTERSIGN_CHAINS/catalog.json)")
	bindingPath := fs.String("binding", def("bindings/ffmpeg.json"), "the target's instantiation (default $COUNTERSIGN_CHAINS/bindings/ffmpeg.json)")
	instancesPath := fs.String("instances", def("instances/ffmpeg.json"), "known defects and their version ranges (empty: none; default $COUNTERSIGN_CHAINS/instances/ffmpeg.json)")
	repo := fs.String("repo", "", "the target's git checkout, for version liveness")
	at := fs.String("at", "HEAD", "target revision or release (a commit, tag or version)")
	version := fs.String("version", "", "target version string for SEMVER/ECOSYSTEM ranges")
	fetch := fs.Bool("fetch", false, "fetch missing fix commits into the checkout (the only write)")
	liveOnly := fs.Bool("live", false, "only chains whose known instances are still present at the target")
	impact := fs.String("impact", "", "only chains with this impact; rce means a memory-write precondition, not proof of code execution")
	only := fs.String("chain", "", "only this chain id")
	cflags := fs.String("cflags", "", "extra compile flags, comma- or space-separated")
	clang := fs.String("clang", "clang", "the C compiler")
	lib := fs.String("lib", "", "more C files linked into one module, comma-separated globs")
	interproc := fs.Bool("interproc", false, "run the interprocedural summary pass (also enabled by -lib)")
	llvmLink := fs.String("llvm-link", "llvm-link", "the llvm-link program")
	out := fs.String("out", "out/chains", "output directory")
	list := fs.Bool("list", false, "list the chains and instances this binding can check, then exit")
	matrix := fs.Bool("matrix", false, "print each instance's state at each release tag, then exit")
	tags := fs.String("tags", "", "matrix columns, comma-separated (default: release n<major>.<minor> tags)")
	fs.Parse(args)
	if *catalogPath == "" || *bindingPath == "" {
		return fmt.Errorf("chain: -catalog and -binding are required, or set COUNTERSIGN_CHAINS to the attack-chains/media checkout")
	}

	cat, err := chain.LoadCatalog(*catalogPath)
	if err != nil {
		return err
	}
	b, err := chain.LoadBinding(*bindingPath)
	if err != nil {
		return err
	}
	var in *chain.Instances
	if *instancesPath != "" {
		in, err = chain.LoadInstances(*instancesPath)
		if err != nil {
			return err
		}
		if err := cat.CheckInstances(in); err != nil {
			return err
		}
	}
	if *impact == "rce" {
		fmt.Fprintln(os.Stderr, "chain: impact rce selects memory-write chains; a confirmed write is a code-execution precondition, not a proof of it")
	}

	rep := chain.Report{Project: b.Project, Repo: b.Repo}
	var live map[string]bool
	if in != nil && *repo != "" {
		g := chain.NewGit(*repo)
		target, name, err := resolveTarget(g, *at, *fetch)
		if err != nil {
			return err
		}
		rep.Revision, rep.At = target, name
		live = map[string]bool{}
		for _, inst := range in.Instances {
			lv := chain.LiveAt(g, target, inst, *version)
			if lv.State == chain.StateUnknown && *fetch {
				fetchFixes(g, inst)
				lv = chain.LiveAt(g, target, inst, *version)
			}
			defect := inst.ID
			if len(inst.Defect.IDs) > 0 {
				defect = inst.Defect.IDs[0]
			}
			rep.Live = append(rep.Live, chain.LivenessRow{Instance: inst.ID, Chain: inst.Chain, Defect: defect, State: lv.State, Reason: lv.Reason})
			if lv.State == chain.StateAffected {
				live[inst.Chain] = true
			}
		}
	}
	if *liveOnly && live == nil {
		fmt.Fprintln(os.Stderr, "chain: -live needs -repo and an instances file")
	}
	rep.Chains = selectChains(cat, live, *liveOnly, *impact, *only)

	if *matrix {
		if in == nil || *repo == "" {
			return fmt.Errorf("chain: -matrix needs -repo and an instances file")
		}
		g := chain.NewGit(*repo)
		cols := splitList(*tags)
		if len(cols) == 0 {
			var err error
			cols, err = g.MajorMinorTags()
			if err != nil {
				return err
			}
		}
		printMatrix(g, in, cols)
		return nil
	}
	if *list {
		printChainList(cat, in, rep)
		return nil
	}
	if len(rep.Chains) == 0 {
		fmt.Fprintln(os.Stderr, "chain: no chain is both selectable and live at the target; see the liveness table")
	}

	flags := append(append([]string{}, b.CFlags...), splitFlags(*cflags)...)
	for _, file := range fs.Args() {
		opts := chain.ScanOptions{
			Binding: b, Catalog: cat, Chains: rep.Chains, CFlags: flags, Clang: *clang,
			Interprocedural: *interproc, LLVMLink: *llvmLink,
		}
		var res chain.ScanResult
		var err error
		if *lib != "" {
			paths := []string{file}
			for _, pat := range splitList(*lib) {
				ms, gerr := filepath.Glob(pat)
				if gerr != nil || len(ms) == 0 {
					fmt.Fprintf(os.Stderr, "chain: -lib %s matches no file\n", pat)
					continue
				}
				paths = append(paths, ms...)
			}
			res, err = chain.ScanFiles(paths, opts)
		} else {
			res, err = chain.ScanFile(file, opts)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "chain: %s: %v\n", file, err)
			rep.Files = append(rep.Files, chain.ScanResult{File: file, Diagnostic: err.Error()})
			continue
		}
		rep.Files = append(rep.Files, res)
	}
	if err := rep.Write(*out); err != nil {
		return err
	}
	fmt.Print(rep.Markdown(*out))
	return nil
}

func resolveTarget(g *chain.Git, at string, fetch bool) (string, string, error) {
	if sha, err := g.Resolve(at); err == nil {
		return sha, at, nil
	}
	if fetch {
		// A pre-fix revision is often spelled <fix>^; fetch the fix, then
		// resolve the parent locally.
		base := strings.TrimSuffix(strings.TrimSuffix(at, "^"), "~1")
		if base != at {
			_ = g.Fetch(base)
		} else {
			_ = g.Fetch(at)
		}
		if sha, err := g.Resolve(at); err == nil {
			return sha, at, nil
		}
	}
	return g.ResolveVersion(at)
}

func fetchFixes(g *chain.Git, inst chain.Instance) {
	for _, r := range inst.Ranges {
		if r.Type != "GIT" {
			continue
		}
		for _, e := range r.Events {
			for _, sha := range []string{e.Introduced, e.Fixed, e.LastAffected, e.Limit} {
				if sha != "" && sha != "0" {
					_ = g.Fetch(sha)
				}
			}
		}
	}
	for _, ref := range inst.FixRefs {
		if len(ref) >= 7 && len(ref) <= 64 && isHex(ref) {
			_ = g.Fetch(ref)
		}
	}
}

func isHex(s string) bool {
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func selectChains(cat *chain.Catalog, live map[string]bool, liveOnly bool, impact, only string) []string {
	var ids []string
	for _, ch := range cat.Chains {
		if only != "" && ch.ID != only {
			continue
		}
		if impact != "" && !chain.ImpactMatches(ch.Impact, impact) {
			continue
		}
		if liveOnly && live != nil && !live[ch.ID] {
			continue
		}
		ids = append(ids, ch.ID)
	}
	return ids
}

func printMatrix(g *chain.Git, in *chain.Instances, cols []string) {
	fmt.Printf("%-38s", "instance")
	for _, c := range cols {
		fmt.Printf(" %-10s", c)
	}
	fmt.Println()
	for _, inst := range in.Instances {
		m := chain.Matrix(g, inst, cols)
		fmt.Printf("%-38s", inst.ID)
		for _, c := range cols {
			fmt.Printf(" %-10s", m[c])
		}
		fmt.Println()
	}
}

func printChainList(cat *chain.Catalog, in *chain.Instances, rep chain.Report) {
	fmt.Printf("%s: %d chains selected\n", rep.Project, len(rep.Chains))
	for _, ch := range cat.Chains {
		if !containsString(rep.Chains, ch.ID) {
			continue
		}
		fmt.Printf("  %-40s %s\n", ch.ID, ch.Title)
	}
	if in == nil {
		return
	}
	fmt.Println("instances:")
	for _, inst := range in.Instances {
		defect := inst.ID
		if len(inst.Defect.IDs) > 0 {
			defect = strings.Join(inst.Defect.IDs, ", ")
		}
		fmt.Printf("  %-36s %-40s %s\n", inst.ID, inst.Chain, defect)
	}
	if len(rep.Live) > 0 {
		fmt.Println("liveness at", rep.At+":")
		for _, l := range rep.Live {
			fmt.Printf("  %-36s %-8s %s\n", l.Instance, l.State, l.Reason)
		}
	}
}

func containsString(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
