package llvmhunt

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// heldLock: main holds mu across the thread's creation. A schedule that
// gives the thread its lock before main's unlock, or main's join before
// the thread is through, cannot be followed.
const heldLock = `#include "g2l.h"
static g2l_mutex_t mu;
static int x;
static void *w(void *a) { (void)a; g2l_mutex_lock(&mu); x++; g2l_mutex_unlock(&mu); return 0; }
int main(void) {
  g2l_thread_t t;
  g2l_mutex_init(&mu);
  g2l_mutex_lock(&mu);
  g2l_thread_create(&t, w, 0);
  x++;
  g2l_mutex_unlock(&mu);
  g2l_thread_join(&t);
  return 0;
}
`

// A schedule the program cannot follow stops the run at once with the
// shim's message and G2L_SCHEDULE_STUCK, instead of hanging it (#440).
func TestScheduleNotFollowed(t *testing.T) {
	if _, err := exec.LookPath("clang"); err != nil {
		t.Skip("clang not found")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "held.c")
	if err := os.WriteFile(src, []byte(heldLock), 0o644); err != nil {
		t.Fatal(err)
	}
	inc, err := filepath.Abs("../../examples/llvm/race")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "held")
	if out, err := exec.Command("clang", "-O1", "-DG2L_REPLAY", "-Wall", "-Werror", "-I"+inc, src, "-o", bin, "-lpthread").CombinedOutput(); err != nil {
		t.Fatalf("clang: %v\n%s", err, out)
	}
	for _, c := range []struct{ schedule, want string }{
		{"0 0 1 1", "step 2: thread 1 has the turn but was not created"},
		{"0 0 0 1 1", "step 4: thread 1 waits for a lock that is held"},
		{"0 0 0 0 1 1 0", "step 6: thread 0 joins thread 1, which has not finished"},
		{"0 0 0 0 1 1 1 1 1", "step 7: thread 1 has the turn but has returned"},
		{"0 0 0 0", ""},
		{"0 0 0 0 1 1 1 0", ""},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, bin)
		cmd.Env = append(os.Environ(), "G2L_SCHEDULE="+c.schedule)
		out, err := cmd.CombinedOutput()
		hung := ctx.Err() == context.DeadlineExceeded
		cancel()
		if hung {
			t.Errorf("schedule %q: the run hung", c.schedule)
			continue
		}
		got := scheduleStuck(string(out))
		if c.want == "" {
			if err != nil || got != "" {
				t.Errorf("schedule %q: %v, %q; want a clean run", c.schedule, err, out)
			}
			continue
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 86 {
			t.Errorf("schedule %q: %v; want exit 86", c.schedule, err)
		}
		if !strings.Contains(got, c.want) || !strings.HasSuffix(got, "the schedule does not apply to this program") {
			t.Errorf("schedule %q: %q; want %q", c.schedule, got, c.want)
		}
	}
}
