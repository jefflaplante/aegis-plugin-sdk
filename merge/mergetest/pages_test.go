package mergetest

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/merge"
)

// TestPlanPages: further pages of a plan are read, not merged again, and
// are what the plan had; they give no way around Apply's own checks.
func TestPlanPages(t *testing.T) {
	a, b := pair(t)
	long := strings.Repeat("x", 6<<10)
	for i := range 200 {
		a.write("item", fmt.Sprintf("i%03d", i), "", at(1), body{Name: fmt.Sprintf("a %d %s", i, long)})
		b.write("item", fmt.Sprintf("i%03d", i), "", at(2), body{Name: fmt.Sprintf("b %d %s", i, long)})
	}
	h := stage(t, a, b, "merge-01")
	runs := 0
	m := b.merger()
	m.Step = func(name string) error {
		if name == "compared" {
			runs++
		}
		return nil
	}
	first, err := m.Plan("merge-01", merge.Choices{}, "src", 0)
	if err != nil || first.Next == 0 {
		t.Fatalf("one page is not enough for this test: %v", err)
	}
	seen, pages := len(first.Items), 1
	for next := first.Next; next > 0; pages++ {
		again, err := b.merger().Plan("merge-01", merge.Choices{}, "src", next)
		if err != nil {
			t.Fatal(err)
		}
		// That plan was made again and kept its own later pages.
		if _, err := m.Plan("merge-01", merge.Choices{}, "src", 0); err != nil {
			t.Fatal(err)
		}
		before := runs
		page, err := m.PlanPage("merge-01", first.Token, next)
		if err != nil || page == nil {
			t.Fatalf("%v %v", page, err)
		}
		if runs != before {
			t.Fatal("a page ran the merge")
		}
		if !reflect.DeepEqual(page, again) {
			t.Fatalf("page at %d differs from the plan's", next)
		}
		seen, next = seen+len(page.Items), page.Next
	}
	if seen != 200 || pages < 3 {
		t.Fatalf("%d items on %d pages", seen, pages)
	}

	if p, err := m.PlanPage("merge-01", "another", first.Next); p != nil || err != nil {
		t.Fatalf("%v %v", p, err)
	}
	if p, err := m.PlanPage("merge-02", first.Token, first.Next); p != nil || err != nil {
		t.Fatalf("%v %v", p, err)
	}
	// Written to since: the kept page can still be read, the merge not made.
	b.write("item", "i000", "", at(9), body{Name: "changed"})
	if p, err := m.PlanPage("merge-01", first.Token, first.Next); p == nil || err != nil {
		t.Fatalf("%v %v", p, err)
	}
	if _, err := m.Apply("merge-01", merge.Choices{}, "src", first.Token, h.Digest); err == nil || !strings.Contains(err.Error(), "something changed") {
		t.Fatalf("%v", err)
	}
	// Another plan forgets the pages of this one.
	if _, err := m.Plan("merge-01", merge.Choices{}, "src", 0); err != nil {
		t.Fatal(err)
	}
	if p, err := m.PlanPage("merge-01", first.Token, first.Next); p != nil || err != nil {
		t.Fatalf("%v %v", p, err)
	}
}

func TestBriefReceipt(t *testing.T) {
	few := &merge.Report{Choices: &merge.Choices{Items: map[string]string{"a": "b"}}}
	if few.Brief() != few {
		t.Fatal("a short one is sent whole")
	}
	many := &merge.Report{Merge: "m", Choices: &merge.Choices{Items: map[string]string{}}}
	for i := range 1000 {
		many.Choices.Items[fmt.Sprint(i)] = "x"
	}
	if r := many.Brief(); r.Choices != nil || r.Merge != "m" || many.Choices == nil {
		t.Fatalf("%+v", r)
	}
}
