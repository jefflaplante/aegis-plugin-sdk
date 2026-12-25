package merge

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// Some stores hold rows a device read off a source of its own and can read
// again: hourly heart rates from Apple Health. There are a hundred
// thousand of them, nobody edits them, and a row that is missing says
// nothing (old ones are pruned). Comparing each with a base, as records
// are, takes hundreds of megabytes on a phone. So they are added: the
// stores compare digests of chunks (a type and a month), the source sends
// the chunks that differ, and the destination adds the rows it lacks. A
// store that is told of a removal keeps a tombstone, as a row like the
// others, and adding that one removes the row it names. What changed is
// journaled, for undo.

// Chunk is a part of such rows. Two stores with the same rows have the
// same chunks with the same digests.
type Chunk struct {
	Name string `json:"name"`
	// Group is what the owner knows the rows as ("sleep"), and what a
	// store may be closed to (Gated). It is empty for rows of which the
	// store cannot say.
	Group  string `json:"group"`
	Digest string `json:"digest"`
	// N is how many rows are reported as left out of a closed store: 0
	// for tombstones.
	N int `json:"n"`
}

// Bulk is an Adapter with such rows. A chunk is read whole, so it has at
// most a few thousand of them.
type Bulk interface {
	// Chunks lists what the store holds, in the order it is to be added.
	Chunks(tx *sql.Tx) ([]Chunk, error)
	Rows(tx *sql.Tx, chunk string) ([]json.RawMessage, error)
	// Adder starts adding a source's rows. closed lists the groups nothing
	// is to be added to or removed from: Closed's and Merger.Shut's.
	Adder(tx *sql.Tx, closed []string) (Adder, error)
	// TakeBack reverses a merge's adding. next returns what Add and Done
	// gave as Undo, the last first, and nil at the end.
	TakeBack(tx *sql.Tx, next func() ([]json.RawMessage, error)) error
}

// Adder adds the chunks of one source.
type Adder interface {
	// Add validates rows and adds the ones missing here. It trusts nothing
	// the chunk says of itself.
	Add(c Chunk, rows []json.RawMessage) (Added, error)
	// Done runs once after the last chunk, for what is derived.
	Done() (undo []json.RawMessage, err error)
}

// Added is what became of a chunk's rows.
type Added struct {
	// Replaced rows were more complete at the source; Kept ones differ,
	// and the destination's stay.
	Added, Replaced, Kept int
	// Removed counts, by group, the rows that tombstones took away.
	Removed map[string]int
	// Undo is what TakeBack needs to reverse it.
	Undo []json.RawMessage
}

// Gated is an Adapter whose store may be closed to a group of records
// (Kind.Group) or rows (Chunk.Group): the owner switched its collection
// off. The other store never sends what this one is closed to.
type Gated interface {
	Closed(tx *sql.Tx) ([]string, error)
}

// Grouper is an Adapter in which records of one kind belong to different
// groups: a weight read from Apple Health, and one typed in. What it
// returns goes before Kind.Group; "" is for a record that is always taken.
type Grouper interface {
	Group(r Record) string
}

// RowCount is what a merge does with the rows of one group.
type RowCount struct {
	Added    int `json:"added"`
	Replaced int `json:"replaced,omitempty"`
	Kept     int `json:"kept,omitempty"`
	// Removed rows were deleted at the source.
	Removed int `json:"removed,omitempty"`
	// Omitted counts the source's records and rows of a group this store
	// is closed to. They were not sent.
	Omitted int `json:"omitted,omitempty"`
}

// State is what a source needs to know of the destination before it
// exports.
type State struct {
	Store string `json:"store_id"`
	// State goes to the source's Export as it is.
	State string `json:"state"`
}

// held is the content of State.State.
type held struct {
	Closed []string          `json:"closed,omitempty"`
	Chunks map[string]string `json:"chunks,omitempty"`
}

func (h *held) closedTo(group string) bool {
	if h == nil || group == "" {
		return false
	}
	for _, g := range h.Closed {
		if g == group {
			return true
		}
	}
	return false
}

// needsState says whether an export must know the destination's state.
func (m *Merger) needsState() bool {
	_, bulk := m.Adapter.(Bulk)
	_, gated := m.Adapter.(Gated)
	return bulk || gated
}

// group is what a record belongs to, "" for none.
func (m *Merger) group(kinds map[string]Kind, r Record) string {
	if g, ok := m.Adapter.(Grouper); ok {
		return g.Group(r)
	}
	return kinds[r.Kind].Group
}

// State reads this store's, to export another one for it.
func (m *Merger) State() (*State, error) {
	out := &State{}
	err := m.Host.Locked(func(db *sql.DB) error {
		return m.tx(db, func(tx *sql.Tx) error {
			var err error
			if out.Store, err = m.Adapter.StoreID(tx); err != nil {
				return err
			}
			var h held
			if h.Closed, err = m.closed(tx); err != nil {
				return err
			}
			if !m.needsState() && len(h.Closed) == 0 {
				return errRollback
			}
			if b, ok := m.Adapter.(Bulk); ok {
				chunks, err := b.Chunks(tx)
				if err != nil {
					return err
				}
				h.Chunks = map[string]string{}
				for _, c := range chunks {
					h.Chunks[c.Name] = c.Digest
				}
			}
			raw, err := json.Marshal(h)
			if err != nil {
				return err
			}
			if out.State, err = pack(raw); err != nil {
				return err
			}
			return errRollback
		})
	})
	return out, err
}

// closed lists what nothing is taken of: what the store is closed to, and
// what the device says (Shut).
func (m *Merger) closed(tx *sql.Tx) ([]string, error) {
	all := append([]string{}, m.Shut...)
	if g, ok := m.Adapter.(Gated); ok {
		own, err := g.Closed(tx)
		if err != nil {
			return nil, err
		}
		all = append(all, own...)
	}
	sort.Strings(all)
	out := all[:0]
	for i, g := range all {
		if i == 0 || g != all[i-1] {
			out = append(out, g)
		}
	}
	return out, nil
}

func (m *Merger) readState(state string) (*held, error) {
	if state == "" && !m.needsState() {
		return &held{}, nil
	}
	if state == "" {
		return nil, refuse("give the state of the store this goes to (its merge_state): it says what that store takes")
	}
	raw, err := unzip(state)
	if err != nil {
		return nil, refuse("the state cannot be read: %v", err)
	}
	h := &held{}
	if err := json.Unmarshal(raw, h); err != nil {
		return nil, refuse("the state cannot be read: %v", err)
	}
	return h, nil
}

// shut leaves out of a snapshot what the peer is closed to, and counts it.
func (m *Merger) shut(s *snapshot, h *held, omitted map[string]int) {
	kinds, _ := m.kinds()
	kept := s.recs[:0]
	for _, r := range s.recs {
		if g := m.group(kinds, r.Record); h.closedTo(g) {
			delete(s.by, id{r.Kind, r.Key})
			if !r.Deleted {
				omitted[g]++
			}
			continue
		}
		kept = append(kept, r)
	}
	s.recs = kept
}

// addRows adds the staged chunks, a page at a time. With keep it writes
// the journal.
func (m *Merger) addRows(tx *sql.Tx, mergeID string, closed *held, r *Report, keep bool) error {
	b, ok := m.Adapter.(Bulk)
	if !ok {
		return nil
	}
	adder, err := b.Adder(tx, closed.Closed)
	if err != nil {
		return err
	}
	n := 0
	journal := func(undo []json.RawMessage) error {
		if !keep || len(undo) == 0 {
			return nil
		}
		raw, err := json.Marshal(undo)
		if err != nil {
			return err
		}
		text, err := pack(raw)
		if err != nil {
			return err
		}
		n++
		_, err = tx.Exec(`INSERT INTO merge_rows (merge_id, n, undo) VALUES (?, ?, ?)`, mergeID, n, text)
		return err
	}
	count := func(group string) *RowCount {
		if r.Rows == nil {
			r.Rows = map[string]*RowCount{}
		}
		if r.Rows[group] == nil {
			r.Rows[group] = &RowCount{}
		}
		return r.Rows[group]
	}
	some := false
	err = eachPage(tx, mergeID, func(ws []wire) error {
		for _, w := range ws {
			if w.Chunk == nil {
				continue
			}
			some = true
			if closed.closedTo(w.Chunk.Group) {
				return refuse("%s was switched off here after the copy was made: start the merge again", w.Chunk.Group)
			}
			got, err := adder.Add(*w.Chunk, w.Rows)
			if err != nil {
				return fmt.Errorf("%s: %w", w.Chunk.Name, err)
			}
			if got.Added+got.Replaced+got.Kept > 0 {
				c := count(w.Chunk.Group)
				c.Added, c.Replaced, c.Kept = c.Added+got.Added, c.Replaced+got.Replaced, c.Kept+got.Kept
				r.Changes += got.Added + got.Replaced
			}
			for g, n := range got.Removed {
				count(g).Removed += n
				r.Changes += n
			}
			if err := journal(got.Undo); err != nil {
				return err
			}
			if err := m.at("added rows"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || !some {
		return err
	}
	undo, err := adder.Done()
	if err != nil {
		return err
	}
	return journal(undo)
}

// takeBack reverses addRows.
func (m *Merger) takeBack(tx *sql.Tx, mergeID string) error {
	b, ok := m.Adapter.(Bulk)
	if !ok {
		return nil
	}
	var last int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(n), 0) FROM merge_rows WHERE merge_id = ?`, mergeID).Scan(&last); err != nil || last == 0 {
		return err
	}
	if err := b.TakeBack(tx, func() ([]json.RawMessage, error) {
		if last == 0 {
			return nil, nil
		}
		var text string
		if err := tx.QueryRow(`SELECT undo FROM merge_rows WHERE merge_id = ? AND n = ?`, mergeID, last).Scan(&text); err != nil {
			return nil, err
		}
		last--
		raw, err := unzip(text)
		if err != nil {
			return nil, err
		}
		var out []json.RawMessage
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, err
		}
		if len(out) == 0 {
			return nil, errors.New("an empty entry in the journal of rows")
		}
		return out, m.at("took rows back")
	}); err != nil {
		return err
	}
	_, err := tx.Exec(`DELETE FROM merge_rows WHERE merge_id = ?`, mergeID)
	return err
}
