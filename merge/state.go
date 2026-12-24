package merge

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
)

// gone is the hash of every tombstone: what was removed does not matter.
const gone = "-"

// id names a record in one store.
type id struct{ kind, key string }

func (i id) String() string { return i.kind + "/" + i.key }

// rec is a record with what the comparison needs.
type rec struct {
	Record
	// raw is the hash under the store's own keys, canon under the keys
	// both stores agree on.
	raw, canon string
}

func hashJSON(kind string, v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	// Through a map, so the order of a struct's fields does not matter.
	var plain any
	if err := json.Unmarshal(b, &plain); err != nil {
		return "", err
	}
	if b, err = json.Marshal(plain); err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte(kind+"\n"), b...))
	return hex.EncodeToString(sum[:]), nil
}

func (m *Merger) hash(r Record, f MapID) (string, error) {
	if r.Deleted {
		return gone, nil
	}
	body := r.Body
	if f != nil {
		var err error
		if body, err = m.Adapter.Map(r.Kind, body, f); err != nil {
			return "", fmt.Errorf("%s %s: %w", r.Kind, r.Key, err)
		}
	}
	v, err := m.Adapter.Meaning(r.Kind, body)
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", r.Kind, r.Key, err)
	}
	return hashJSON(r.Kind, v)
}

func (m *Merger) kinds() (map[string]Kind, map[string]int) {
	by, order := map[string]Kind{}, map[string]int{}
	for i, k := range m.Adapter.Kinds() {
		by[k.Name], order[k.Name] = k, i
	}
	return by, order
}

// snapshot is one store's mergeable records, in the order of the kinds.
type snapshot struct {
	recs []*rec
	by   map[id]*rec
}

func (s *snapshot) look(kind, key string) (Record, bool) {
	if r := s.by[id{kind, key}]; r != nil {
		return r.Record, true
	}
	return Record{}, false
}

func (m *Merger) snapshotOf(records []Record) (*snapshot, error) {
	kinds, order := m.kinds()
	s := &snapshot{by: map[id]*rec{}}
	for _, r := range records {
		if _, ok := kinds[r.Kind]; !ok {
			return nil, fmt.Errorf("unknown kind of record %q", r.Kind)
		}
		at := id{r.Kind, r.Key}
		if s.by[at] != nil {
			return nil, fmt.Errorf("%s is there twice", at)
		}
		x := &rec{Record: r}
		var err error
		if x.raw, err = m.hash(r, nil); err != nil {
			return nil, err
		}
		s.recs, s.by[at] = append(s.recs, x), x
	}
	sort.Slice(s.recs, func(i, j int) bool {
		a, b := s.recs[i], s.recs[j]
		if a.Kind != b.Kind {
			return order[a.Kind] < order[b.Kind]
		}
		return a.Key < b.Key
	})
	return s, nil
}

// read takes the store's records, without those an undone merge left
// behind (merge_void) and what belongs to them.
func (m *Merger) read(tx *sql.Tx) (*snapshot, error) {
	records, err := m.Adapter.Records(tx)
	if err != nil {
		return nil, err
	}
	s, err := m.snapshotOf(records)
	if err != nil {
		return nil, err
	}
	voids, err := readVoids(tx)
	if err != nil {
		return nil, err
	}
	void := map[id]bool{}
	for at, hash := range voids {
		// One changed since is the owner's again.
		if r := s.by[at]; r != nil && r.raw == hash {
			void[at] = true
		}
	}
	if len(void) == 0 {
		return s, nil
	}
	kept := s.recs[:0]
	for _, r := range s.recs {
		pk, p := m.Adapter.Parent(r.Record)
		if void[id{r.Kind, r.Key}] || (p != "" && void[id{pk, p}]) {
			delete(s.by, id{r.Kind, r.Key})
			continue
		}
		kept = append(kept, r)
	}
	s.recs = kept
	return s, nil
}

// digest is over everything mergeable, under the store's own keys: it says
// whether the store changed.
func (s *snapshot) digest() string {
	lines := make([]string, len(s.recs))
	for i, r := range s.recs {
		lines[i] = r.Kind + "\x00" + r.Key + "\x00" + r.raw
	}
	return digestLines(lines)
}

func digestLines(lines []string) string {
	sort.Strings(lines)
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l + "\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func readVoids(tx *sql.Tx) (map[id]string, error) {
	out := map[id]string{}
	err := each(tx, `SELECT kind, key, hash FROM merge_void`, func(v []string) {
		out[id{v[0], v[1]}] = v[2]
	}, 3)
	return out, err
}

// each reads rows of n text columns.
func each(tx *sql.Tx, query string, fn func(v []string), n int, args ...any) error {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		v := make([]string, n)
		into := make([]any, n)
		for i := range v {
			into[i] = &v[i]
		}
		if err := rows.Scan(into...); err != nil {
			return err
		}
		fn(v)
	}
	return rows.Err()
}

// alias says that a peer's record is one of this store's under another
// key. Canon is the key both hash it under.
type alias struct {
	Kind  string `json:"kind"`
	Peer  string `json:"peer"`
	Local string `json:"local"`
	Canon string `json:"canon"`
}

// memory is what a store remembers of its merges with one peer.
type memory struct {
	Gen     int64
	Base    map[id]string // by this store's keys
	Aliases []alias
}

func remember(tx *sql.Tx, peer string) (*memory, error) {
	mem := &memory{Base: map[id]string{}}
	err := tx.QueryRow(`SELECT gen FROM merge_peer WHERE peer = ?`, peer).Scan(&mem.Gen)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err := each(tx, `SELECT kind, key, hash FROM merge_base WHERE peer = ?`, func(v []string) {
		mem.Base[id{v[0], v[1]}] = v[2]
	}, 3, peer); err != nil {
		return nil, err
	}
	err = each(tx, `SELECT kind, peer_id, local_id, canon FROM merge_alias WHERE peer = ? ORDER BY kind, peer_id`, func(v []string) {
		mem.Aliases = append(mem.Aliases, alias{v[0], v[1], v[2], v[3]})
	}, 4, peer)
	return mem, err
}

func (mem *memory) save(tx *sql.Tx, peer string) error {
	for _, q := range []string{`DELETE FROM merge_base WHERE peer = ?`, `DELETE FROM merge_alias WHERE peer = ?`} {
		if _, err := tx.Exec(q, peer); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO merge_peer (peer, gen) VALUES (?, ?)
		ON CONFLICT(peer) DO UPDATE SET gen = excluded.gen`, peer, mem.Gen); err != nil {
		return err
	}
	base, err := tx.Prepare(`INSERT INTO merge_base (peer, kind, key, hash) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer base.Close()
	for at, h := range mem.Base {
		if _, err := base.Exec(peer, at.kind, at.key, h); err != nil {
			return err
		}
	}
	for _, a := range mem.Aliases {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO merge_alias (peer, kind, peer_id, local_id, canon) VALUES (?, ?, ?, ?, ?)`,
			peer, a.Kind, a.Peer, a.Local, a.Canon); err != nil {
			return err
		}
	}
	return nil
}

func refuse(format string, args ...any) error { return plugin.Refuse(format, args...) }
