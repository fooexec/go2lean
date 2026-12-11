package chain

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func commit(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte(name), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "f.txt")
	git(t, dir, "commit", "-q", "-m", name)
	sha := git(t, dir, "rev-parse", "HEAD")
	return sha[:len(sha)-1]
}

func testRepo(t *testing.T) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q")
	var shas []string
	for _, n := range []string{"c0", "c1", "c2", "c3"} {
		shas = append(shas, commit(t, dir, n))
	}
	return dir, shas
}

func TestLiveAtIntroducedFixed(t *testing.T) {
	dir, shas := testRepo(t)
	g := NewGit(dir)
	inst := Instance{
		ID: "i", Chain: "c",
		Ranges: []Range{{Type: "GIT", Events: []Event{{Introduced: "0"}, {Fixed: shas[2]}}}},
	}
	for i, want := range []string{StateAffected, StateAffected, StateFixed, StateFixed} {
		got := LiveAt(g, shas[i], inst, "")
		if got.State != want {
			t.Errorf("at %s: %s (%s), want %s", shas[i][:8], got.State, got.Reason, want)
		}
	}
	// A later introduced commit means earlier revisions are not affected.
	inst2 := Instance{ID: "i2", Chain: "c", Ranges: []Range{{Type: "GIT", Events: []Event{{Introduced: shas[2]}, {Fixed: shas[3]}}}}}
	if got := LiveAt(g, shas[1], inst2, ""); got.State != StateFixed {
		t.Errorf("before introduction: %s, want fixed", got.State)
	}
	if got := LiveAt(g, shas[2], inst2, ""); got.State != StateAffected {
		t.Errorf("at introduction: %s, want affected", got.State)
	}
}

func TestLiveAtMissingFixIsUnknown(t *testing.T) {
	dir, shas := testRepo(t)
	g := NewGit(dir)
	inst := Instance{ID: "i", Chain: "c", Ranges: []Range{{Type: "GIT", Events: []Event{{Introduced: "0"}, {Fixed: "0123456789012345678901234567890123456789"}}}}}
	got := LiveAt(g, shas[1], inst, "")
	if got.State != StateUnknown {
		t.Fatalf("state = %s, want unknown (%s)", got.State, got.Reason)
	}
}

func TestLiveAtLastAffectedAndLimit(t *testing.T) {
	dir, shas := testRepo(t)
	g := NewGit(dir)
	last := Instance{ID: "la", Chain: "c", Ranges: []Range{{Type: "GIT", Events: []Event{{Introduced: "0"}, {LastAffected: shas[2]}}}}}
	if got := LiveAt(g, shas[1], last, ""); got.State != StateAffected {
		t.Errorf("before last_affected: %s", got.State)
	}
	if got := LiveAt(g, shas[2], last, ""); got.State != StateFixed {
		t.Errorf("at last_affected: %s", got.State)
	}
	limit := Instance{ID: "lim", Chain: "c", Ranges: []Range{{Type: "GIT", Events: []Event{{Introduced: "0"}, {Limit: shas[3]}}}}}
	if got := LiveAt(g, shas[2], limit, ""); got.State != StateAffected {
		t.Errorf("before limit: %s", got.State)
	}
	if got := LiveAt(g, shas[3], limit, ""); got.State != StateFixed {
		t.Errorf("at limit: %s", got.State)
	}
}

func TestVersionTagsAndResolve(t *testing.T) {
	dir, shas := testRepo(t)
	g := NewGit(dir)
	git(t, dir, "tag", "v1", shas[1])
	git(t, dir, "tag", "v3", shas[3])
	tags, err := g.TagsContaining(shas[2])
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 1 || tags[0] != "v3" {
		t.Errorf("tags = %v, want [v3]", tags)
	}
	sha, name, err := g.ResolveVersion("1")
	if err != nil || sha != shas[1] || name != "v1" {
		t.Errorf("resolve version 1 = %s %s %v", sha, name, err)
	}
}

func TestSemverRangeNeedsVersion(t *testing.T) {
	dir, shas := testRepo(t)
	g := NewGit(dir)
	inst := Instance{ID: "s", Chain: "c", Versions: []string{"7.1"}, Ranges: []Range{{Type: "SEMVER", Events: []Event{{Introduced: "0"}, {Fixed: "7.2"}}}}}
	if got := LiveAt(g, shas[0], inst, ""); got.State != StateUnknown {
		t.Errorf("without version: %s", got.State)
	}
	if got := LiveAt(g, shas[0], inst, "7.1"); got.State != StateAffected {
		t.Errorf("listed version: %s", got.State)
	}
}

func TestMatrix(t *testing.T) {
	dir, shas := testRepo(t)
	g := NewGit(dir)
	git(t, dir, "tag", "n1.0", shas[1])
	git(t, dir, "tag", "n2.0", shas[3])
	inst := Instance{ID: "m", Chain: "c", Ranges: []Range{{Type: "GIT", Events: []Event{{Introduced: "0"}, {Fixed: shas[2]}}}}}
	m := Matrix(g, inst, []string{"n1.0", "n2.0"})
	if m["n1.0"] != StateAffected || m["n2.0"] != StateFixed {
		t.Fatalf("matrix = %v, want n1.0 affected, n2.0 fixed", m)
	}
	tags, err := g.ReleaseTags()
	if err != nil || len(tags) != 2 || tags[0] != "n1.0" || tags[1] != "n2.0" {
		t.Fatalf("release tags = %v %v", tags, err)
	}
	if mm, err := g.MajorMinorTags(); err != nil || len(mm) != 2 {
		t.Fatalf("major.minor tags = %v %v", mm, err)
	}
}
