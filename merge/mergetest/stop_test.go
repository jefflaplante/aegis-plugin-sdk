package mergetest

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/merge"
)

var errStop = errors.New("stopped here")

// stopAt fails the nth step.
func stopAt(m *merge.Merger, n int) *string {
	at := ""
	m.Step = func(name string) error {
		if n--; n == 0 {
			at = name
			return errStop
		}
		return nil
	}
	return &at
}

// TestStoppedAnywhere stops an apply and an undo at every step: either
// nothing has changed, or all of it has and the receipt says so.
func TestStoppedAnywhere(t *testing.T) {
	a, b := pair(t)
	a.write("item", "i", "", at(5), body{Name: "edited"})
	a.write("item", "new", "", at(1), body{Name: "new"})
	a.write("list", "l", "", "", body{Name: "l"})
	a.write("list_rev", "", "", "", body{Name: "l", List: "l"})
	a.write("entry", "e", "", "", body{Name: "e", List: "l", Item: "new"})
	b.write("item", "i", "", at(1), body{Name: "original"})
	before := b.live()
	h := stage(t, a, b, "merge-01")
	plan := items(t, b, "merge-01", merge.Choices{})

	steps := map[string]bool{}
	done := false
	for n := 1; !done; n++ {
		m := b.merger()
		at := stopAt(m, n)
		_, err := m.Apply("merge-01", merge.Choices{}, "src", plan.Token, h.Digest)
		steps[*at] = true
		switch {
		case err == nil:
			t.Fatal("ran past every step without the last one stopping it")
		case !errors.Is(err, errStop):
			t.Fatal(err)
		case *at == "committed":
			done = true
		case !reflect.DeepEqual(b.live(), before):
			t.Fatalf("stopped at %q, the store changed: %v", *at, b.live())
		}
		if *at != "committed" {
			if left, _ := filepath.Glob(filepath.Join(b.BackupDir(), "*")); len(left) != 0 {
				t.Fatalf("stopped at %q, a backup was left: %v", *at, left)
			}
		}
	}
	for _, want := range []string{"backed up", "compared", "wrote entry", "written", "remembered", "logged", "commit"} {
		if !steps[want] {
			t.Errorf("never stopped at %q: %v", want, steps)
		}
	}
	// It was committed though the answer was an error: asking again tells.
	r, err := b.merger().Apply("merge-01", merge.Choices{}, "src", plan.Token, h.Digest)
	if err != nil || r.State != merge.Applied || r.Changes != plan.Changes {
		t.Fatalf("%+v %v", r, err)
	}
	merged := b.live()

	for n := 1; ; n++ {
		m := b.merger()
		at := stopAt(m, n)
		_, err := m.Undo("merge-01")
		if err == nil {
			break
		}
		if !errors.Is(err, errStop) {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(b.live(), merged) {
			t.Fatalf("undo stopped at %q, the store changed", *at)
		}
	}
	if !reflect.DeepEqual(b.live(), before) {
		t.Fatalf("%s", diff(b.live(), before))
	}
}

// TestThreeStores: a phone and a tablet, each with data of its own, and
// the gateway's store between them.
func TestThreeStores(t *testing.T) {
	phone, tablet, server := newToy(t, "phone"), newToy(t, "tablet"), newToy(t, "server")
	phone.write("item", "p", "ref:1", at(1), body{Name: "thing"})
	tablet.write("item", "a", "ref:1", at(2), body{Name: "thing, tablet"})
	tablet.write("item", "z", "", at(2), body{Name: "tablet only"})
	server.write("item", "s", "ref:1", at(1), body{Name: "thing"})
	n := 0
	both := func(x, y *toy) int {
		changes := 0
		ch := &merge.Choices{}
		for _, p := range [][2]*toy{{x, y}, {y, x}} {
			n++
			changes += mergeWith(t, p[0], p[1], "merge-0"+string(rune('a'+n)), ch, byDefault).Changes
		}
		return changes
	}
	both(phone, server)
	both(tablet, server)
	both(phone, server)
	if c := both(tablet, server) + both(phone, server); c != 0 {
		t.Fatalf("%d changes after everything was merged", c)
	}
	for _, s := range []*toy{phone, tablet, server} {
		names := map[string]bool{}
		for _, r := range s.live() {
			names[parse(r.Body).Name] = true
		}
		if len(s.live()) != 2 || !names["thing, tablet"] || !names["tablet only"] {
			t.Fatalf("%s: %v", s.id, s.live())
		}
	}
	server.remove("item", "z")
	both(phone, server)
	both(tablet, server)
	if len(phone.live()) != 1 || len(tablet.live()) != 1 {
		t.Fatalf("a removal did not reach both: %v %v", phone.live(), tablet.live())
	}
}
