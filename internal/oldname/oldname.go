// Package oldname catches the names the project had before leanhunter:
// go2lean until 2026-12-28, then briefly countersign (#480, #481). A spec
// written with an old directive would otherwise be skipped without a word,
// and an old environment variable silently ignored.
package oldname

import (
	"fmt"
	"regexp"
	"strings"
)

// Old are the earlier names, newest last.
var Old = []string{"go2lean", "countersign"}

var directiveRe = regexp.MustCompile(`\b(go2lean|countersign)(:(spec|sequence|maxlen|class|model)\b|-llvm-flags:)`)

// Directive returns the first directive in text spelled with an old name,
// and its spelling now.
func Directive(text string) (old, now string, ok bool) {
	m := directiveRe.FindStringSubmatch(text)
	if m == nil {
		return "", "", false
	}
	return m[0], "leanhunter" + strings.TrimPrefix(m[0], m[1]), true
}

// DirectiveError is the error for an old directive at pos.
func DirectiveError(pos, old, now string) error {
	return fmt.Errorf("%s: %q is now %q: the tool was renamed leanhunter; update the spec", pos, old, now)
}

// Env returns the variables of environ set under an old prefix, each as
// "OLD_NAME -> LEANHUNTER_NAME".
func Env(environ []string) []string {
	var out []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		for _, o := range Old {
			p := strings.ToUpper(o) + "_"
			if rest, ok := strings.CutPrefix(name, p); ok && rest != "" {
				out = append(out, name+" -> LEANHUNTER_"+rest)
			}
		}
	}
	return out
}
