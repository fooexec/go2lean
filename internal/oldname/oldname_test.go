package oldname

import (
	"reflect"
	"testing"
)

func TestDirective(t *testing.T) {
	for text, want := range map[string]string{
		"// go2lean:spec F":            "leanhunter:spec",
		"//countersign:model x":        "leanhunter:model",
		"/* go2lean:maxlen 64 */":      "leanhunter:maxlen",
		"// go2lean-llvm-flags: -fuel": "leanhunter-llvm-flags:",
		"// leanhunter:spec F":         "",
		"see go2lean: the old name":    "",
		"github.com/fooexec/go2lean":   "",
		"// go2leanProbe(x)":           "",
	} {
		_, now, ok := Directive(text)
		if ok != (want != "") || now != want {
			t.Errorf("Directive(%q) = %q, %v; want %q", text, now, ok, want)
		}
	}
}

func TestEnv(t *testing.T) {
	got := Env([]string{"GO2LEAN_CACHE=/x", "COUNTERSIGN_SANDBOX=0", "LEANHUNTER_CACHE=/y", "GO2LEAN_=1", "HOME=/root"})
	want := []string{"GO2LEAN_CACHE -> LEANHUNTER_CACHE", "COUNTERSIGN_SANDBOX -> LEANHUNTER_SANDBOX"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Env = %v, want %v", got, want)
	}
}
