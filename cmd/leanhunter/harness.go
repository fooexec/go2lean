package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/fooexec/leanhunter/internal/kharness"
)

// cmdHarness writes the main() of a kernel driver model (#396).
func cmdHarness(args []string) error {
	fs := flag.NewFlagSet("harness", flag.ExitOnError)
	out := fs.String("o", "", "the harness file to write (default: standard output)")
	cflags := fs.String("cflags", "", "the source's compilation flags, comma- or space-separated (-Iinclude,-DX=1)")
	entries := fs.String("entries", "", "keep only these entry functions, comma-separated (the probe and the remove always run)")
	raceTeardown := fs.Bool("race-teardown", false, "run the remove alongside the ops-table, sysfs and PM entries too (by default they end before it, as the driver core and most subsystems drain them)")
	noTeardown := fs.Bool("no-teardown", false, "leave the remove out")
	fs.Parse(args)
	if fs.NArg() != 1 {
		return errors.New("harness: want one .c file")
	}
	opts := kharness.Options{CFlags: splitFlags(*cflags), Entries: splitList(*entries), RaceTeardown: *raceTeardown, NoTeardown: *noTeardown}
	text, err := writeHarness(fs.Arg(0), *out, opts, true)
	if err != nil {
		return err
	}
	if *out == "" {
		fmt.Print(text)
	}
	return nil
}

// writeHarness generates the harness of src and writes it to out (when
// out is not ""), naming src relative to out's directory with rel, by its
// absolute path without.
func writeHarness(src, out string, opts kharness.Options, rel bool) (string, error) {
	m, err := kharness.Analyse(src, opts)
	if err != nil {
		return "", err
	}
	include, _ := filepath.Abs(src)
	if out != "" && rel {
		absOut, _ := filepath.Abs(out)
		if rel, err := filepath.Rel(filepath.Dir(absOut), include); err == nil {
			include = rel
		}
	}
	text, err := kharness.Generate(m, opts, include)
	if err != nil {
		return "", err
	}
	if out != "" {
		if err := os.WriteFile(out, []byte(text), 0o644); err != nil {
			return "", err
		}
	}
	return text, nil
}
