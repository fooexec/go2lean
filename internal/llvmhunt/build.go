package llvmhunt

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/fooexec/leanhunter/internal/contract"
	"github.com/fooexec/leanhunter/internal/sandbox"
)

// builds maps the absolute path of every binary or object this process
// built to how it was built (#521), so a verdict can record the build of
// the binary its evidence ran.
var builds sync.Map

// recordBuild records a successful compiler command; a library object
// the command was skipped for (built before) is recorded all the same.
// The build's sources are the files clang -MM says it reads (system
// headers aside) and any object or archive it links that was not built
// here; objects built here bring their own steps and sources.
func recordBuild(args []string, dir string) {
	if dir == "" {
		dir, _ = os.Getwd()
	}
	abs := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(dir, p)
	}
	b := &contract.Build{}
	step := contract.BuildStep{Cmd: append([]string{"clang"}, args...), Dir: dir}
	var depArgs []string
	srcs := map[string]bool{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-o" && i+1 < len(args):
			step.Output = abs(args[i+1])
			i++
		case a == "-c", strings.HasPrefix(a, "-l"), strings.HasPrefix(a, "-L"), strings.HasPrefix(a, "-Wl,"):
		case strings.HasSuffix(a, ".o"), strings.HasSuffix(a, ".a"):
			if prior, ok := builds.Load(abs(a)); ok {
				pb := prior.(*contract.Build)
				b.Steps = append(b.Steps, pb.Steps...)
				for _, s := range pb.Sources {
					srcs[s.Path] = true
				}
			} else {
				srcs[abs(a)] = true
			}
		default:
			depArgs = append(depArgs, a)
		}
	}
	if step.Output == "" {
		return
	}
	cmd := exec.Command("clang", append(depArgs, "-MM")...)
	cmd.Dir = dir
	if out, err := cmd.Output(); err == nil {
		for _, f := range strings.Fields(strings.ReplaceAll(string(out), "\\\n", " ")) {
			if !strings.HasSuffix(f, ":") {
				srcs[abs(f)] = true
			}
		}
	} else {
		for _, a := range depArgs {
			if !strings.HasPrefix(a, "-") {
				srcs[abs(a)] = true
			}
		}
	}
	for p := range srcs {
		if sum, err := fileSHA(p); err == nil {
			b.Sources = append(b.Sources, contract.BuildSource{Path: filepath.Clean(p), SHA256: sum})
		}
	}
	sort.Slice(b.Sources, func(i, j int) bool { return b.Sources[i].Path < b.Sources[j].Path })
	b.Steps = append(b.Steps, step)
	builds.Store(step.Output, b)
}

func fileSHA(p string) (string, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

// runCmd splits a verdict's command into its leading VAR=value
// assignments, the program and its arguments.
var runCmd = regexp.MustCompile(`^((?:\w+=(?:"[^"]*"|\S*)\s+)*)(\S+)\s*(.*)$`)

// writeVerdict writes v with the build of the binary its evidence ran,
// when this process built it.
func writeVerdict(ws contract.Workspace, v *contract.Verdict) error {
	if v.Build == nil {
		if m := runCmd.FindStringSubmatch(v.Evidence.Cmd); m != nil {
			if b, ok := builds.Load(m[2]); ok {
				cp := *b.(*contract.Build)
				cp.Workspace, _ = filepath.Abs(ws.Root)
				v.Build = &cp
			}
		}
	}
	return ws.WriteVerdict(v)
}

// Rebuild redoes counterexample cx's replay from its verdict's recorded
// build (#521): each source must still hash as recorded (after moving
// paths: the recorded workspace to ws, then each of maps, old prefix to
// new), the build's steps run again into ws/rebuild/cx, and the binary is
// run as the evidence recorded, with its environment; a run without a
// schedule is repeated (up to the race replay's count) until it exits as
// recorded. The verdict it writes over cx's in ws is confirmed when the
// run exits with the recorded nonzero status, spurious when it exits 0,
// and inconclusive otherwise (a source changed, the build failed, another
// failure). Run it on a copy of the workspace to keep the verdict it
// rebuilds.
func Rebuild(ws contract.Workspace, cx string, maps [][2]string) (*contract.Verdict, error) {
	old := ws.Verdict(cx)
	if old == nil {
		return nil, fmt.Errorf("no verdict for %s in %s", cx, ws.Root)
	}
	if old.Build == nil {
		return nil, fmt.Errorf("the verdict of %s records no build (a verdict from before #521, or not the LLVM line)", cx)
	}
	root, err := filepath.Abs(ws.Root)
	if err != nil {
		return nil, err
	}
	moves := append([][2]string{{old.Build.Workspace, root}}, maps...)
	sort.SliceStable(moves, func(i, j int) bool { return len(moves[i][0]) > len(moves[j][0]) })
	move := func(p string) string {
		for _, m := range moves {
			if m[0] != "" && (p == m[0] || strings.HasPrefix(p, m[0]+"/")) {
				return m[1] + strings.TrimPrefix(p, m[0])
			}
		}
		return p
	}
	dir := filepath.Join(root, "rebuild", cx)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	v := &contract.Verdict{Counterexample: cx, PocDir: dir, Observed: map[string]string{"rebuilt_from": "recorded build", "recorded_exit": fmt.Sprint(old.Evidence.Exit)}}
	b := &contract.Build{Workspace: root}
	var changed []string
	for _, s := range old.Build.Sources {
		p := move(s.Path)
		if sum, err := fileSHA(p); err != nil || sum != s.SHA256 {
			changed = append(changed, p)
		}
		b.Sources = append(b.Sources, contract.BuildSource{Path: p, SHA256: s.SHA256})
	}
	if len(changed) > 0 {
		v.Status = contract.VerdictInconclusive
		v.Diagnosis = &contract.Diagnosis{Reason: "rebuild_source_changed", Notes: changed}
		v.Evidence = contract.Evidence{Cmd: old.Evidence.Cmd, Exit: -1, StderrTail: "sources changed or missing: " + strings.Join(changed, ", ")}
		return v, ws.WriteVerdict(v)
	}
	// Each step's output goes to the rebuild directory; later steps and
	// the run read it there.
	outs := map[string]string{}
	for i, st := range old.Build.Steps {
		outs[st.Output] = filepath.Join(dir, fmt.Sprintf("%02d_%s", i, filepath.Base(st.Output)))
	}
	arg := func(a string) string {
		if o, ok := outs[a]; ok {
			return o
		}
		for _, flag := range []string{"-I", "-isystem", "-L", ""} {
			if rest, ok := strings.CutPrefix(a, flag); ok && filepath.IsAbs(rest) {
				return flag + move(rest)
			}
		}
		return a
	}
	for _, st := range old.Build.Steps {
		ns := contract.BuildStep{Dir: move(st.Dir), Output: outs[st.Output]}
		for _, a := range st.Cmd {
			ns.Cmd = append(ns.Cmd, arg(a))
		}
		b.Steps = append(b.Steps, ns)
		cmd := exec.Command(ns.Cmd[0], ns.Cmd[1:]...)
		cmd.Dir = ns.Dir
		if out, err := cmd.CombinedOutput(); err != nil {
			v.Status = contract.VerdictInconclusive
			v.Diagnosis = &contract.Diagnosis{Reason: "poc_build_failed"}
			v.Evidence = contract.Evidence{Cmd: strings.Join(ns.Cmd, " "), Exit: -1, StderrTail: tail(string(out))}
			v.Build = b
			return v, ws.WriteVerdict(v)
		}
	}
	v.Build = b
	m := runCmd.FindStringSubmatch(old.Evidence.Cmd)
	var bin string
	if m != nil {
		bin = outs[m[2]]
	}
	if bin == "" {
		return nil, fmt.Errorf("the evidence of %s does not run the recorded build's output: %s", cx, old.Evidence.Cmd)
	}
	var args []string
	for _, a := range strings.Fields(m[3]) {
		args = append(args, arg(move(a)))
	}
	env := old.Evidence.Env
	scheduled := false
	for _, e := range env {
		scheduled = scheduled || strings.HasPrefix(e, "LHT_SCHEDULE=")
	}
	lim := sandbox.Default
	lim.MemBytes, lim.Wall = 0, 60*time.Second
	for run := 1; ; run++ {
		stdout, stderr, exit, err := sandbox.Run(bin, "", args, env, lim)
		if err != nil {
			return nil, err
		}
		v.Evidence = contract.Evidence{Cmd: strings.TrimSpace(m[1] + strings.Join(append([]string{bin}, args...), " ")), Exit: exit, StdoutTail: tail(stdout), StderrTail: tail(stderr), Env: env}
		v.Observed["runs"] = fmt.Sprint(run)
		if exit == old.Evidence.Exit || scheduled || run >= raceRuns {
			break
		}
	}
	switch exit := v.Evidence.Exit; {
	case exit == old.Evidence.Exit && exit != 0:
		v.Status = contract.VerdictConfirmed
		v.Evidence.PanicMsg = old.Evidence.PanicMsg
	case exit == 0:
		v.Status = contract.VerdictSpurious
	default:
		v.Status = contract.VerdictInconclusive
		v.Diagnosis = &contract.Diagnosis{Reason: "rebuild_differs", Notes: []string{fmt.Sprintf("exit %d, recorded %d", exit, old.Evidence.Exit)}}
	}
	return v, ws.WriteVerdict(v)
}
