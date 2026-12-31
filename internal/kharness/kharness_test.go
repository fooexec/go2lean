package kharness

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func shimDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs("../../examples/llvm/race")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// generate writes the harness of a test source and checks that clang
// takes it without a warning.
func generate(t *testing.T, src string, opts Options) (*Model, string) {
	t.Helper()
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("no clang")
	}
	opts.CFlags = append(opts.CFlags, "-I"+shimDir(t))
	abs, _ := filepath.Abs(src)
	m, err := Analyse(abs, opts)
	if err != nil {
		t.Fatal(err)
	}
	text, err := Generate(m, opts, abs)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "h.c")
	if err := os.WriteFile(out, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("clang", "-fsyntax-only", "-Wall", "-Wno-unused-function", "-Werror", "-I"+shimDir(t), out)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clang: %v\n%s\n%s", err, b, text)
	}
	return m, text
}

func TestDriver(t *testing.T) {
	m, text := generate(t, "testdata/driver.c", Options{})
	kinds := map[string][]string{}
	for _, e := range m.Entries {
		kinds[e.Kind] = append(kinds[e.Kind], e.Func+"/"+e.Field)
	}
	want := map[string]string{
		"probe":  "drv_probe/probe",
		"remove": "drv_remove/remove",
		"fops":   "drv_open/open drv_read/read drv_write/write drv_ioctl/unlocked_ioctl drv_release/release",
		"ops":    "drv_read_time/read_time drv_set_time/set_time val_show/show val_store/store name_show/show",
		"pm":     "drv_suspend/suspend drv_resume/resume drv_suspend/runtime_suspend drv_resume/runtime_resume",
		"work":   "drv_work/",
		"timer":  "drv_timer/",
	}
	for k, w := range want {
		if got := strings.Join(kinds[k], " "); got != w {
			t.Errorf("%s entries: got %q, want %q", k, got, w)
		}
	}
	for _, s := range []string{
		// the probe's device, and its struct device for the callbacks
		"if (drv_probe(&__lht_hx_dev) != 0)",
		"val_show(&__lht_hx_dev.dev, &drv_attrs[0], (char *)__lht_hx_buf);",
		"name_show(&__lht_hx_dev.dev, &drv_attrs[1], (char *)__lht_hx_buf);",
		// a buffer's length follows it
		"val_store(&__lht_hx_dev.dev, &drv_attrs[0], (const char *)__lht_hx_buf, 1);",
		// the RTC core serialises its ops
		"lht_mutex_lock(&__lht_hx_mu0);\n  drv_read_time(",
		// one PM thread, suspend then resume, the pair once
		"if (drv_suspend(&__lht_hx_dev.dev) == 0)\n    drv_resume(&__lht_hx_dev.dev);\n  return 0;",
		// the file is opened once, released after the unbind
		"__lht_hx_opened = drv_open(",
		"drv_release((struct inode *)(void *)__lht_hx_blob, &__lht_hx_o0); /* the last close",
	} {
		if !strings.Contains(text, s) {
			t.Errorf("harness lacks %q:\n%s", s, text)
		}
	}
	for _, s := range []string{"drv_shutdown(", "lht_irq_fire_all", "compat_ioctl("} {
		if strings.Contains(text[strings.Index(text, "#include"):], s) {
			t.Errorf("harness has %q", s)
		}
	}
	// The file operations race with the unbind; the attributes end first.
	down := strings.Index(text, "lht_thread_create(&__lht_hx_down_th")
	if strings.Index(text, "lht_thread_join(&__lht_hx_th[0])") < down || strings.Index(text, "lht_thread_join(&__lht_hx_th[5])") > down {
		t.Errorf("teardown order:\n%s", text)
	}
}

func TestRaceTeardownAndEntries(t *testing.T) {
	m, text := generate(t, "testdata/driver.c", Options{RaceTeardown: true, Entries: []string{"val_store"}})
	var fs []string
	for _, e := range m.Entries {
		fs = append(fs, e.Func)
	}
	if got := strings.Join(fs, " "); got != "drv_probe drv_remove val_store" {
		t.Errorf("entries: %s", got)
	}
	down := strings.Index(text, "lht_thread_create(&__lht_hx_down_th")
	if strings.Index(text, "lht_thread_join(&__lht_hx_th[0])") < down {
		t.Errorf("-race-teardown: the store ends before the unbind:\n%s", text)
	}
}

func TestTasklet(t *testing.T) {
	m, text := generate(t, "../../examples/llvm/race/kernel_harness_tasklet.c", Options{})
	if !m.IRQ {
		t.Error("no interrupt found")
	}
	got := map[string]string{}
	for _, e := range m.Entries {
		got[e.Func] = e.Kind
	}
	if got["foo_irq"] != "irq" || got["foo_tasklet"] != "tasklet" || got["events_show"] != "ops" {
		t.Errorf("entries: %v", got)
	}
	if !strings.Contains(text, "lht_thread_create(&__lht_hx_irq_th, __lht_hx_irq, 0);") ||
		strings.Index(text, "__lht_hx_irq, 0)") > strings.Index(text, "foo_probe(&__lht_hx_dev)") {
		t.Errorf("the interrupt thread starts before the probe:\n%s", text)
	}
}

func TestHasMain(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("no clang")
	}
	m, err := Analyse("../../examples/llvm/race/kernel_work.c", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(m, Options{}, "x.c"); err == nil || !strings.Contains(err.Error(), "main()") {
		t.Errorf("a source with a main: %v", err)
	}
}

func TestTypes(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"struct file *", "struct file"},
		{"const char *", "char"},
		{"char *restrict", "char"},
		{"int (*)(void)", ""},
		{"unsigned long", ""},
		{"struct device **", "struct device *"},
	} {
		if got := pointee(c.in); got != c.want {
			t.Errorf("pointee(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := recordType("const struct file_operations"); got != "struct file_operations" {
		t.Errorf("recordType: %q", got)
	}
}
