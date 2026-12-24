package merge

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
)

// Undo reverses the newest merge into this store, as new changes, so every
// device that took the merge takes the undo too. It is refused when a
// record the merge wrote has been changed since, or something logged since
// uses one it added.
//
// What the merge had added is buried and marked (merge_void): a later
// merge treats it as not there, so it neither removes the source's
// original nor stops it from being added again.
func (m *Merger) Undo(mergeID string) (*Report, error) { return m.UndoAttempt(mergeID, "") }

// UndoAttempt is Undo with a name for this try, for Cancel.
func (m *Merger) UndoAttempt(mergeID, attempt string) (*Report, error) {
	if err := checkAttempt(attempt); err != nil {
		return nil, err
	}
	var out *Report
	err := m.Host.Locked(func(db *sql.DB) error {
		var state string
		err := m.tx(db, func(tx *sql.Tx) error {
			r, _, err := receipt(tx, mergeID)
			if err != nil {
				return err
			}
			if r == nil {
				return refuse("there is no merge %s here", mergeID)
			}
			out, state = r, r.State
			if state != Applied {
				return errRollback
			}
			var newest string
			if err := tx.QueryRow(`SELECT id FROM merge_log WHERE state = ? ORDER BY n DESC LIMIT 1`, Applied).Scan(&newest); err != nil {
				return err
			}
			if newest != mergeID {
				return refuse("another merge came after this one: undo that one first")
			}
			return errRollback
		})
		if err != nil {
			return err
		}
		switch state {
		case Undone:
			return nil // asked twice
		case Settled:
			return refuse("this merge wrote to the other store: undo it there")
		}
		backup, err := m.backup(db, "undo "+mergeID)
		if err != nil {
			return err
		}
		if err := m.tx(db, func(tx *sql.Tx) error {
			if err := notCancelled(tx, attempt); err != nil {
				return err
			}
			return m.reverse(tx, mergeID, out)
		}); err != nil {
			os.Remove(backup)
			return err
		}
		m.pruneBackups()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (m *Merger) reverse(tx *sql.Tx, mergeID string, out *Report) error {
	if err := m.Adapter.Ready(tx); err != nil {
		return err
	}
	var journal []*entry
	rows, err := tx.Query(`SELECT kind, key, before, after_hash, content FROM merge_journal WHERE merge_id = ? ORDER BY n DESC`, mergeID)
	if err != nil {
		return err
	}
	for rows.Next() {
		e := &entry{}
		var before sql.NullString
		if err = rows.Scan(&e.at.kind, &e.at.key, &before, &e.after, &e.content); err != nil {
			break
		}
		if before.Valid {
			if e.before, err = decodeRecord(before.String); err != nil {
				break
			}
		}
		journal = append(journal, e)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return err
	}
	touched, added, revived := map[id]bool{}, map[id]bool{}, map[id]bool{}
	for _, e := range journal {
		touched[e.at] = true
		added[e.at] = e.before == nil
		revived[e.at] = e.before != nil && e.before.Deleted
	}

	now, err := m.read(tx)
	if err != nil {
		return err
	}
	var changed []string
	name := func(at id) string {
		if r, ok := now.look(at.kind, at.key); ok && !r.Deleted {
			return m.Adapter.Title(r, now.look)
		}
		return at.String()
	}
	for _, e := range journal {
		h, err := m.current(tx, e.at)
		if err != nil {
			return err
		}
		if h != e.after {
			changed = append(changed, name(e.at))
		}
	}
	if len(changed) > 0 {
		return refuse("not undone, nothing was changed. Edited since the merge: %s", some(changed))
	}
	// What was not part of the merge and points at something it added, or
	// belongs to something it brought back. (A mere pointer at a record
	// brought back may be older than its removal, and is left as it was.)
	// The kept revisions of a record are its own, not a use of it.
	used := map[id]bool{}
	kinds, _ := m.kinds()
	for _, r := range now.recs {
		if touched[id{r.Kind, r.Key}] || r.Deleted || kinds[r.Kind].Content {
			continue
		}
		pk, p := m.Adapter.Parent(r.Record)
		uses := revived[id{pk, p}]
		if uses {
			used[id{pk, p}] = true
		}
		if _, err := m.Adapter.Map(r.Kind, r.Body, func(kind, key string) (string, bool) {
			if added[id{kind, key}] {
				used[id{kind, key}], uses = true, true
			}
			return key, true
		}); err != nil {
			return err
		}
		if uses {
			changed = append(changed, m.Adapter.Title(r.Record, now.look))
		}
	}
	keep := func(e *entry) bool { return e.content && used[e.at] }
	for _, e := range journal {
		if used[e.at] && !e.content {
			return refuse("not undone, nothing was changed. These use something the merge added: %s", some(changed))
		}
	}

	if err := m.takeBack(tx, mergeID); err != nil {
		return err
	}
	written := map[string]int{}
	var buried []id
	for _, e := range journal {
		switch {
		case keep(e):
			continue
		case e.before == nil:
			if err := m.Adapter.Bury(tx, e.at.kind, e.at.key); err != nil {
				return err
			}
			if !e.content {
				buried = append(buried, e.at)
			}
		default:
			if _, err := m.Adapter.Put(tx, *e.before); err != nil {
				return err
			}
		}
		written[e.at.kind]++
		if err := m.at("undid " + e.at.kind); err != nil {
			return err
		}
	}
	if len(written) > 0 {
		if err := m.Adapter.Finish(tx, written); err != nil {
			return err
		}
	}

	var text string
	if err := tx.QueryRow(`SELECT before FROM merge_log WHERE id = ?`, mergeID).Scan(&text); err != nil {
		return err
	}
	var p prior
	if err := json.Unmarshal([]byte(text), &p); err != nil {
		return err
	}
	for _, v := range p.Voids {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO merge_void (kind, key, hash) VALUES (?, ?, ?)`, v[0], v[1], v[2]); err != nil {
			return err
		}
	}
	for _, at := range buried {
		h, err := m.current(tx, at)
		if err != nil {
			return err
		}
		if h == "" {
			continue // nothing is left of it
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO merge_void (kind, key, hash) VALUES (?, ?, ?)`, at.kind, at.key, h); err != nil {
			return err
		}
	}
	mem := &memory{Base: map[id]string{}, Aliases: p.Aliases}
	if err := tx.QueryRow(`SELECT gen FROM merge_peer WHERE peer = ?`, out.Source).Scan(&mem.Gen); err != nil {
		return err
	}
	// A new number, so the peer's memory of the undone merge loses.
	mem.Gen++
	for _, b := range p.Base {
		mem.Base[id{b[0], b[1]}] = b[2]
	}
	if err := mem.save(tx, out.Source); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE merge_log SET state = ? WHERE id = ?`, Undone, mergeID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM merge_journal WHERE merge_id = ?`, mergeID); err != nil {
		return err
	}
	out.State = Undone
	return m.at("undone")
}

// some lists the first few names.
func some(names []string) string {
	const most = 5
	if len(names) <= most {
		return strings.Join(names, "; ")
	}
	return strings.Join(names[:most], "; ") + " and others"
}
