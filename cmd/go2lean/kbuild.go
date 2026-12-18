package main

// Compiling a real kernel file: kbuild itself (#395).
//
// A driver's .c file does not compile standalone: it needs the tree's
// generated headers (include/generated/autoconf.h, asm-offsets,
// compiler_types, ...) and the exact -I/-D set of its translation unit.
// Rather than reconstructing any of that, ask kbuild for it: naming the
// file's own .o target to `make` makes kbuild run its normal command for
// that file, and the .cmd file kbuild leaves behind records the exact
// command it used (all the includes, the config's -D flags, the source
// path). Re-running that command with -emit-llvm and -O0 -g gives
// bitcode of the driver's own source, with no source edit and no shim
// header substitution.
//
// This is the path scripts/race-funnel.sh's stage 2 needs for the common
// case: a stage-1 candidate in a file that plain clang cannot compile
// alone. make is invoked with LLVM=1, so the recorded command uses the
// clang on PATH (17 or newer for a current kernel); when a target was
// previously built with another compiler, kbuild's own command-change
// detection (savedcmd_) rebuilds it with the one LLVM=1 selects.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// kbuildCompile builds src through tree's kbuild, a configured kernel
// build tree (in-tree, or an O= output directory prepared with, for
// example, `make O=<tree> LLVM=1 defconfig modules_prepare`), and
// returns bitcode written under dir.
//
// srcTree is the tree's own source directory (tree itself for an
// in-tree build; for an O= build, the source tree the output directory
// points at). srcArg is the source path exactly as kbuild's command
// spells it -- absolute for an O= build -- which is what the compiled
// module's debug information names, so the caller must match its
// queries against it rather than against the path the user supplied.
func kbuildCompile(src, tree, dir string) (bc, srcArg, srcTree string, err error) {
	if ext := filepath.Ext(src); ext != ".c" {
		return "", "", "", fmt.Errorf("kbuild: %s: want a .c file (a .ll/.bc file needs no kbuild)", src)
	}
	srcTree, err = kbuildSrcTree(tree)
	if err != nil {
		return "", "", "", err
	}
	srcAbs, err := sourceAbs(src, srcTree)
	if err != nil {
		return "", "", "", err
	}
	rel, err := filepath.Rel(srcTree, srcAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", "", fmt.Errorf("kbuild: %s is not under %s's source tree %s", srcAbs, tree, srcTree)
	}
	target := filepath.ToSlash(strings.TrimSuffix(rel, ".c") + ".o")

	makeOut, makeErr := exec.Command("make", "-C", tree, "LLVM=1", target).CombinedOutput()
	cmdFile := filepath.Join(tree, filepath.Dir(rel), "."+filepath.Base(strings.TrimSuffix(rel, ".c"))+".o.cmd")
	recorded, err := savedCmd(cmdFile, target)
	if err != nil {
		if makeErr != nil {
			return "", "", "", fmt.Errorf("kbuild: make %s: %v\n%s", target, makeErr, errorLine(makeOut))
		}
		return "", "", "", fmt.Errorf("kbuild: %s: %v", target, err)
	}

	srcArg = sourceArg(recorded)
	if srcArg == "" {
		return "", "", "", fmt.Errorf("kbuild: %s: kbuild's command names no .c source:\n%s", target, recorded)
	}
	if cc := compilerField(recorded); !strings.Contains(filepath.Base(cc), "clang") {
		return "", "", "", fmt.Errorf("kbuild: %s: kbuild's command does not use clang (%s); run make with LLVM=1 and a clang 17+ first", target, cc)
	}

	bc = filepath.Join(dir, strings.TrimSuffix(filepath.Base(rel), ".c")+".bc")
	swapped, err := swapCompileCommand(recorded, target, bc)
	if err != nil {
		return "", "", "", fmt.Errorf("kbuild: %s: %v", target, err)
	}
	cmd := exec.Command("bash", "-c", swapped)
	cmd.Dir = tree
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", "", "", fmt.Errorf("kbuild: compiling %s: %v\n%s", target, err, errorLine(out))
	}
	// mem2reg, the same promotion Compile runs after clang: at -O0 the
	// sensor pointer is an alloca loaded afresh at every use, so the
	// lock and the matching unlock would pass two different SSA values
	// and canonLock could not unify them (every later write would look
	// protected). Promotion keeps the source's memory model with one SSA
	// value for the pointer.
	promoted := strings.TrimSuffix(bc, ".bc") + ".m2r.bc"
	if out, err := exec.Command("opt", "-passes=mem2reg", bc, "-o", promoted).CombinedOutput(); err != nil {
		return "", "", "", fmt.Errorf("kbuild: opt -passes=mem2reg %s: %v\n%s", bc, err, errorLine(out))
	}
	return promoted, srcArg, srcTree, nil
}

// sourceAbs resolves src from the caller's directory, or, when kbuild
// supplied a source tree and src exists only there, from that tree's
// root: a stage-1 candidate's path may be relative to either (spatch
// prints it relative to wherever it ran).
func sourceAbs(src, srcTree string) (string, error) {
	abs, err := filepath.Abs(src)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(abs); err == nil || filepath.IsAbs(src) || srcTree == "" {
		return abs, nil
	}
	if alt := filepath.Join(srcTree, src); fileExists(alt) {
		return filepath.Abs(alt)
	}
	return abs, nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// kbuildSrcTree finds tree's source directory. An O= build starts with a
// `source` symlink and a generated Makefile that includes the source
// tree's; failing both, tree is an in-tree build.
func kbuildSrcTree(tree string) (string, error) {
	if p, err := filepath.EvalSymlinks(filepath.Join(tree, "source")); err == nil {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			return p, nil
		}
	}
	if b, err := os.ReadFile(filepath.Join(tree, "Makefile")); err == nil {
		text := string(b)
		if strings.Contains(text, "export KBUILD_OUTPUT") {
			for _, line := range strings.Split(text, "\n") {
				line = strings.TrimSpace(line)
				// The generated Makefile of an O= directory includes the
				// source tree's by a literal path; the kernel's own
				// Makefile (which also exports KBUILD_OUTPUT) includes
				// $(srctree)/... ones, and is an in-tree build.
				if strings.HasPrefix(line, "include ") && strings.HasSuffix(line, "/Makefile") && !strings.Contains(line, "$(") {
					return strings.TrimSuffix(strings.TrimPrefix(line, "include "), "/Makefile"), nil
				}
			}
		}
	}
	abs, err := filepath.Abs(tree)
	if err != nil {
		return "", err
	}
	return abs, nil
}

// savedCmd reads the compile command kbuild recorded for target from a
// .cmd file: `savedcmd_<target> := <command>` (older kbuild: `cmd_...`).
func savedCmd(path, target string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		for _, prefix := range []string{"savedcmd_", "cmd_"} {
			if !strings.HasPrefix(line, prefix) {
				continue
			}
			i := strings.Index(line, " := ")
			if i < 0 {
				continue
			}
			if strings.TrimPrefix(line[:i], prefix) == target {
				return line[i+len(" := "):], nil
			}
		}
	}
	return "", fmt.Errorf("%s records no command for %s", path, target)
}

// swapCompileCommand turns kbuild's `... -c -o <target> <src>` into the
// same command emitting bitcode instead, with debug information and
// without optimization: at -O0 every source store (and every lock call)
// is still its own IR instruction, which is what stage 2's dataflow
// reads. The flags are appended, so clang's last-one-wins ordering makes
// them override kbuild's -O2 (or -Os etc.) and its missing -g.
func swapCompileCommand(cmd, target, out string) (string, error) {
	fields := strings.Fields(cmd)
	found := false
	for i := 0; i+2 < len(fields); i++ {
		if fields[i] == "-c" && fields[i+1] == "-o" && fields[i+2] == target {
			// Keep -c (bitcode only, do not link) and swap the output.
			fields[i] = "-emit-llvm"
			fields = append(fields[:i+1], append([]string{"-c"}, fields[i+1:]...)...)
			fields[i+3] = out
			found = true
			break
		}
	}
	if !found {
		return "", fmt.Errorf("no `-c -o %s` in kbuild's command:\n%s", target, cmd)
	}
	fields = append(fields, "-O0", "-g", "-Xclang", "-disable-O0-optnone")
	return strings.Join(fields, " "), nil
}

// sourceArg is the source file kbuild's command compiles: its last
// argument ending in .c (kbuild puts it after the -o its flags define).
func sourceArg(cmd string) string {
	fields := strings.Fields(cmd)
	for i := len(fields) - 1; i >= 0; i-- {
		if strings.HasSuffix(fields[i], ".c") && !strings.HasPrefix(fields[i], "-") {
			return fields[i]
		}
	}
	return ""
}

// compilerField is the compiler in kbuild's command: its first field,
// or the second when the first is a wrapper such as ccache.
func compilerField(cmd string) string {
	fields := strings.Fields(cmd)
	if len(fields) == 0 {
		return ""
	}
	if len(fields) > 1 && !strings.Contains(filepath.Base(fields[0]), "clang") && strings.Contains(filepath.Base(fields[1]), "clang") {
		return fields[1]
	}
	return fields[0]
}

// errorLine picks the line of a failed compile's output worth showing:
// a real error, if one is present, then a kbuild `***` message (such as
// "C compiler is too old"), rather than make's own `Error 2`. The race
// funnel prints only a stage-2 failure's last line, so this is the line
// that reaches the user there.
func errorLine(out []byte) string {
	var last string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		last = line
		if strings.Contains(line, "error:") || strings.Contains(line, "fatal error") {
			return line
		}
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "***") && strings.TrimSpace(strings.TrimLeft(line, "*")) != "" {
			return line
		}
	}
	if last != "" {
		return last
	}
	return "no output"
}
