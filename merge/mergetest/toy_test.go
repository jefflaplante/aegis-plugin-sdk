package mergetest

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/merge"
	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	_ "modernc.org/sqlite"
)

// toy is a store with one kind for each rule: item (newest wins, has a
// Ref), list (asked, both may stay), list_rev (content), entry (asked, a
// child of a list, points at an item and a list_rev), day (asked, but
// blended), plan and setting. Items with one code look the same.
type toy struct {
	t      testing.TB
	db     *sql.DB
	dir    string
	id     string
	schema int
	busy   bool
}

type body struct {
	Name string   `json:"name,omitempty"`
	List string   `json:"list,omitempty"`
	Item string   `json:"item,omitempty"`
	Rev  string   `json:"rev,omitempty"` // a list_rev's key
	N    int      `json:"n,omitempty"`
	Use  []string `json:"use,omitempty"` // the plan's lists
	Code string   `json:"code,omitempty"`
	Done bool     `json:"done,omitempty"` // a day
}

func newToy(t testing.TB, name string) *toy {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "toy.db")+"?_pragma=journal_mode(WAL)&_pragma=synchronous(OFF)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(2)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE r (kind TEXT, key TEXT, ref TEXT, updated TEXT, deleted INTEGER, body TEXT, seq INTEGER,
		PRIMARY KEY (kind, key)); CREATE UNIQUE INDEX r_ref ON r(kind, ref) WHERE ref <> ''`); err != nil {
		t.Fatal(err)
	}
	return &toy{t: t, db: db, dir: dir, id: name, schema: 1}
}

func (s *toy) merger() *merge.Merger {
	return &merge.Merger{Host: s, Adapter: s, Plugin: "toy", Version: "1"}
}

func (s *toy) Locked(fn func(*sql.DB) error) error { return fn(s.db) }
func (s *toy) BackupDir() string                   { return filepath.Join(s.dir, "backups") }
func (s *toy) Schema() int                         { return s.schema }
func (s *toy) StoreID(*sql.Tx) (string, error)     { return s.id, nil }
func (s *toy) Ready(*sql.Tx) error {
	if s.busy {
		return plugin.Refuse("busy")
	}
	return nil
}
func (s *toy) Kinds() []merge.Kind {
	return []merge.Kind{{Name: "item", Rule: merge.Newest}, {Name: "list_rev", Content: true},
		{Name: "list", Rule: merge.Ask, KeepBoth: true}, {Name: "entry", Rule: merge.Ask}, {Name: "day", Rule: merge.Ask},
		{Name: "plan", Rule: merge.Plan}, {Name: "setting", Rule: merge.Setting}}
}

type querier interface {
	Query(string, ...any) (*sql.Rows, error)
	Exec(string, ...any) (sql.Result, error)
}

func rows(q querier, where string, args ...any) ([]merge.Record, error) {
	rs, err := q.Query(`SELECT kind, key, ref, updated, deleted, body FROM r `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []merge.Record
	for rs.Next() {
		var r merge.Record
		var b string
		if err := rs.Scan(&r.Kind, &r.Key, &r.Ref, &r.Updated, &r.Deleted, &b); err != nil {
			return nil, err
		}
		r.Body = json.RawMessage(b)
		out = append(out, r)
	}
	return out, rs.Err()
}

func (s *toy) Records(tx *sql.Tx) ([]merge.Record, error) { return rows(tx, "") }
func (s *toy) Get(tx *sql.Tx, kind, key string) (merge.Record, bool, error) {
	rs, err := rows(tx, "WHERE kind = ? AND key = ?", kind, key)
	if err != nil || len(rs) == 0 {
		return merge.Record{}, false, err
	}
	return rs[0], true, nil
}

func parse(b json.RawMessage) body {
	var v body
	if err := json.Unmarshal(b, &v); err != nil {
		panic(err)
	}
	return v
}

func enc(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func (s *toy) Map(kind string, b json.RawMessage, f merge.MapID) (json.RawMessage, error) {
	v := parse(b)
	if v.List != "" {
		v.List, _ = f("list", v.List)
	}
	if v.Item != "" {
		v.Item, _ = f("item", v.Item)
	}
	if v.Rev != "" {
		if to, ok := f("list_rev", v.Rev); ok {
			v.Rev = to
		} else {
			v.Rev = ""
		}
	}
	for i := range v.Use {
		v.Use[i], _ = f("list", v.Use[i])
	}
	return enc(v), nil
}

func (s *toy) Meaning(kind string, b json.RawMessage) (any, error) {
	v := parse(b)
	v.Rev = ""
	return v, nil
}

// Blend: a day is done when either says so, and a name goes before none.
func (s *toy) Blend(src, dst merge.Record) (merge.Record, merge.Record, error) {
	if src.Kind == "day" {
		a, b := parse(src.Body), parse(dst.Body)
		a.Done = a.Done || b.Done
		b.Done = a.Done
		if a.Name == "" {
			a.Name = b.Name
		} else if b.Name == "" {
			b.Name = a.Name
		}
		src.Body, dst.Body = enc(a), enc(b)
	}
	return src, dst, nil
}

func (s *toy) Alike(kind string, src, dst []merge.Record) []merge.Pair {
	var out []merge.Pair
	for _, a := range src {
		for _, b := range dst {
			x, y := parse(a.Body), parse(b.Body)
			if kind == "item" && x.Code != "" && x.Code == y.Code {
				out = append(out, merge.Pair{Source: a.Key, Destination: b.Key, Sure: x.Name == y.Name, Reason: "the same code"})
			}
		}
	}
	return out
}

func (s *toy) Parent(r merge.Record) (string, string) {
	if r.Kind == "entry" || r.Kind == "list_rev" {
		return "list", parse(r.Body).List
	}
	return "", ""
}

func (s *toy) Title(r merge.Record, _ func(string, string) (merge.Record, bool)) string {
	return r.Kind + " " + parse(r.Body).Name
}

func (s *toy) Copy(r merge.Record, key, suffix string) (merge.Record, error) {
	v := parse(r.Body)
	v.Name += suffix
	r.Key, r.Ref, r.Body = key, "", enc(v)
	return r, nil
}

func (s *toy) Put(tx *sql.Tx, r merge.Record) (string, error) { return r.Key, s.put(tx, &r) }

func (s *toy) put(q querier, r *merge.Record) error {
	v := parse(r.Body)
	if v.Name == "invalid" {
		return plugin.Refuse("the name is not usable")
	}
	if r.Kind == "list_rev" {
		// Numbered by the store, like a routine's revisions.
		rs, err := rows(q, "WHERE kind = 'list_rev' AND json_extract(body, '$.list') = ?", v.List)
		if err != nil {
			return err
		}
		r.Key = fmt.Sprintf("%s@%d", v.List, len(rs)+1)
		for _, x := range rs {
			if x.Key == r.Key {
				r.Key += "b"
			}
		}
	}
	_, err := q.Exec(`INSERT INTO r (kind, key, ref, updated, deleted, body, seq)
		VALUES (?, ?, ?, ?, ?, ?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM r))
		ON CONFLICT(kind, key) DO UPDATE SET ref = excluded.ref, updated = excluded.updated, deleted = excluded.deleted,
			body = excluded.body, seq = excluded.seq`,
		r.Kind, r.Key, r.Ref, r.Updated, r.Deleted, string(r.Body))
	return err
}

func (s *toy) Bury(tx *sql.Tx, kind, key string) error {
	if kind == "list_rev" || kind == "plan" || kind == "setting" {
		_, err := tx.Exec(`DELETE FROM r WHERE kind = ? AND key = ?`, kind, key)
		return err
	}
	_, err := tx.Exec(`UPDATE r SET deleted = 1, seq = (SELECT MAX(seq) + 1 FROM r) WHERE kind = ? AND key = ?`, kind, key)
	return err
}

func (s *toy) Finish(*sql.Tx, map[string]int) error { return nil }

// write is the owner's own edit.
func (s *toy) write(kind, key, ref, updated string, v body) string {
	s.t.Helper()
	r := merge.Record{Kind: kind, Key: key, Ref: ref, Updated: updated, Body: enc(v)}
	if err := s.put(s.db, &r); err != nil {
		s.t.Fatal(err)
	}
	return r.Key
}

func (s *toy) remove(kind, key string) {
	s.t.Helper()
	if _, err := s.db.Exec(`UPDATE r SET deleted = 1 WHERE kind = ? AND (key = ? OR (kind = 'entry' AND json_extract(body, '$.list') = ?))`, kind, key, key); err != nil {
		s.t.Fatal(err)
	}
	if kind == "list" {
		if _, err := s.db.Exec(`UPDATE r SET deleted = 1 WHERE kind = 'entry' AND json_extract(body, '$.list') = ?`, key); err != nil {
			s.t.Fatal(err)
		}
	}
}

func (s *toy) live() map[string]merge.Record {
	s.t.Helper()
	rs, err := rows(s.db, "WHERE deleted = 0")
	if err != nil {
		s.t.Fatal(err)
	}
	out := map[string]merge.Record{}
	for _, r := range rs {
		out[r.Kind+"/"+r.Key] = r
	}
	return out
}

func (s *toy) name(kind, key string) string {
	r, ok := s.live()[kind+"/"+key]
	if !ok {
		return ""
	}
	return parse(r.Body).Name
}

// stage carries src's export to dst, as the phone does.
func stage(t testing.TB, src, dst *toy, id string) *merge.Header {
	t.Helper()
	digest := ""
	for n := 1; ; n++ {
		p, err := src.merger().Export(dst.id, "", n, digest)
		if err != nil {
			t.Fatalf("export: %v", err)
		}
		digest = p.Header.Digest
		if _, err := dst.merger().Stage(id, p); err != nil {
			t.Fatalf("stage: %v", err)
		}
		if n == p.Pages {
			return &p.Header
		}
	}
}

func items(t testing.TB, dst *toy, id string, ch merge.Choices) *merge.Report {
	t.Helper()
	r, err := dst.merger().Plan(id, ch, "src", 0)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return r
}

// mergeWith merges src into dst, answering what is asked with pick.
func mergeWith(t testing.TB, src, dst *toy, id string, ch *merge.Choices, pick func(merge.Item) string) *merge.Report {
	t.Helper()
	h := stage(t, src, dst, id)
	r := items(t, dst, id, *ch)
	for again := true; again; r = items(t, dst, id, *ch) {
		again = false
		for _, it := range r.Items {
			if _, known := ch.Items[it.ID]; it.Ask || (it.Alike && !known) {
				if ch.Items == nil {
					ch.Items = map[string]string{}
				}
				ch.Items[it.ID], again = pick(it), true
			}
		}
	}
	got, err := dst.merger().Apply(id, *ch, "src", r.Token, h.Digest)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if fmt.Sprint(got.Counts) != fmt.Sprint(r.Counts) || got.Changes != r.Changes {
		t.Fatalf("the plan said %v, the merge did %v", r.Counts, got.Counts)
	}
	return got
}

func byDefault(it merge.Item) string { return it.Default }

func at(min int) string {
	return time.Date(2026, 12, 1, 8, min, 0, 0, time.UTC).Format(time.RFC3339)
}

// gunzip reads a page's data, which is opaque to everyone but the merge.
func gunzip(t testing.TB, data string) string {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		t.Fatal(err)
	}
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
