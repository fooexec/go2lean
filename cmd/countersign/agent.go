package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/fooexec/countersign/internal/agent"
	"github.com/fooexec/countersign/internal/contract"
	llvmfe "github.com/fooexec/countersign/internal/frontend/llvm"
	"github.com/fooexec/countersign/internal/mine"
	"github.com/fooexec/countersign/internal/repo"
)

func cmdAgent(args []string) error {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	ws := workspaceFlag(fs)
	llmSpec := fs.String("llm", "claude", "LLM to use: claude, or mock:<file-or-dir> with scripted responses")
	model := fs.String("model", "", "model id for -llm claude (default claude-opus-5-5)")
	baseURL := fs.String("base-url", "", "Anthropic-compatible endpoint for -llm claude (default: the Anthropic API)")
	thinking := fs.Bool("thinking", true, "send adaptive thinking (turn off for providers that reject the parameter)")
	repairs := fs.Int("repairs", 2, "rounds spent repairing specs the frontend rejected")
	report := fs.Bool("report", true, "ask the agent for a report (and possibly revised specs) after the verdicts")
	guidance := fs.String("guidance", "", "file with guidance for the proposal round (bug classes, invariants, functions to target)")
	candidates := fs.String("candidates", "", "candidates.json from countersign propose: the candidates targeting this package become the guidance")
	candidateIDs := fs.String("candidate-ids", "", "with -candidates: only these candidates, comma-separated (c001,c003)")
	specsOnly := fs.Bool("specs-only", false, "search only the properties of the specs the agent wrote, not the package's built-in ones")
	specFile := fs.String("spec-file", "", "name of the spec file the agent writes in the package (default countersign_specs_test.go)")
	// On by default: specs drive the code under test through its
	// dependencies (an SDK's decoders and accessors), and a guessed result
	// there gives spurious counterexamples. The model grows (a stream
	// converter package: 17 s and 3 MB of Lean without, 98 s and 16 MB
	// with), which an agent run, hours long, absorbs.
	deps := fs.Bool("deps", true, "also model the functions of dependency packages the package calls (-deps=false: only the package)")
	// The agent's specs are few and target large functions (a trial on a
	// converter with a thousand generated fields takes seconds): a 10 s
	// budget left some of them with a handful of trials.
	lib := fs.String("lib", "", "on a C header: the library's .c files, comma-separated globs, linked with the specs (the argument is then the public header)")
	cflags := fs.String("cflags", "", "on a C file: flags for every compilation, comma- or space-separated (-Iinclude,-DX=1)")
	ldflags := fs.String("ldflags", "", "on a C file: flags for the links of the replays and the fuzzer, as on a command line (\"-Lbuild -lfoo -Wl,-rpath,build\")")
	memory := fs.Bool("memory", true, "on a C file: memory errors only (out of bounds, use after free, double free), not the rest of undefined behaviour")
	fuzzTime := fs.Duration("fuzztime", 30*time.Second, "after the pipeline, fuzz each spec with go test -fuzz this long (0: off)")
	opts := searchFlags(fs, 120)
	fs.Parse(args)
	guidanceText := ""
	if *guidance != "" {
		b, err := os.ReadFile(*guidance)
		if err != nil {
			return err
		}
		guidanceText = string(b)
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("agent: exactly one package pattern (or C file) expected")
	}
	if *candidates != "" {
		g, n, err := candidateGuidance(*candidates, fs.Arg(0), splitList(*candidateIDs))
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("agent: no candidate in %s targets %s", *candidates, fs.Arg(0))
		}
		fmt.Printf("agent: %d candidate properties as guidance\n", n)
		guidanceText = strings.TrimSpace(guidanceText+"\n\n"+g) + "\n"
	}
	if err := saveGuidance(*ws.workspace, guidanceText); err != nil {
		return err
	}
	if strings.HasSuffix(fs.Arg(0), ".c") || (*lib != "" && strings.HasSuffix(fs.Arg(0), ".h")) {
		var libFiles []string
		for _, pat := range splitList(*lib) {
			ms, err := filepath.Glob(pat)
			if err != nil || len(ms) == 0 {
				return fmt.Errorf("agent: -lib %s matches no file", pat)
			}
			for _, m := range ms {
				abs, _ := filepath.Abs(m)
				libFiles = append(libFiles, abs)
			}
		}
		// The agent on C (#270): specs in C, searched on the LLVM line.
		if !llvmfe.Available {
			return errors.New("agent on C needs the LLVM frontend: rebuild with -tags llvm18 (or your LLVM version's tag)")
		}
		root, err := repo.RootOrOverride(*ws.goRoot)
		if err != nil {
			return err
		}
		llm, err := agent.New(*llmSpec, agent.ClaudeConfig{Model: *model, BaseURL: *baseURL, Thinking: *thinking})
		if err != nil {
			return err
		}
		return agent.RunC(context.Background(), root, contract.Workspace{Root: *ws.workspace}, fs.Arg(0), llm, agent.Options{
			MaxRepairs: *repairs, ReportRound: *report, Guidance: guidanceText, FuzzTime: *fuzzTime, Memory: *memory, Lib: libFiles, CFlags: splitFlags(*cflags),
			LDFlags: strings.Fields(*ldflags), MaxLen: opts.get().MaxLen,
		}, os.Stdout)
	}
	w, env, err := openWorkspace(ws)
	if err != nil {
		return err
	}
	env.Deps = *deps
	llm, err := agent.New(*llmSpec, agent.ClaudeConfig{Model: *model, BaseURL: *baseURL, Thinking: *thinking})
	if err != nil {
		return err
	}
	return agent.Run(context.Background(), w, env, fs.Arg(0), llm, agent.Options{
		Search: opts.get(), MaxRepairs: *repairs, ReportRound: *report, Guidance: guidanceText, SpecsOnly: *specsOnly, SpecFile: *specFile, FuzzTime: *fuzzTime,
	}, os.Stdout)
}

// candidateGuidance reads countersign propose's candidates and renders those of
// the package pattern (./http3, ., ./internal/wire) as guidance.
func candidateGuidance(path, pattern string, ids []string) (string, int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", 0, err
	}
	var p mine.Proposal
	if err := json.Unmarshal(b, &p); err != nil {
		return "", 0, fmt.Errorf("%s: %v", path, err)
	}
	if strings.HasSuffix(pattern, ".c") || strings.HasSuffix(pattern, ".h") {
		// A C file: its directory, relative to the root of its repository
		// (countersign llvm runs from the countersign checkout, not the project's).
		abs, _ := filepath.Abs(pattern)
		pattern = filepath.Dir(abs)
		if top, err := exec.Command("git", "-C", pattern, "rev-parse", "--show-toplevel").Output(); err == nil {
			if rel, err := filepath.Rel(strings.TrimSpace(string(top)), pattern); err == nil {
				pattern = rel
			}
		}
	}
	pkg := strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(pattern), "./"), "/")
	if pkg == "" || pkg == "." {
		pkg = "."
	}
	g, cs := p.Guidance(pkg, ids)
	return g, len(cs), nil
}

// saveGuidance keeps the guidance an agent run was given (the candidates it
// targeted, with their property, oracle and inputs) next to the run's other
// output, so the run can be read without rerunning propose.
func saveGuidance(workspace, text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(workspace, "agent-guidance.md"), []byte(text), 0o644)
}
