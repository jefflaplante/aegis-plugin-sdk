package mergetest

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/jefflaplante/aegis-plugin-sdk/merge"
)

// bulky is a toy that also holds rows a device can read again, and can be
// closed to a group of them, or to its items.
type bulky struct {
	*toy
	closed []string
}

type row struct {
	Group string `json:"g"`
	Month string `json:"m"`
	Key   string `json:"k"`
	N     int    `json:"n"`
}

func newBulky(t testing.TB, name string) *bulky {
	s := &bulky{toy: newToy(t, name)}
	if _, err := s.db.Exec(`CREATE TABLE b (grp TEXT, month TEXT, key TEXT, n INTEGER, PRIMARY KEY (grp, month, key));
		CREATE TABLE derived (grp TEXT PRIMARY KEY, total INTEGER)`); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *bulky) merger() *merge.Merger {
	return &merge.Merger{Host: s, Adapter: s, Plugin: "toy", Version: "1"}
}

func (s *bulky) Kinds() []merge.Kind {
	ks := s.toy.Kinds()
	for i := range ks {
		if ks[i].Name == "item" {
			ks[i].Group = "things"
		}
	}
	return ks
}

func (s *bulky) Closed(*sql.Tx) ([]string, error) { return s.closed, nil }

func bulkRows(q querier, where string, args ...any) ([]row, error) {
	rs, err := q.Query(`SELECT grp, month, key, n FROM b `+where+` ORDER BY grp, month, key`, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []row
	for rs.Next() {
		var r row
		if err := rs.Scan(&r.Group, &r.Month, &r.Key, &r.N); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rs.Err()
}

func (s *bulky) Chunks(tx *sql.Tx) ([]merge.Chunk, error) {
	all, err := bulkRows(tx, "")
	by := map[string]*merge.Chunk{}
	var names []string
	for _, r := range all {
		name := r.Group + "/" + r.Month
		if by[name] == nil {
			by[name] = &merge.Chunk{Name: name, Group: r.Group}
			names = append(names, name)
		}
		by[name].N++
		by[name].Digest += fmt.Sprint(r.Key, "=", r.N, ";")
	}
	sort.Strings(names)
	var out []merge.Chunk
	for _, n := range names {
		out = append(out, *by[n])
	}
	return out, err
}

func (s *bulky) Rows(tx *sql.Tx, chunk string) ([]json.RawMessage, error) {
	g, m, _ := strings.Cut(chunk, "/")
	rs, err := bulkRows(tx, `WHERE grp = ? AND month = ?`, g, m)
	var out []json.RawMessage
	for _, r := range rs {
		out = append(out, enc(r))
	}
	return out, err
}

type adder struct {
	tx     *sql.Tx
	groups map[string]bool
}

func (s *bulky) Adder(tx *sql.Tx, _ []string) (merge.Adder, error) {
	return &adder{tx, map[string]bool{}}, nil
}

type undoRow struct {
	Row   row  `json:"row"`
	Had   *int `json:"had,omitempty"`
	Total bool `json:"total,omitempty"`
}

func (a *adder) Add(_ merge.Chunk, rows []json.RawMessage) (merge.Added, error) {
	var out merge.Added
	for _, raw := range rows {
		var r row
		if err := json.Unmarshal(raw, &r); err != nil {
			return out, err
		}
		a.groups[r.Group] = true
		var have int
		err := a.tx.QueryRow(`SELECT n FROM b WHERE grp = ? AND month = ? AND key = ?`, r.Group, r.Month, r.Key).Scan(&have)
		u := undoRow{Row: r}
		switch {
		case errors.Is(err, sql.ErrNoRows):
			out.Added++
		case err != nil:
			return out, err
		case have == r.N:
			continue
		case r.N < 0: // a tombstone
			out.Removed = map[string]int{r.Group: out.Removed[r.Group] + 1}
			u.Had = &have
		case have < 0:
			out.Kept++
			continue
		case have > r.N:
			out.Kept++
			continue
		default:
			out.Replaced++
			u.Had = &have
		}
		if _, err := a.tx.Exec(`INSERT OR REPLACE INTO b VALUES (?, ?, ?, ?)`, r.Group, r.Month, r.Key, r.N); err != nil {
			return out, err
		}
		out.Undo = append(out.Undo, enc(u))
	}
	return out, nil
}

func derive(tx *sql.Tx) error {
	_, err := tx.Exec(`DELETE FROM derived; INSERT INTO derived SELECT grp, SUM(n) FROM b GROUP BY grp`)
	return err
}

func (a *adder) Done() ([]json.RawMessage, error) {
	return []json.RawMessage{enc(undoRow{Total: true})}, derive(a.tx)
}

func (s *bulky) TakeBack(tx *sql.Tx, next func() ([]json.RawMessage, error)) error {
	first := true
	for {
		list, err := next()
		if err != nil {
			return err
		}
		if list == nil {
			return derive(tx)
		}
		for _, raw := range list {
			var u undoRow
			if err := json.Unmarshal(raw, &u); err != nil {
				return err
			}
			if u.Total != first {
				return errors.New("not the last first")
			}
			first = false
			if u.Total {
				continue
			}
			if u.Had != nil {
				_, err = tx.Exec(`UPDATE b SET n = ? WHERE grp = ? AND month = ? AND key = ?`, *u.Had, u.Row.Group, u.Row.Month, u.Row.Key)
			} else {
				_, err = tx.Exec(`DELETE FROM b WHERE grp = ? AND month = ? AND key = ?`, u.Row.Group, u.Row.Month, u.Row.Key)
			}
			if err != nil {
				return err
			}
		}
	}
}

func (s *bulky) set(g, m, k string, n int) {
	s.t.Helper()
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO b VALUES (?, ?, ?, ?)`, g, m, k, n); err != nil {
		s.t.Fatal(err)
	}
}

func (s *bulky) all() []row {
	s.t.Helper()
	rs, err := bulkRows(s.db, "")
	if err != nil {
		s.t.Fatal(err)
	}
	return rs
}

// carry stages src for dst and returns the pages sent and the header.
func carry(t testing.TB, src, dst *bulky, id string) ([]*merge.Page, merge.Header) {
	t.Helper()
	st, err := dst.merger().State()
	if err != nil {
		t.Fatal(err)
	}
	var pages []*merge.Page
	digest := ""
	for n := 1; ; n++ {
		p, err := src.merger().Export(st.Store, st.State, n, digest)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dst.merger().Stage(id, p); err != nil {
			t.Fatal(err)
		}
		pages, digest = append(pages, p), p.Header.Digest
		if n == p.Pages {
			return pages, p.Header
		}
	}
}

func bulkMerge(t testing.TB, src, dst *bulky, id string) *merge.Report {
	t.Helper()
	_, h := carry(t, src, dst, id)
	plan, err := dst.merger().Plan(id, merge.Choices{}, "src", 0)
	if err != nil {
		t.Fatal(err)
	}
	r, err := dst.merger().Apply(id, merge.Choices{}, "src", plan.Token, h.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r.Rows, plan.Rows) || r.Changes != plan.Changes {
		t.Fatalf("the plan said %+v, the merge did %+v", plan, r)
	}
	return r
}

func TestBulkRows(t *testing.T) {
	a, b := newBulky(t, "store-a"), newBulky(t, "store-b")
	a.write("item", "i", "", at(1), body{Name: "i"})
	for i := range 5 {
		a.set("heart", "01", fmt.Sprint(i), 10)
		b.set("heart", "01", fmt.Sprint(i), 10)
		a.set("heart", "02", fmt.Sprint(i), 10+i)
		b.set("heart", "02", fmt.Sprint(i+3), 13)
	}
	before := b.all()
	pages, _ := carry(t, a, b, "merge-00")
	if len(pages) != 1 {
		t.Fatalf("%d pages", len(pages))
	}
	r := bulkMerge(t, a, b, "merge-01")
	// 0, 1 and 2 are new, 3 is the same, 4 is more complete at the source.
	if got := *r.Rows["heart"]; got != (merge.RowCount{Added: 3, Replaced: 1}) || r.Changes != 5 {
		t.Fatalf("%+v %+v", got, r)
	}
	after := b.all()
	back := bulkMerge(t, b, a, "merge-02")
	if got := *back.Rows["heart"]; got != (merge.RowCount{Added: 3}) || !reflect.DeepEqual(a.all(), after) {
		t.Fatalf("%+v\n%v\n%v", got, a.all(), after)
	}
	// Nothing is left to send.
	if again := bulkMerge(t, a, b, "merge-03"); again.Rows != nil || again.Changes != 0 {
		t.Fatalf("%+v", again)
	}
	// Undo goes one merge at a time.
	for _, id := range []string{"merge-03", "merge-01"} {
		if _, err := b.merger().Undo(id); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(b.all(), before) {
		t.Fatalf("undo left %v", b.all())
	}
	var total, left int
	if err := b.db.QueryRow(`SELECT total, (SELECT COUNT(*) FROM merge_rows) FROM derived`).Scan(&total, &left); err != nil || total != 5*10+5*13 || left != 0 {
		t.Fatalf("%d %d %v", total, left, err)
	}
	bulkMerge(t, a, b, "merge-04")
	if !reflect.DeepEqual(b.all(), after) {
		t.Fatalf("made again: %v", b.all())
	}
}

// A tombstone takes the row away in the other store, is counted, and comes
// back with undo.
func TestBulkRemoved(t *testing.T) {
	a, b := newBulky(t, "store-a"), newBulky(t, "store-b")
	a.set("heart", "01", "k", -1)
	b.set("heart", "01", "k", 5)
	before := b.all()
	if r := bulkMerge(t, b, a, "merge-00"); *r.Rows["heart"] != (merge.RowCount{Kept: 1}) || r.Changes != 0 || a.all()[0].N != -1 {
		t.Fatalf("%+v %v", r.Rows["heart"], a.all())
	}
	r := bulkMerge(t, a, b, "merge-01")
	if *r.Rows["heart"] != (merge.RowCount{Removed: 1}) || r.Changes != 1 || b.all()[0].N != -1 {
		t.Fatalf("%+v %v", r.Rows["heart"], b.all())
	}
	if _, err := b.merger().Undo("merge-01"); err != nil || !reflect.DeepEqual(b.all(), before) {
		t.Fatalf("%v %v", b.all(), err)
	}
}

// What a store is closed to never leaves the other one, records and rows
// alike, and is counted.
func TestClosedGroup(t *testing.T) {
	a, b := newBulky(t, "store-a"), newBulky(t, "store-b")
	a.write("item", "secret", "", at(1), body{Name: "secret-item"})
	a.write("list", "l", "", "", body{Name: "l"})
	a.set("heart", "01", "secret-row", 1)
	a.set("sleep", "01", "k", 1)
	b.write("item", "own", "", at(1), body{Name: "own"})
	b.set("heart", "01", "own", 1)
	b.closed = []string{"things", "heart"}
	pages, _ := carry(t, a, b, "merge-00")
	for _, p := range pages {
		if text := gunzip(t, p.Data); strings.Contains(text, "secret") {
			t.Fatalf("sent: %s", text)
		}
	}
	r := bulkMerge(t, a, b, "merge-01")
	if *r.Rows["heart"] != (merge.RowCount{Omitted: 1}) || *r.Rows["things"] != (merge.RowCount{Omitted: 1}) || r.Rows["sleep"].Added != 1 ||
		b.name("item", "secret") != "" || b.name("item", "own") != "own" || b.name("list", "l") != "l" || len(b.all()) != 2 {
		t.Fatalf("%+v %v %v", r, b.live(), b.all())
	}
	// What it is closed to does not count as a difference.
	if r = bulkMerge(t, a, b, "merge-1b"); r.Changes != 0 || r.SourceState != r.DestinationState {
		t.Fatalf("%+v", r)
	}
	// Open again, it comes.
	b.closed = nil
	bulkMerge(t, a, b, "merge-02")
	if b.name("item", "secret") == "" || len(b.all()) != 3 {
		t.Fatalf("%v %v", b.live(), b.all())
	}
	// Closed between the copy and the plan: nothing of it is taken.
	for _, g := range []string{"things", "heart"} {
		a.write("item", "late", "", at(2), body{Name: "late"})
		a.set("heart", "03", "late", 1)
		b.closed = nil
		carry(t, a, b, "merge-03")
		b.closed = []string{g}
		if _, err := b.merger().Plan("merge-03", merge.Choices{}, "", 0); err == nil || !strings.Contains(err.Error(), "switched off here") {
			t.Fatalf("%s: %v", g, err)
		}
	}
	if _, err := a.merger().Export(b.id, "", 1, ""); err == nil || !strings.Contains(err.Error(), "merge_state") {
		t.Fatalf("exported without the state: %v", err)
	}
}

// What the device says is switched off is left out like what the store is
// closed to: nothing is copied, and nothing that is here goes, though it
// was removed or replaced at the source.
func TestShutByTheDevice(t *testing.T) {
	a, b := newBulky(t, "store-a"), newBulky(t, "store-b")
	a.write("item", "one", "", at(1), body{Name: "one"})
	a.set("heart", "01", "k", 1)
	bulkMerge(t, a, b, "merge-00")
	a.write("item", "one", "", at(2), body{Name: "changed"})
	a.write("item", "two", "", at(2), body{Name: "two"})
	a.set("heart", "01", "k", -1)
	a.set("heart", "01", "new", 1)
	a.set("sleep", "01", "k", 1)
	shut := func() *merge.Merger {
		m := b.merger()
		m.Shut = []string{"things", "heart", "heart"}
		return m
	}
	bring := func(mergeID string, st *merge.State) *merge.Page {
		t.Helper()
		p, err := a.merger().Export(b.id, st.State, 1, "")
		if err != nil || p.Pages != 1 {
			t.Fatalf("%+v %v", p, err)
		}
		if _, err := b.merger().Stage(mergeID, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	st, err := shut().State()
	if err != nil {
		t.Fatal(err)
	}
	p := bring("merge-01", st)
	if text := gunzip(t, p.Data); strings.Contains(text, "two") || strings.Contains(text, "heart") {
		t.Fatalf("sent: %s", text)
	}
	r, err := shut().Plan("merge-01", merge.Choices{}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.Rows["things"].Omitted != 2 || r.Rows["heart"].Omitted == 0 || r.Changes != 1 {
		t.Fatalf("%+v %+v %+v", r, r.Rows["things"], r.Rows["heart"])
	}
	// Switched on or off since the plan: it is not what was looked at.
	if _, err := b.merger().Apply("merge-01", merge.Choices{}, "", r.Token, p.Header.Digest); err == nil {
		t.Fatal("applied with other switches than planned")
	}
	if _, err := shut().Apply("merge-01", merge.Choices{}, "", r.Token, p.Header.Digest); err != nil {
		t.Fatal(err)
	}
	if b.name("item", "one") != "one" || b.name("item", "two") != "" || len(b.all()) != 2 {
		t.Fatalf("%v %v", b.live(), b.all())
	}
	// Switched off after the copy: nothing of it is taken.
	if st, err = b.merger().State(); err != nil {
		t.Fatal(err)
	}
	bring("merge-02", st)
	if _, err := shut().Plan("merge-02", merge.Choices{}, "", 0); err == nil || !strings.Contains(err.Error(), "switched off here") {
		t.Fatal(err)
	}
	// Switched on again, it comes.
	bulkMerge(t, a, b, "merge-03")
	if b.name("item", "one") != "changed" || b.name("item", "two") != "two" {
		t.Fatal(b.live())
	}
}

// The pages are of one moment, and kept until the source is read again.
func TestExportIsOneReading(t *testing.T) {
	a, b := newBulky(t, "store-a"), newBulky(t, "store-b")
	rnd := rand.New(rand.NewSource(1))
	for i := range 30000 {
		a.set("heart", fmt.Sprintf("%03d", i/300), fmt.Sprintf("%x-%d", rnd.Int63(), i), i)
	}
	st, err := b.merger().State()
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.merger().Export(b.id, st.State, 1, "")
	if err != nil || p.Pages < 3 {
		t.Fatalf("%+v %v", p, err)
	}
	a.set("heart", "000", "late", 1) // a device goes on writing
	if _, err := b.merger().Stage("merge-01", p); err != nil {
		t.Fatal(err)
	}
	for n := 2; n <= p.Pages; n++ {
		q, err := a.merger().Export(b.id, st.State, n, p.Header.Digest)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.merger().Stage("merge-01", q); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := b.merger().Plan("merge-01", merge.Choices{}, "", 0)
	if err != nil || plan.Rows["heart"].Added != 30000 {
		t.Fatalf("%+v %v", plan, err)
	}
	head, err := a.merger().Export(b.id, st.State, 0, "")
	if err != nil || head.Header.Digest != p.Header.Digest {
		t.Fatalf("%+v %v", head, err)
	}
	var left int
	if err := a.db.QueryRow(`SELECT COUNT(*) FROM merge_export`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d pages are left: %v", left, err)
	}
	if _, err := a.merger().Export(b.id, st.State, 2, p.Header.Digest); err == nil || !strings.Contains(err.Error(), "start again") {
		t.Fatalf("%v", err)
	}
	// Another destination's export takes the place of this one.
	c := newBulky(t, "store-c")
	st, _ = c.merger().State()
	if _, err := a.merger().Export(c.id, st.State, 1, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := a.merger().Export(b.id, st.State, 2, p.Header.Digest); err == nil || !strings.Contains(err.Error(), "start again") {
		t.Fatalf("%v", err)
	}
}

// Stopped at any step, the rows are as before or all there.
func TestBulkStoppedAnywhere(t *testing.T) {
	a, b := newBulky(t, "store-a"), newBulky(t, "store-b")
	for i := range 4 {
		a.set("heart", fmt.Sprint("0", i), "k", 2)
	}
	b.set("heart", "00", "k", 1)
	before := b.all()
	_, h := carry(t, a, b, "merge-01")
	plan, err := b.merger().Plan("merge-01", merge.Choices{}, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	try := func(want []row, last string, run func(m *merge.Merger) error) {
		t.Helper()
		seen := map[string]bool{}
		for n := 1; ; n++ {
			m := b.merger()
			at := stopAt(m, n)
			err := run(m)
			if err == nil {
				break
			}
			if !errors.Is(err, errStop) {
				t.Fatal(err)
			}
			seen[*at] = true
			if *at == "committed" {
				break
			}
			if !reflect.DeepEqual(b.all(), want) {
				t.Fatalf("stopped at %q: %v", *at, b.all())
			}
		}
		if !seen[last] {
			t.Fatalf("never stopped at %q: %v", last, seen)
		}
	}
	try(before, "added rows", func(m *merge.Merger) error {
		_, err := m.Apply("merge-01", merge.Choices{}, "", plan.Token, h.Digest)
		return err
	})
	merged := b.all()
	if len(merged) != 4 {
		t.Fatalf("%v", merged)
	}
	try(merged, "took rows back", func(m *merge.Merger) error { _, err := m.Undo("merge-01"); return err })
	if !reflect.DeepEqual(b.all(), before) {
		t.Fatalf("%v", b.all())
	}
}
