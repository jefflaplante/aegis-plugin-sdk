package merge

import (
	"database/sql"
)

// Cancel makes sure that a call which got no answer cannot take effect any
// more, and says how the merge stands. attempt is what the device sent
// with that merge_apply or merge_undo.
//
// A receipt read on its own proves nothing while the call may still be on
// its way or waiting for the store. Cancel takes the lock every writer
// takes, so it comes before or after the call: before, the call finds
// its attempt cancelled in its own transaction and is refused, however
// late it arrives; after, the receipt here says what it did. Either way the
// answer is final for that attempt.
//
// It returns nil when no merge of that id is in the log. An empty attempt
// cancels nothing.
func (m *Merger) Cancel(mergeID, attempt string, from int) (*Report, error) {
	if err := checkMergeID(mergeID); err != nil {
		return nil, err
	}
	if err := checkAttempt(attempt); err != nil {
		return nil, err
	}
	var out *Report
	err := m.Host.Locked(func(db *sql.DB) error {
		return m.tx(db, func(tx *sql.Tx) error {
			if attempt != "" {
				if _, err := tx.Exec(`INSERT OR IGNORE INTO merge_cancelled (attempt) VALUES (?)`, attempt); err != nil {
					return err
				}
			}
			r, items, err := receipt(tx, mergeID)
			if err != nil || r == nil {
				return err
			}
			r.Items, r.Next, err = pageItems(items, from)
			out = r
			return err
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func checkAttempt(s string) error {
	if s != "" && (len(s) < 8 || len(s) > 64) {
		return refuse("attempt names one try: 8 to 64 characters, new for each one")
	}
	return nil
}

// notCancelled is asked in the transaction that writes.
func notCancelled(tx *sql.Tx, attempt string) error {
	if attempt == "" {
		return nil
	}
	var n int
	if err := tx.QueryRow(`SELECT count(*) FROM merge_cancelled WHERE attempt = ?`, attempt).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return refuse("this try was cancelled: nothing was changed")
	}
	return nil
}
