package mergetest

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/merge"
)

func pair(t *testing.T) (*toy, *toy) { return newToy(t, "store-a"), newToy(t, "store-b") }

func TestCases(t *testing.T) {
	a, b := pair(t)
	a.write("item", "i1", "", at(1), body{Name: "one"})
	a.write("item", "gone", "", at(1), body{Name: "to go"})
	a.write("item", "both", "", at(1), body{Name: "both"})
	b.write("item", "i9", "", at(1), body{Name: "nine"})
	no := &merge.Choices{}
	r := mergeWith(t, a, b, "merge-01", no, byDefault)
	if r.Counts["item"][merge.Add] != 3 || r.Changes != 3 || r.Conflicts != 0 || b.name("item", "i9") != "nine" {
		t.Fatalf("%+v", r)
	}

	// Now with a base: a change on one side is taken or left without a
	// question, a removal is carried over, a double edit goes to the later.
	a.write("item", "i1", "", at(2), body{Name: "one, edited"})
	a.remove("item", "gone")
	a.write("item", "both", "", at(3), body{Name: "from a"})
	b.write("item", "both", "", at(4), body{Name: "from b"})
	r = mergeWith(t, a, b, "merge-02", no, byDefault)
	if b.name("item", "i1") != "one, edited" || b.name("item", "gone") != "" || b.name("item", "both") != "from b" {
		t.Fatalf("%v", b.live())
	}
	if r.Counts["item"][merge.Update] != 1 || r.Counts["item"][merge.Delete] != 1 || r.Conflicts != 1 {
		t.Fatalf("%+v", r)
	}
	// The kept one travels back without being a conflict again.
	r = mergeWith(t, b, a, "merge-03", no, byDefault)
	if a.name("item", "both") != "from b" || a.name("item", "i9") != "nine" || r.Conflicts != 0 {
		t.Fatalf("%+v %v", r, a.live())
	}
	stage(t, a, b, "merge-04")
	if r = items(t, b, "merge-04", *no); r.Changes != 0 || r.Conflicts != 0 || r.SourceState != r.DestinationState {
		t.Fatalf("a third merge has work: %+v", r)
	}
}

func TestEqualTimesPickOneSide(t *testing.T) {
	names := map[string]bool{}
	for _, way := range []bool{true, false} {
		a, b := pair(t)
		a.write("item", "i", "", at(1), body{Name: "A"})
		b.write("item", "i", "", at(1), body{Name: "B"})
		if !way {
			a, b = b, a
		}
		mergeWith(t, a, b, "merge-01", &merge.Choices{}, byDefault)
		names[b.name("item", "i")] = true
	}
	if len(names) != 1 {
		t.Fatalf("the direction decided: %v", names)
	}
}

func TestAskedConflicts(t *testing.T) {
	setup := func(t *testing.T) (*toy, *toy) {
		a, b := pair(t)
		a.write("list", "l", "", "", body{Name: "A"})
		b.write("list", "l", "", "", body{Name: "B"})
		a.write("entry", "e", "", "", body{Name: "ea", List: "l"})
		b.write("entry", "e", "", "", body{Name: "eb", List: "l"})
		return a, b
	}
	a, b := setup(t)
	h := stage(t, a, b, "merge-01")
	r := items(t, b, "merge-01", merge.Choices{})
	if r.Unanswered != 2 || !r.Items[0].Ask || r.Items[0].Default != merge.BothSides || r.Items[1].Default != b.id ||
		len(r.Items[0].Source) == 0 || len(r.Items[0].Destination) == 0 {
		t.Fatalf("%+v", r)
	}
	if _, err := b.merger().Apply("merge-01", merge.Choices{}, "src", r.Token, h.Digest); err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Fatalf("applied with open questions: %v", err)
	}

	ch := merge.Choices{Kinds: map[string]string{"list": merge.BothSides, "entry": a.id}}
	mergeWith(t, a, b, "merge-02", &ch, byDefault)
	if b.name("list", "l") != "B" || b.name("entry", "e") != "ea" || len(b.live()) != 3 {
		t.Fatalf("%v", b.live())
	}
	found := false
	for _, r := range b.live() {
		found = found || parse(r.Body).Name == "A (from src)"
	}
	if !found {
		t.Fatalf("no copy: %v", b.live())
	}
	mergeWith(t, b, a, "merge-03", &ch, func(it merge.Item) string { t.Fatalf("asked again: %+v", it); return "" })
	stage(t, a, b, "merge-04")
	if r := items(t, b, "merge-04", ch); r.Changes != 0 || r.SourceState != r.DestinationState {
		t.Fatalf("%+v", r)
	}
	if _, err := b.merger().Plan("merge-04", merge.Choices{Items: map[string]string{"list/l": "nobody"}}, "", 0); err != nil {
		t.Fatalf("an answer to nothing is not an error: %v", err)
	}
}

func TestPlanAndSettings(t *testing.T) {
	a, b := pair(t)
	a.write("plan", "plan", "", "", body{Name: "pa"})
	b.write("plan", "plan", "", "", body{Name: "pb"})
	a.write("setting", "s", "", "", body{Name: "sa"})
	r := mergeWith(t, a, b, "merge-01", &merge.Choices{}, byDefault)
	if b.name("plan", "plan") != "pb" || b.name("setting", "s") != "" || r.Conflicts != 2 || r.Unanswered != 0 {
		t.Fatalf("%+v", r)
	}
	mergeWith(t, a, b, "merge-02", &merge.Choices{Plan: a.id, Settings: map[string]string{"s": a.id}}, byDefault)
	if b.name("plan", "plan") != "pa" || b.name("setting", "s") != "sa" {
		t.Fatalf("%v", b.live())
	}
	// No plan of its own is not a choice to protect.
	c := newToy(t, "store-c")
	mergeWith(t, a, c, "merge-03", &merge.Choices{}, byDefault)
	if c.name("plan", "plan") != "pa" {
		t.Fatal("the only plan was not taken")
	}
}

func TestSameThingUnderTwoKeys(t *testing.T) {
	a, b := pair(t)
	a.write("item", "z-a", "ref:1", at(1), body{Name: "thing"})
	b.write("item", "a-b", "ref:1", at(1), body{Name: "thing"})
	a.write("list", "l", "", "", body{Name: "l"})
	a.write("entry", "e", "", "", body{Name: "e", List: "l", Item: "z-a"})
	mergeWith(t, a, b, "merge-01", &merge.Choices{}, byDefault)
	if got := parse(b.live()["entry/e"].Body).Item; got != "a-b" {
		t.Fatalf("points at %q", got)
	}
	b.write("item", "a-b", "ref:1", at(5), body{Name: "thing, renamed"})
	b.write("entry", "e2", "", "", body{Name: "e2", List: "l", Item: "a-b"})
	r := mergeWith(t, b, a, "merge-02", &merge.Choices{}, byDefault)
	if a.name("item", "z-a") != "thing, renamed" || parse(a.live()["entry/e2"].Body).Item != "z-a" || r.Conflicts != 0 {
		t.Fatalf("%+v %v", r, a.live())
	}
	stage(t, a, b, "merge-03")
	if r := items(t, b, "merge-03", merge.Choices{}); r.Changes != 0 || r.SourceState != r.DestinationState {
		t.Fatalf("%+v", r)
	}
}

func TestRevisionsAreMatchedByContent(t *testing.T) {
	a, b := pair(t)
	for _, s := range []*toy{a, b} {
		s.write("list", "l", "", "", body{Name: "l"})
	}
	b.write("list_rev", "", "", "", body{Name: "only b", List: "l"})
	b.write("list_rev", "", "", "", body{Name: "shared", List: "l"})
	rev := a.write("list_rev", "", "", "", body{Name: "shared", List: "l"})
	own := a.write("list_rev", "", "", "", body{Name: "only a", List: "l"})
	a.write("entry", "e1", "", "", body{Name: "e1", List: "l", Rev: rev})
	a.write("entry", "e2", "", "", body{Name: "e2", List: "l", Rev: own})
	mergeWith(t, a, b, "merge-01", &merge.Choices{}, byDefault)
	for e, want := range map[string]string{"entry/e1": "shared", "entry/e2": "only a"} {
		if got := b.name("list_rev", parse(b.live()[e].Body).Rev); got != want {
			t.Fatalf("%s points at the revision %q, want %q", e, got, want)
		}
	}
}

func TestRemovedParent(t *testing.T) {
	setup := func(t *testing.T) (*toy, *toy) {
		a, b := pair(t)
		a.write("list", "l", "", "", body{Name: "l"})
		a.write("entry", "e", "", "", body{Name: "e", List: "l"})
		mergeWith(t, a, b, "merge-01", &merge.Choices{}, byDefault)
		return a, b
	}
	t.Run("untouched", func(t *testing.T) {
		a, b := setup(t)
		a.remove("list", "l")
		if r := mergeWith(t, a, b, "merge-02", &merge.Choices{}, byDefault); r.Conflicts != 0 || len(b.live()) != 0 {
			t.Fatalf("%+v %v", r, b.live())
		}
	})
	for _, keep := range []bool{true, false} {
		for _, removedInSource := range []bool{true, false} {
			t.Run(fmt.Sprintf("keep=%v removedInSource=%v", keep, removedInSource), func(t *testing.T) {
				a, b := setup(t)
				gone, edited := a, b
				if !removedInSource {
					gone, edited = b, a
				}
				gone.remove("list", "l")
				edited.write("entry", "new", "", "", body{Name: "new", List: "l"})
				want := edited.id
				if !keep {
					want = gone.id
				}
				asked := 0
				ch := &merge.Choices{}
				mergeWith(t, a, b, "merge-02", ch, func(it merge.Item) string {
					asked++
					if it.ID != "list/l" || it.Default != edited.id {
						t.Fatalf("%+v", it)
					}
					return want
				})
				if asked != 1 {
					t.Fatalf("asked %d times", asked)
				}
				mergeWith(t, b, a, "merge-03", ch, func(it merge.Item) string { t.Fatalf("asked again: %+v", it); return "" })
				n := 0
				if keep {
					n = 3
				}
				if len(a.live()) != n || len(b.live()) != n {
					t.Fatalf("a %v\nb %v", a.live(), b.live())
				}
			})
		}
	}
}

func TestUndo(t *testing.T) {
	a, b := pair(t)
	a.write("item", "add", "ref:x", at(1), body{Name: "add"})
	a.write("item", "edit", "", at(5), body{Name: "edited in a"})
	a.write("list", "l", "", "", body{Name: "l"})
	a.write("entry", "e", "", "", body{Name: "e", List: "l", Item: "add"})
	b.write("item", "edit", "", at(1), body{Name: "original"})
	before := b.live()
	r := mergeWith(t, a, b, "merge-01", &merge.Choices{}, byDefault)
	merged := b.live()

	if _, err := b.merger().Undo("merge-01"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(b.live(), before) {
		t.Fatalf("undo left %v, want %v", b.live(), before)
	}
	if got, err := b.merger().Undo("merge-01"); err != nil || got.State != merge.Undone {
		t.Fatalf("undo twice: %v %v", got, err)
	}
	// What the undo left behind removes nothing from the source ...
	stage(t, b, a, "merge-02")
	if r := items(t, a, "merge-02", merge.Choices{}); r.Changes != 0 {
		t.Fatalf("the undone merge would change its source: %+v", r)
	}
	// ... and does not stop the same merge from being made again.
	again := mergeWith(t, a, b, "merge-03", &merge.Choices{}, byDefault)
	if again.Changes != r.Changes || !reflect.DeepEqual(b.live(), merged) {
		t.Fatalf("again: %+v\n%v\nwant %v", again, b.live(), merged)
	}
	if _, err := b.merger().Undo("merge-03"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(b.live(), before) {
		t.Fatalf("second undo left %v", b.live())
	}
}

func TestUndoRefused(t *testing.T) {
	a, b := pair(t)
	a.write("item", "i", "", at(1), body{Name: "thing"})
	mergeWith(t, a, b, "merge-01", &merge.Choices{}, byDefault)
	b.write("list", "l", "", "", body{Name: "mine"})
	b.write("entry", "e", "", "", body{Name: "logged since", List: "l", Item: "i"})
	now := b.live()
	if _, err := b.merger().Undo("merge-01"); err == nil || !strings.Contains(err.Error(), "logged since") {
		t.Fatalf("undone under a record that uses it: %v", err)
	}
	b.remove("entry", "e")
	b.write("item", "i", "", at(9), body{Name: "renamed"})
	if _, err := b.merger().Undo("merge-01"); err == nil || !strings.Contains(err.Error(), "renamed") {
		t.Fatalf("undone over an edit: %v", err)
	}
	_ = now
}

func TestApplyIsRefusedAfterAChange(t *testing.T) {
	a, b := pair(t)
	a.write("item", "i", "", at(1), body{Name: "i"})
	h := stage(t, a, b, "merge-01")
	r := items(t, b, "merge-01", merge.Choices{})
	apply := func(ch merge.Choices, token, digest string) error {
		_, err := b.merger().Apply("merge-01", ch, "src", token, digest)
		return err
	}
	if apply(merge.Choices{Plan: a.id}, r.Token, h.Digest) == nil {
		t.Fatal("other choices were taken")
	}
	if apply(merge.Choices{}, r.Token, "other") == nil {
		t.Fatal("a changed source was taken")
	}
	b.write("item", "j", "", at(1), body{Name: "j"})
	if apply(merge.Choices{}, r.Token, h.Digest) == nil {
		t.Fatal("a changed destination was taken")
	}
	if found, _ := filepath.Glob(filepath.Join(b.BackupDir(), "*")); len(found) != 0 {
		t.Fatalf("a refused merge left a backup: %v", found)
	}
	r = items(t, b, "merge-01", merge.Choices{})
	if err := apply(merge.Choices{}, r.Token, h.Digest); err != nil {
		t.Fatal(err)
	}
	// The answer was lost: the same call again gives the receipt.
	n := len(b.live())
	got, err := b.merger().Apply("merge-01", merge.Choices{}, "src", r.Token, h.Digest)
	if err != nil || got.State != merge.Applied || got.Changes != 1 || len(b.live()) != n {
		t.Fatalf("%+v %v", got, err)
	}
	if err := a.merger().Settle(got); err != nil {
		t.Fatal(err)
	}
	if rs, err := a.merger().Receipts("", 0); err != nil || len(rs) != 1 || rs[0].Direction != "out" {
		t.Fatalf("%+v %v", rs, err)
	}
	if rs, err := b.merger().Receipts("merge-01", 0); err != nil || len(rs) != 1 || len(rs[0].Items) != 1 {
		t.Fatalf("%+v %v", rs, err)
	}
	if _, err := os.Stat(filepath.Join(b.BackupDir(), got.Backup)); err != nil {
		t.Fatal(err)
	}
}

func TestRefusals(t *testing.T) {
	a, b := pair(t)
	a.write("item", "i", "", at(1), body{Name: "i"})
	if _, err := a.db.Exec(`UPDATE r SET body = '{"name":"invalid"}'`); err != nil { // from before a rule
		t.Fatal(err)
	}
	stage(t, a, b, "merge-01")
	if _, err := b.merger().Plan("merge-01", merge.Choices{}, "", 0); err == nil || !strings.Contains(err.Error(), "item/i") {
		t.Fatalf("a record that fails validation is not named: %v", err)
	}
	p, err := a.merger().Export(b.id, "", 1, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.merger().Export(b.id, "", 1, "stale"); err == nil || !strings.HasPrefix(err.Error(), "start again") {
		t.Fatalf("%v", err)
	}
	bad := *p
	bad.SHA256 = strings.Repeat("0", 64)
	if _, err := b.merger().Stage("merge-02", &bad); err == nil {
		t.Fatal("a damaged page was taken")
	}
	b.schema = 2
	if _, err := b.merger().Stage("merge-02", p); err == nil || !strings.Contains(err.Error(), "on the source first") {
		t.Fatalf("%v", err)
	}
	b.schema = 0
	if _, err := b.merger().Stage("merge-02", p); err == nil || !strings.Contains(err.Error(), "on the destination first") {
		t.Fatalf("%v", err)
	}
	b.schema = 1
	if _, err := newToy(t, "store-c").merger().Stage("merge-02", p); err == nil {
		t.Fatal("taken by a store it was not exported for")
	}
	a.busy = true
	if _, err := a.merger().Export(b.id, "", 1, ""); err == nil {
		t.Fatal("exported while busy")
	}
}

// TestProperty edits, removes and merges at random. After a merge each way
// the stores hold the same and a third has nothing to do; nothing live
// goes missing without the report saying so; an undo restores what was.
func TestProperty(t *testing.T) {
	rounds := 150
	if testing.Short() {
		rounds = 30
	}
	for seed := 0; seed < rounds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			property(t, rand.New(rand.NewSource(int64(seed))))
		})
	}
}

func property(t *testing.T, rnd *rand.Rand) {
	a, b := pair(t)
	stores := []*toy{a, b}
	clock, made, merges := 0, 0, 0
	edit := func(s *toy) {
		clock++
		stamp := at(clock - rnd.Intn(3)) // sometimes equal, sometimes behind
		pick := func(kind string) string {
			var keys []string
			for _, r := range s.live() {
				if r.Kind == kind {
					keys = append(keys, r.Key)
				}
			}
			if len(keys) == 0 {
				return ""
			}
			// The map's order is random: choose by content instead.
			best := keys[0]
			for _, k := range keys {
				if k < best {
					best = k
				}
			}
			if rnd.Intn(2) == 0 {
				return best
			}
			max := best
			for _, k := range keys {
				if k > max {
					max = k
				}
			}
			return max
		}
		name := fmt.Sprintf("v%d", clock)
		made++
		key := fmt.Sprintf("%s-%03d", s.id, made)
		switch rnd.Intn(12) {
		case 10:
			s.write("item", key, "", stamp, body{Name: fmt.Sprint("n", rnd.Intn(2)), Code: fmt.Sprint("c", rnd.Intn(3))})
		case 11:
			v := body{Done: rnd.Intn(2) == 0}
			if rnd.Intn(2) == 0 {
				v.Name = name
			}
			s.write("day", fmt.Sprint("day", rnd.Intn(3)), "", "", v)
		case 0:
			ref := ""
			if rnd.Intn(2) == 0 {
				ref = fmt.Sprintf("ref:%d", rnd.Intn(4))
				rs, err := rows(s.db, "WHERE kind = 'item' AND ref = ?", ref)
				if err != nil {
					t.Fatal(err)
				}
				if len(rs) > 0 {
					return
				}
			}
			s.write("item", key, ref, stamp, body{Name: name})
		case 1, 2:
			if k := pick("item"); k != "" {
				old := s.live()["item/"+k]
				s.write("item", k, old.Ref, stamp, body{Name: name})
			}
		case 3:
			s.write("list", key, "", "", body{Name: name})
			s.write("list_rev", "", "", "", body{Name: name, List: key})
		case 4:
			if k := pick("list"); k != "" {
				s.write("list", k, "", "", body{Name: name})
				s.write("list_rev", "", "", "", body{Name: name, List: k})
			}
		case 5, 6:
			if l := pick("list"); l != "" {
				s.write("entry", key, "", "", body{Name: name, List: l, Item: pick("item"), N: rnd.Intn(5)})
			}
		case 7:
			if k := pick("entry"); k != "" {
				v := parse(s.live()["entry/"+k].Body)
				v.N = rnd.Intn(5)
				s.write("entry", k, "", "", v)
			}
		case 8:
			kind := []string{"entry", "entry", "list", "item"}[rnd.Intn(4)]
			if k := pick(kind); k != "" {
				if kind == "item" {
					for _, r := range s.live() {
						if r.Kind == "entry" && parse(r.Body).Item == k {
							return // in use
						}
					}
				}
				s.remove(kind, k)
			}
		case 9:
			s.write("plan", "plan", "", "", body{Name: name})
		}
	}
	choose := func(it merge.Item) string {
		opts := []string{a.id, b.id}
		if it.CanBoth {
			opts = append(opts, merge.BothSides)
		}
		return opts[rnd.Intn(len(opts))]
	}
	next := func() string { merges++; return fmt.Sprintf("merge-%03d", merges) }
	for round := 0; round < 5; round++ {
		for i := 0; i < 12; i++ {
			edit(stores[rnd.Intn(2)])
		}
		x, y := a, b
		if rnd.Intn(2) == 0 {
			x, y = b, a
		}
		ch := &merge.Choices{Plan: stores[rnd.Intn(2)].id}
		id := next()
		before := y.live()
		r := mergeWith(t, x, y, id, ch, choose)
		after := y.live()
		rc, err := y.merger().Receipts(id, 0)
		if err != nil {
			t.Fatal(err)
		}
		deleted := map[string]bool{}
		for _, it := range rc[0].Items {
			if it.Outcome == merge.Delete {
				deleted[it.Kind+"/"+it.Key] = true
			}
		}
		for k := range before {
			if _, ok := after[k]; !ok && !deleted[k] {
				t.Fatalf("round %d: %s is gone and not reported", round, k)
			}
		}
		// Every entry points at a list and an item that are there.
		for k, rec := range after {
			if rec.Kind != "entry" {
				continue
			}
			v := parse(rec.Body)
			if _, ok := after["list/"+v.List]; !ok {
				t.Fatalf("round %d: %s has no list", round, k)
			}
			if v.Rev != "" && y.name("list_rev", v.Rev) == "" {
				t.Fatalf("round %d: %s points at no revision", round, k)
			}
		}
		if rnd.Intn(3) == 0 {
			if _, err := y.merger().Undo(id); err != nil {
				t.Fatal(err)
			}
			if got := y.live(); !reflect.DeepEqual(got, before) {
				t.Fatalf("round %d: undo differs%s", round, diff(got, before))
			}
			again := mergeWith(t, x, y, next(), ch, choose)
			if again.Changes != r.Changes || !reflect.DeepEqual(y.live(), after) {
				t.Fatalf("round %d: the merge made again differs (%d changes, was %d)%s", round, again.Changes, r.Changes, diff(y.live(), after))
			}
		}
		if rnd.Intn(4) == 0 {
			continue // one way only this time
		}
		mergeWith(t, y, x, next(), ch, func(it merge.Item) string {
			t.Fatalf("round %d: asked again on the way back: %+v", round, it)
			return ""
		})
		id = next()
		stage(t, x, y, id)
		if r := items(t, y, id, *ch); r.Changes != 0 || r.Conflicts != 0 || r.Alike != 0 || r.SourceState != r.DestinationState {
			t.Fatalf("round %d: not converged: %+v", round, r)
		}
	}
}

func diff(got, want map[string]merge.Record) string {
	out := ""
	for k, r := range want {
		if g, ok := got[k]; !ok || !reflect.DeepEqual(g, r) {
			out += fmt.Sprintf("\n  %s: got %q %s, want %q %s", k, g.Ref, g.Body, r.Ref, r.Body)
		}
	}
	for k, r := range got {
		if _, ok := want[k]; !ok {
			out += fmt.Sprintf("\n  %s: extra %q %s", k, r.Ref, r.Body)
		}
	}
	return out
}

// Every page is a call of its own, so all of them have to cut one list in
// one order, the remembered records the store has lost included.
func TestExportOrderIsFixed(t *testing.T) {
	a, b := pair(t)
	for i := range 30 {
		a.write("item", fmt.Sprintf("i%02d", i), "", at(1), body{Name: "x"})
	}
	mergeWith(t, a, b, "merge-01", &merge.Choices{}, byDefault)
	if _, err := b.db.Exec(`DELETE FROM r WHERE kind = 'item'`); err != nil {
		t.Fatal(err)
	}
	first := ""
	for range 5 {
		p, err := b.merger().Export(a.id, "", 1, "")
		if err != nil {
			t.Fatal(err)
		}
		if first == "" {
			first = p.SHA256
		}
		if p.SHA256 != first {
			t.Fatal("the same store was exported in another order")
		}
	}
}
