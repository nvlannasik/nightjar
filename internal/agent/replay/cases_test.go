package replay

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/nvlannasik/nightjar/replay/cases"
)

// TestEveryReplayCasePasses replays every recorded production case offline against the code under
// test (spec §8.3): the phase gate. A failure is a loop, gate or guard change that would have decided
// a real incident differently; fix it there, never here.
func TestEveryReplayCasePasses(t *testing.T) {
	dirs, err := fs.ReadDir(cases.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		n++
		t.Run(d.Name(), func(t *testing.T) {
			c, err := ReadCase(cases.FS, d.Name())
			if err != nil {
				t.Fatal(err)
			}
			r := Replay(context.Background(), c)
			v := Score(r, c.Expect)
			for _, p := range v.Pending {
				t.Log(p)
			}
			if v.Outcome != OutcomePassed {
				t.Errorf("%s: %s\n gates %v\n answer %.300q", v.Outcome, strings.Join(v.Why, "; "), r.Gates, r.Answer)
			}
		})
	}
	if n == 0 {
		t.Fatal("no cases embedded")
	}
}
