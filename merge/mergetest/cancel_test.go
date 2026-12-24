package mergetest

import (
	"database/sql"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/merge"
)

// gate is a store whose writers take a lock, as a plugin's do.
type gate struct {
	*toy
	mu *sync.Mutex
}

func (g gate) Locked(fn func(*sql.DB) error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return fn(g.db)
}

func cancelled(err error) bool { return err != nil && strings.Contains(err.Error(), "cancelled") }

// TestCancelledBeforeItArrives: a call that comes after the cancel does
// nothing, and a new try works.
func TestCancelledBeforeItArrives(t *testing.T) {
	a, b := pair(t)
	a.write("item", "i", "", at(5), body{Name: "from a"})
	h := stage(t, a, b, "merge-01")
	plan := items(t, b, "merge-01", merge.Choices{})
	apply := func(attempt string) error {
		_, err := b.merger().ApplyAttempt("merge-01", attempt, merge.Choices{}, "src", plan.Token, h.Digest)
		return err
	}
	if r, err := b.merger().Cancel("merge-01", "attempt-1", 0); r != nil || err != nil {
		t.Fatalf("%v %v", r, err)
	}
	if err := apply("attempt-1"); !cancelled(err) || len(b.live()) != 0 {
		t.Fatalf("%v, %v", err, b.live())
	}
	if err := apply("attempt-2"); err != nil {
		t.Fatal(err)
	}
	merged := b.live()
	// Cancelling what was done undoes nothing: it says that it was done.
	if r, err := b.merger().Cancel("merge-01", "attempt-2", 0); err != nil || r.State != merge.Applied || len(r.Items) != 1 {
		t.Fatalf("%+v %v", r, err)
	}

	// The same for an undo.
	if r, err := b.merger().Cancel("merge-01", "attempt-3", 0); err != nil || r.State != merge.Applied {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := b.merger().UndoAttempt("merge-01", "attempt-3"); !cancelled(err) || !reflect.DeepEqual(b.live(), merged) {
		t.Fatalf("%v, %v", err, b.live())
	}
	if _, err := b.merger().UndoAttempt("merge-01", "attempt-4"); err != nil {
		t.Fatal(err)
	}
	if r, err := b.merger().Cancel("merge-01", "attempt-4", 0); err != nil || r.State != merge.Undone {
		t.Fatalf("%+v %v", r, err)
	}
}

// TestCancelWhileOthersWait: the apply (then the undo) and the cancel both
// wait behind a slow write, in either order. What the cancel answers is how
// it stays.
func TestCancelWhileOthersWait(t *testing.T) {
	seen := map[bool]int{}
	for i := 0; i < 60; i++ {
		a, b := pair(t)
		a.write("item", "i", "", at(5), body{Name: "from a"})
		h := stage(t, a, b, "merge-01")
		plan := items(t, b, "merge-01", merge.Choices{})
		mu := &sync.Mutex{}
		m := func() *merge.Merger {
			x := b.merger()
			x.Host = gate{b, mu}
			return x
		}
		race := func(call func()) *merge.Report {
			mu.Lock() // the slow write
			var wg sync.WaitGroup
			var r *merge.Report
			var err error
			run := func(f func()) {
				wg.Add(1)
				go func() { defer wg.Done(); f() }()
			}
			cancel := func() { r, err = m().Cancel("merge-01", "attempt-1", 0) }
			if i%2 == 0 {
				run(call)
				run(cancel)
			} else {
				run(cancel)
				run(call)
			}
			mu.Unlock()
			wg.Wait()
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		r := race(func() {
			_, _ = m().ApplyAttempt("merge-01", "attempt-1", merge.Choices{}, "src", plan.Token, h.Digest)
		})
		if done := len(b.live()) == 1; done != (r != nil) {
			t.Fatalf("merged %v, the cancel said %+v", done, r)
		}
		seen[r != nil]++
		if r == nil {
			if _, err := m().ApplyAttempt("merge-01", "attempt-0", merge.Choices{}, "src", plan.Token, h.Digest); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := m().Cancel("merge-01", "attempt-0", 0); err != nil {
			t.Fatal(err)
		}
		// attempt-1 may be cancelled already: a new name for the undo.
		mu.Lock()
		var wg sync.WaitGroup
		var u *merge.Report
		var err error
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = m().UndoAttempt("merge-01", "attempt-9") }()
		go func() { defer wg.Done(); u, err = m().Cancel("merge-01", "attempt-9", 0) }()
		mu.Unlock()
		wg.Wait()
		if err != nil || u == nil || (u.State == merge.Undone) != (len(b.live()) == 0) {
			t.Fatalf("undo: %+v %v, %v", u, err, b.live())
		}
	}
	t.Logf("done before the cancel %d times, after it %d", seen[true], seen[false])
}

// TestLeft counts what only the source still holds, also when an earlier
// merge decided it.
func TestLeft(t *testing.T) {
	a, b := pair(t)
	a.write("item", "same", "", at(1), body{Name: "same"})
	b.write("item", "same", "", at(1), body{Name: "same"})
	a.write("item", "new", "", at(1), body{Name: "new"})
	a.write("item", "older", "", at(1), body{Name: "older"})
	b.write("item", "older", "", at(5), body{Name: "newer"})
	b.write("item", "mine", "", at(5), body{Name: "mine"})
	a.write("plan", "plan", "", "", body{Name: "pa"})
	b.write("plan", "plan", "", "", body{Name: "pb"})
	a.write("setting", "s", "", "", body{Name: "sa"})
	want := map[string]int{"item": 1, "plan": 1, "setting": 1}
	for _, id := range []string{"merge-01", "merge-02"} {
		if r := mergeWith(t, a, b, id, &merge.Choices{}, byDefault); !reflect.DeepEqual(r.Left, want) {
			t.Fatalf("%s: %v, want %v", id, r.Left, want)
		}
	}
	r := mergeWith(t, a, b, "merge-03", &merge.Choices{Plan: a.id, Settings: map[string]string{"s": a.id}}, byDefault)
	if !reflect.DeepEqual(r.Left, map[string]int{"item": 1}) {
		t.Fatalf("%v", r.Left)
	}
}
