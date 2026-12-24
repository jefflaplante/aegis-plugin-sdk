package mergetest

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/merge"
)

func TestBlend(t *testing.T) {
	a, b := pair(t)
	a.write("day", "both", "", "", body{Done: true})
	b.write("day", "both", "", "", body{Name: "note"})
	a.write("day", "notes", "", "", body{Done: true, Name: "from a"})
	b.write("day", "notes", "", "", body{Name: "from b"})
	ch := &merge.Choices{}
	asked := 0
	r := mergeWith(t, a, b, "merge-01", ch, func(it merge.Item) string {
		asked++
		if it.ID != "day/notes" {
			t.Fatalf("%+v", it)
		}
		return b.id
	})
	if asked != 1 || r.Conflicts != 2 || r.Changes != 2 {
		t.Fatalf("asked %d: %+v", asked, r)
	}
	for key, name := range map[string]string{"both": "note", "notes": "from b"} {
		if v := parse(b.live()["day/"+key].Body); !v.Done || v.Name != name {
			t.Fatalf("%s: %+v", key, v)
		}
	}
	mergeWith(t, b, a, "merge-02", ch, func(it merge.Item) string { t.Fatalf("asked again: %+v", it); return "" })
	if !reflect.DeepEqual(a.live(), b.live()) {
		t.Fatalf("a %v\nb %v", a.live(), b.live())
	}
}

func TestLooksTheSame(t *testing.T) {
	setup := func(t *testing.T) (*toy, *toy) {
		a, b := pair(t)
		a.write("item", "ia", "", at(1), body{Name: "from a", Code: "c"})
		b.write("item", "ib", "", at(2), body{Name: "from b", Code: "c"})
		a.write("item", "sa", "", at(1), body{Name: "sure", Code: "s"})
		b.write("item", "sb", "", at(2), body{Name: "sure", Code: "s"})
		a.write("list", "l", "", "", body{Name: "l"})
		a.write("entry", "ea", "", "", body{Name: "ea", List: "l", Item: "ia"})
		a.write("entry", "es", "", "", body{Name: "es", List: "l", Item: "sa"})
		return a, b
	}
	t.Run("both by default", func(t *testing.T) {
		a, b := setup(t)
		stage(t, a, b, "merge-01")
		r := items(t, b, "merge-01", merge.Choices{})
		if r.Alike != 1 || r.Unanswered != 0 || r.Conflicts != 0 || r.Items[0].ID != "item/ia~ib" || r.Items[0].Default != merge.BothSides {
			t.Fatalf("%+v", r)
		}
		mergeWith(t, a, b, "merge-01", &merge.Choices{}, byDefault)
		if b.name("item", "ia") != "from a" || b.name("item", "ib") != "from b" || b.name("item", "sa") != "" ||
			parse(b.live()["entry/es"].Body).Item != "sb" {
			t.Fatalf("%v", b.live())
		}
	})
	for _, keepSource := range []bool{true, false} {
		a, b := setup(t)
		before := b.live()
		want, name := a.id, "from a"
		if !keepSource {
			want, name = b.id, "from b"
		}
		ch := &merge.Choices{Alike: map[string]string{"item": want}}
		mergeWith(t, a, b, "merge-01", ch, func(it merge.Item) string { return want })
		if b.name("item", "ia") != "" || b.name("item", "ib") != name || parse(b.live()["entry/ea"].Body).Item != "ib" {
			t.Fatalf("%v", b.live())
		}
		// Undone, it is a question again.
		if _, err := b.merger().Undo("merge-01"); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(b.live(), before) {
			t.Fatalf("undo differs%s", diff(b.live(), before))
		}
		stage(t, a, b, "merge-02")
		if r := items(t, b, "merge-02", merge.Choices{}); r.Alike != 1 {
			t.Fatalf("%+v", r)
		}
		mergeWith(t, a, b, "merge-03", ch, byDefault)
		mergeWith(t, b, a, "merge-04", ch, func(it merge.Item) string { t.Fatalf("asked again: %+v", it); return "" })
		if a.name("item", "ia") != name || a.name("item", "ib") != "" || parse(a.live()["entry/ea"].Body).Item != "ia" {
			t.Fatalf("%v", a.live())
		}
		stage(t, a, b, "merge-05")
		if r := items(t, b, "merge-05", merge.Choices{}); r.Changes != 0 || r.Alike != 0 || r.SourceState != r.DestinationState {
			t.Fatalf("%+v", r)
		}
	}
	a, b := setup(t)
	stage(t, a, b, "merge-01")
	if _, err := b.merger().Plan("merge-01", merge.Choices{Alike: map[string]string{"item": "nobody"}}, "", 0); err == nil || !strings.Contains(err.Error(), "neither store") {
		t.Fatalf("%v", err)
	}
}

// One side removed a list and the other changed it; an entry under it that
// both hold, and changed, is a question of its own.
func TestNothingIsDroppedUnderARevivedParent(t *testing.T) {
	a, b := pair(t)
	a.write("list", "l", "", "", body{Name: "l"})
	a.write("entry", "e", "", "", body{Name: "e", List: "l"})
	mergeWith(t, a, b, "merge-01", &merge.Choices{}, byDefault)
	a.write("entry", "e", "", "", body{Name: "from a", List: "l"})
	b.write("entry", "e", "", "", body{Name: "from b", List: "l"})
	b.write("list", "l", "", "", body{Name: "renamed"})
	if _, err := a.db.Exec(`UPDATE r SET deleted = 1 WHERE kind = 'list'`); err != nil { // odd: its entry stays
		t.Fatal(err)
	}
	stage(t, a, b, "merge-02")
	r := items(t, b, "merge-02", merge.Choices{})
	found := false
	for _, it := range r.Items {
		found = found || (it.ID == "entry/e" && it.Conflict && it.Ask)
	}
	if !found {
		t.Fatalf("the source's edit is dropped and not listed: %+v", r)
	}
}
