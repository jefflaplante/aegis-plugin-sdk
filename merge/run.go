package merge

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
)

// Item is one record a merge changes, or that the owner should see.
type Item struct {
	// ID names it in Choices.Items.
	ID      string  `json:"id"`
	Kind    string  `json:"kind"`
	Key     string  `json:"key"`
	Title   string  `json:"title"`
	Outcome Outcome `json:"outcome"`
	Reason  string  `json:"reason,omitempty"`
	// Conflict marks one both sides changed; Ask one the owner has not
	// answered yet, with the default answer. Both versions come with it.
	Conflict bool   `json:"conflict,omitempty"`
	Ask      bool   `json:"ask,omitempty"`
	Default  string `json:"default,omitempty"`
	CanBoth  bool   `json:"can_keep_both,omitempty"`
	// Alike marks a record of the source that looks the same as one of the
	// destination under another key. Both are kept unless the owner names
	// the store whose version is to stand for the two; Chosen is what
	// this merge goes by.
	Alike       bool            `json:"alike,omitempty"`
	Chosen      string          `json:"chosen,omitempty"`
	Source      json.RawMessage `json:"source,omitempty"`
	Destination json.RawMessage `json:"destination,omitempty"`
}

// Report is what a merge does. As a receipt it is what one did.
type Report struct {
	Merge       string `json:"merge"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	// Counts are the records by kind and outcome.
	Counts map[string]map[Outcome]int `json:"counts"`
	// Conflicts counts those both sides changed, Unanswered the ones among
	// them that wait for the owner.
	Conflicts  int `json:"conflicts"`
	Unanswered int `json:"unanswered"`
	// Alike counts the pairs that look the same.
	Alike int `json:"alike,omitempty"`
	// Changes counts the records the merge writes in the destination.
	Changes int `json:"changes"`
	// Left counts, by kind, the live records of the source that the
	// destination has in another version, or not at all, after this merge:
	// what only the source still holds. Rows counts its own.
	Left map[string]int `json:"left,omitempty"`
	// Rows counts, by group, the rows a device can read again (Bulk), and
	// what was left at the source because this store is closed to it.
	Rows map[string]*RowCount `json:"rows,omitempty"`
	// SourceState and DestinationState are equal when both stores held the
	// same before this merge, the plan and the settings aside.
	SourceState      string `json:"source_state"`
	DestinationState string `json:"destination_state"`
	SourceDigest     string `json:"source_digest"`
	// Token is what Apply needs, on a plan.
	Token string `json:"plan_token,omitempty"`

	// On a receipt.
	State     string `json:"state,omitempty"`
	Direction string `json:"direction,omitempty"`
	At        string `json:"at,omitempty"`
	Backup    string `json:"backup,omitempty"`
	// Choices are the owner's answers. An answer to a device leaves long
	// ones out (Brief).
	Choices *Choices `json:"choices,omitempty"`

	Items []Item `json:"items,omitempty"`
	// Next is where the following page of items starts, 0 at the end.
	Next int `json:"next,omitempty"`
}

// briefAnswers is how many answers a receipt repeats to a device.
const briefAnswers = 200

// Brief is a receipt as it is sent: without a long list of answers, which
// the device had given itself, so that many receipts fit one answer. The
// log keeps them.
func (r *Report) Brief() *Report {
	if r == nil || r.Choices == nil || len(r.Choices.Items) <= briefAnswers {
		return r
	}
	c := *r
	c.Choices = nil
	return &c
}

// The states of a merge in the log.
const (
	Applied = "applied"
	Undone  = "undone"
	Settled = "settled" // on the source: it was merged into the peer
)

// itemsPage bounds one page of items, so an answer stays under 1 MiB.
const itemsPage = 512 << 10

func pageItems(all []Item, from int) ([]Item, int, error) {
	if from < 0 || from > len(all) {
		return nil, 0, refuse("there are %d items", len(all))
	}
	size := 0
	for i := from; i < len(all); i++ {
		b, err := json.Marshal(all[i])
		if err != nil {
			return nil, 0, err
		}
		if size += len(b); size > itemsPage && i > from {
			return all[from:i], i, nil
		}
	}
	return all[from:], 0, nil
}

// entry is one line of the undo journal.
type entry struct {
	at      id
	before  *Record
	after   string
	content bool
}

// work is one merge, run inside a transaction.
type work struct {
	report  *Report
	items   []Item
	journal []*entry
	start   prior  // what undo puts back besides the records
	digest  string // the destination's, before
	pages   string // a sum over the staged pages
	closed  []string
}

// run does the whole merge inside tx: Plan rolls it back, Apply commits.
func (m *Merger) run(tx *sql.Tx, mergeID string, ch Choices, label string, apply bool) (*work, error) {
	if err := m.Adapter.Ready(tx); err != nil {
		return nil, err
	}
	dstID, err := m.Adapter.StoreID(tx)
	if err != nil {
		return nil, err
	}
	h, ws, pages, err := m.staged(tx, mergeID)
	if err != nil {
		return nil, err
	}
	if err := m.fits(h, dstID); err != nil {
		return nil, err
	}
	var records []Record
	for _, w := range ws {
		if !w.Absent {
			records = append(records, w.Record)
		}
	}
	src, err := m.snapshotOf(records)
	if err != nil {
		return nil, refuse("the source cannot be read: %v", err)
	}
	if src.digest() != h.Digest {
		return nil, refuse("the copy of the source is not whole, or was made by another version of %s: start again", m.Plugin)
	}
	dst, err := m.read(tx)
	if err != nil {
		return nil, err
	}
	closed, err := m.closed(tx)
	if err != nil {
		return nil, err
	}
	shut := &held{Closed: closed}
	kinds, _ := m.kinds()
	for _, r := range records {
		if g := m.group(kinds, r); shut.closedTo(g) {
			return nil, refuse("%s was switched off here after the copy was made: start the merge again", g)
		}
	}
	w := &work{digest: dst.digest(), pages: pages, closed: closed}
	m.shut(dst, shut, map[string]int{})
	own, err := remember(tx, h.Store)
	if err != nil {
		return nil, err
	}
	voids, err := readVoids(tx)
	if err != nil {
		return nil, err
	}
	// Refs of every row, those an undone merge left included: a Ref is
	// unique in the table, so a record that has it is written over that row.
	physical, err := m.Adapter.Records(tx)
	if err != nil {
		return nil, err
	}
	refs := map[id]string{}
	for _, r := range physical {
		if r.Ref != "" {
			refs[id{r.Kind, r.Ref}] = r.Key
		}
	}
	c, err := m.compare(src, dst, ws, h, own, ch, refs, dstID)
	if err != nil {
		return nil, err
	}
	if err := m.at("compared"); err != nil {
		return nil, err
	}

	// The memory this merge starts from, which may have come with the
	// source: with this store's own older one, the same merge made again
	// after an undo would come out differently.
	w.start = prior{Base: rowsOf(c.mem.Base), Voids: rowsOf(voids)}
	// Only what was known before: a pair the owner called the same is a
	// question again once the merge is undone.
	w.start.Aliases = c.known

	w.report = &Report{Merge: mergeID, Source: h.Store, Destination: dstID, Counts: map[string]map[Outcome]int{},
		SourceDigest: h.Digest}
	w.report.SourceState, w.report.DestinationState = c.states()
	w.list(c)
	if err := m.write(tx, c, w, label); err != nil {
		return nil, err
	}
	for g, n := range h.Omitted {
		if w.report.Rows == nil {
			w.report.Rows = map[string]*RowCount{}
		}
		w.report.Rows[g] = &RowCount{Omitted: n}
	}
	if err := m.addRows(tx, mergeID, shut, w.report, apply); err != nil {
		return nil, err
	}

	// What both hold now is the source's version (see the package comment).
	mem := c.mem
	mem.Gen++
	for _, d := range c.all {
		if d.s != nil && !d.kind.Content && d.kind.Rule != Plan && d.kind.Rule != Setting {
			mem.Base[id{d.kind.Name, d.key}] = d.s.canon
		}
	}
	for _, a := range c.aliases {
		mem.Aliases = append(mem.Aliases, a)
	}
	if err := mem.save(tx, h.Store); err != nil {
		return nil, err
	}
	return w, m.at("remembered")
}

// leaves is whether the source's version of a record stays with the source
// alone.
func (d *decision) leaves() bool {
	if !live(d.s) || (d.out != Keep && d.out != Skip) {
		return false
	}
	// Blended: what the source had is in the version kept.
	return d.asS == nil || d.asD == nil || d.asS.canon != d.asD.canon
}

// list fills the report from the decisions.
func (w *work) list(c *comparison) {
	r := w.report
	for _, d := range c.all {
		if d.out == Same && !live(d.s) && !live(d.d) {
			continue // removed on both sides, or never here
		}
		if r.Counts[d.kind.Name] == nil {
			r.Counts[d.kind.Name] = map[Outcome]int{}
		}
		r.Counts[d.kind.Name][d.out]++
		if d.leaves() {
			if r.Left == nil {
				r.Left = map[string]int{}
			}
			r.Left[d.kind.Name]++
		}
		if d.conflict {
			r.Conflicts++
		}
		if d.ask {
			r.Unanswered++
		}
		if d.like != nil {
			r.Alike++
		}
		switch d.out {
		case Add, Update, Delete, Both:
			r.Changes++
		case Skip:
		default:
			if !d.conflict && d.like == nil {
				continue
			}
		}
		it := Item{ID: d.id(), Kind: d.kind.Name, Key: d.key, Outcome: d.out, Reason: d.reason,
			Conflict: d.conflict, Ask: d.ask, Default: d.dflt}
		if live(d.d) {
			it.Title = c.m.Adapter.Title(d.d.Record, c.dst.look)
		} else if d.s != nil {
			it.Title = c.m.Adapter.Title(d.s.Record, c.src.look)
		}
		if d.conflict {
			it.CanBoth = d.kind.KeepBoth && live(d.s) && live(d.d)
			if live(d.s) {
				it.Source = d.s.Body
			}
			if live(d.d) {
				it.Destination = d.d.Body
			}
		}
		if d.like != nil {
			it.Alike, it.Chosen, it.Default, it.CanBoth = true, d.like.keep, BothSides, true
			it.Reason = d.like.reason
			it.Source, it.Destination = d.s.Body, d.like.other.Body
		}
		w.items = append(w.items, it)
	}
	rank := func(it Item) int {
		switch {
		case it.Ask:
			return 0
		case it.Conflict:
			return 1
		case it.Alike:
			return 2
		}
		return 3
	}
	sort.SliceStable(w.items, func(i, j int) bool { return rank(w.items[i]) < rank(w.items[j]) })
}

// write carries the decisions out.
func (m *Merger) write(tx *sql.Tx, c *comparison, w *work, label string) error {
	written := map[string]int{}
	seen := map[id]bool{}
	toLocal := func(kind, key string) (string, bool) {
		v, ok := c.toLocal[id{kind, key}]
		if !ok {
			return key, false
		}
		return v, true
	}
	put := func(r Record, content bool) (string, error) {
		var before *Record
		if !content {
			old, found, err := m.Adapter.Get(tx, r.Kind, r.Key)
			if err != nil {
				return "", err
			}
			if found {
				before = &old
			}
		}
		key, err := m.Adapter.Put(tx, r)
		if err != nil {
			return "", err
		}
		if at := (id{r.Kind, key}); !seen[at] {
			seen[at] = true
			w.journal = append(w.journal, &entry{at: at, before: before, content: content})
		}
		written[r.Kind]++
		return key, m.at("wrote " + r.Kind)
	}
	named := func(d *decision, err error) error {
		var ref *plugin.Refusal
		if errors.As(err, &ref) {
			return refuse("%s (%s): %s", m.Adapter.Title(d.s.Record, c.src.look), d.id(), ref.Reason)
		}
		return err
	}
	for _, d := range c.all {
		switch d.out {
		case Add, Update, Both:
			r := d.s.Record
			var err error
			if d.write != nil {
				r = d.write.Record
			} else if r.Body, err = m.Adapter.Map(r.Kind, r.Body, toLocal); err != nil {
				return named(d, err)
			}
			if !d.kind.Content {
				r.Key = d.key
			}
			if d.out == Both {
				if r, err = m.Adapter.Copy(r, copyKey(d), " (from "+label+")"); err != nil {
					return named(d, err)
				}
			}
			key, err := put(r, d.kind.Content)
			if err != nil {
				return named(d, err)
			}
			if d.kind.Content {
				c.toLocal[id{d.kind.Name, d.s.Key}] = key
				d.key = key
			}
		case Delete:
			r := d.d.Record
			r.Deleted = true
			if _, err := put(r, false); err != nil {
				return err
			}
		}
	}
	if len(written) > 0 {
		if err := m.Adapter.Finish(tx, written); err != nil {
			return err
		}
	}
	for _, e := range w.journal {
		var err error
		if e.after, err = m.current(tx, e.at); err != nil {
			return err
		}
		// A record an undo left behind is the owner's again.
		if _, err := tx.Exec(`DELETE FROM merge_void WHERE kind = ? AND key = ?`, e.at.kind, e.at.key); err != nil {
			return err
		}
	}
	return m.at("written")
}

// current is the hash of a record as it is now, "" when it is not there.
func (m *Merger) current(tx *sql.Tx, at id) (string, error) {
	r, found, err := m.Adapter.Get(tx, at.kind, at.key)
	if err != nil || !found {
		return "", err
	}
	return m.hash(r, nil)
}

func (m *Merger) token(w *work, mergeID string, ch Choices, label string) (string, error) {
	b, err := json.Marshal(ch) // maps are written in the order of their keys
	if err != nil {
		return "", err
	}
	return sum(strings.Join([]string{mergeID, w.digest, w.report.SourceDigest, w.pages, string(b), label, strings.Join(w.closed, ","),
		fmt.Sprint(m.Adapter.Schema()), fmt.Sprint(Format), m.Version}, "\n")), nil
}

func cleanLabel(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "the other copy", nil
	}
	if len(s) > 40 || strings.ContainsAny(s, "\r\n\t") {
		return "", refuse("source_name is at most 40 characters on one line")
	}
	return s, nil
}

// Plan runs the merge and rolls it back. label names the source in the
// name of a record kept in both versions ("iPhone"). from is where the
// page of items starts.
func (m *Merger) Plan(mergeID string, ch Choices, label string, from int) (*Report, error) {
	label, err := cleanLabel(label)
	if err != nil {
		return nil, err
	}
	var out *Report
	err = m.Host.Locked(func(db *sql.DB) error {
		var w *work
		if err := m.tx(db, func(tx *sql.Tx) error {
			var err error
			if w, err = m.run(tx, mergeID, ch, label, false); err != nil {
				return err
			}
			if w.report.Token, err = m.token(w, mergeID, ch, label); err != nil {
				return err
			}
			return errRollback
		}); err != nil {
			return err
		}
		head := *w.report
		out = w.report
		var err error
		if out.Items, out.Next, err = pageItems(w.items, from); err != nil || out.Next == 0 {
			return err
		}
		return m.keepItems(db, mergeID, &head, w.items, out.Next)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// keepItems keeps the pages of a plan's items from start on, so that
// reading them does not run the merge again for each. They are for looking
// at: Apply runs the merge itself and goes by nothing kept here.
func (m *Merger) keepItems(db *sql.DB, mergeID string, head *Report, items []Item, start int) error {
	report, err := json.Marshal(head)
	if err != nil {
		return err
	}
	return m.tx(db, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM merge_items`); err != nil {
			return err
		}
		for at := start; at > 0; {
			page, next, err := pageItems(items, at)
			if err != nil {
				return err
			}
			b, err := json.Marshal(page)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO merge_items (token, start, next, report, items, merge_id, at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				head.Token, at, next, string(report), string(b), mergeID, m.now().Unix()); err != nil {
				return err
			}
			at = next
		}
		return nil
	})
}

// PlanPage reads a further page of the plan with this token: as it was
// made, whatever changed since (Apply is what refuses then). nil when it is
// not kept any more: another plan was made after it.
func (m *Merger) PlanPage(mergeID, token string, from int) (*Report, error) {
	var out *Report
	err := m.Host.Locked(func(db *sql.DB) error {
		return m.tx(db, func(tx *sql.Tx) error {
			var report, items string
			var next int
			err := tx.QueryRow(`SELECT report, items, next FROM merge_items WHERE token = ? AND start = ? AND merge_id = ?`,
				token, from, mergeID).Scan(&report, &items, &next)
			if errors.Is(err, sql.ErrNoRows) {
				return errRollback
			}
			if err != nil {
				return err
			}
			r := &Report{}
			if err := json.Unmarshal([]byte(report), r); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(items), &r.Items); err != nil {
				return err
			}
			r.Next, out = next, r
			return errRollback
		})
	})
	return out, err
}

// Apply carries out a planned merge. sourceDigest is the source's digest,
// read again just before: this store cannot see the source itself. The
// same merge again answers with its receipt and changes nothing.
func (m *Merger) Apply(mergeID string, ch Choices, label, token, sourceDigest string) (*Report, error) {
	return m.ApplyAttempt(mergeID, "", ch, label, token, sourceDigest)
}

// ApplyAttempt is Apply with a name for this try, for Cancel.
func (m *Merger) ApplyAttempt(mergeID, attempt string, ch Choices, label, token, sourceDigest string) (*Report, error) {
	if err := checkAttempt(attempt); err != nil {
		return nil, err
	}
	label, err := cleanLabel(label)
	if err != nil {
		return nil, err
	}
	var out *Report
	err = m.Host.Locked(func(db *sql.DB) error {
		done := false
		if err := m.tx(db, func(tx *sql.Tx) error {
			r, _, err := receipt(tx, mergeID)
			if err != nil || r == nil {
				return err
			}
			out, done = r, true
			return errRollback
		}); err != nil || done {
			return err
		}
		backup, err := m.backup(db, mergeID)
		if err != nil {
			return err
		}
		err = m.tx(db, func(tx *sql.Tx) error {
			if err := notCancelled(tx, attempt); err != nil {
				return err
			}
			w, err := m.run(tx, mergeID, ch, label, true)
			if err != nil {
				return err
			}
			if sourceDigest != w.report.SourceDigest {
				return refuse("the source has changed since it was copied: start the merge again")
			}
			want, err := m.token(w, mergeID, ch, label)
			if err != nil {
				return err
			}
			if token != want {
				return refuse("something changed since the plan (this store, the source or the choices): look at a new plan first")
			}
			if w.report.Unanswered > 0 {
				return refuse("%d conflicts have no answer yet", w.report.Unanswered)
			}
			out = w.report
			out.State, out.Direction, out.At = Applied, "in", m.now().UTC().Format(time.RFC3339)
			out.Backup, out.Choices = filepath.Base(backup), &ch
			if err := w.log(tx, mergeID); err != nil {
				return err
			}
			for _, table := range []string{"merge_stage", "merge_items"} {
				if _, err := tx.Exec(`DELETE FROM `+table+` WHERE merge_id = ?`, mergeID); err != nil {
					return err
				}
			}
			return m.at("logged")
		})
		if err != nil {
			os.Remove(backup)
			return err
		}
		m.pruneBackups()
		return m.at("committed")
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// prior is what undo puts back besides the records.
type prior struct {
	Base    [][3]string `json:"base,omitempty"`
	Aliases []alias     `json:"aliases,omitempty"`
	Voids   [][3]string `json:"voids,omitempty"`
}

func rowsOf(m map[id]string) [][3]string {
	out := make([][3]string, 0, len(m))
	for at, v := range m {
		out = append(out, [3]string{at.kind, at.key, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0]+"\x00"+out[i][1] < out[j][0]+"\x00"+out[j][1] })
	return out
}

func (w *work) log(tx *sql.Tx, mergeID string) error {
	r, err := json.Marshal(w.report)
	if err != nil {
		return err
	}
	items, err := json.Marshal(w.items)
	if err != nil {
		return err
	}
	before, err := json.Marshal(w.start)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO merge_log (id, peer, direction, at, state, receipt, items, before)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, mergeID, w.report.Source, w.report.Direction, w.report.At, w.report.State,
		string(r), string(items), string(before)); err != nil {
		return err
	}
	for i, e := range w.journal {
		var before any
		if e.before != nil {
			b, err := json.Marshal(e.before)
			if err != nil {
				return err
			}
			before = string(b)
		}
		content := 0
		if e.content {
			content = 1
		}
		if _, err := tx.Exec(`INSERT INTO merge_journal (merge_id, n, kind, key, before, after_hash, content)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, mergeID, i, e.at.kind, e.at.key, before, e.after, content); err != nil {
			return err
		}
	}
	return nil
}

// backupsKept is how many copies from before a merge are kept.
const backupsKept = 5

const backupPrefix = "before-merge-"

func (m *Merger) backup(db *sql.DB, mergeID string) (string, error) {
	dir := m.Host.BackupDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("the backup directory: %w", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%s%s-%s.db", backupPrefix, m.now().UTC().Format("20060102T150405.000000000"), sum(mergeID)[:8]))
	if _, err := db.Exec(`VACUUM INTO ?`, path); err != nil {
		os.Remove(path)
		return "", fmt.Errorf("the backup before the merge: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		os.Remove(path)
		return "", err
	}
	if err := m.at("backed up"); err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

func (m *Merger) pruneBackups() {
	found, _ := filepath.Glob(filepath.Join(m.Host.BackupDir(), backupPrefix+"*.db"))
	sort.Strings(found) // by time, from their names
	for len(found) > backupsKept {
		os.Remove(found[0])
		found = found[1:]
	}
}

// receipt reads one line of the log; nil when there is none.
func receipt(tx *sql.Tx, mergeID string) (*Report, []Item, error) {
	var state, text, items string
	err := tx.QueryRow(`SELECT state, receipt, items FROM merge_log WHERE id = ?`, mergeID).Scan(&state, &text, &items)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var r Report
	if err := json.Unmarshal([]byte(text), &r); err != nil {
		return nil, nil, err
	}
	r.State = state
	var list []Item
	return &r, list, json.Unmarshal([]byte(items), &list)
}

// Receipts lists the merges this store took part in, newest first; with a
// mergeID that one alone, with a page of its items.
func (m *Merger) Receipts(mergeID string, from int) ([]*Report, error) {
	out := []*Report{}
	err := m.Host.Locked(func(db *sql.DB) error {
		return m.tx(db, func(tx *sql.Tx) error {
			ids := []string{mergeID}
			if mergeID == "" {
				ids = nil
				if err := each(tx, `SELECT id FROM merge_log ORDER BY n DESC LIMIT 50`, func(v []string) { ids = append(ids, v[0]) }, 1); err != nil {
					return err
				}
			}
			for _, x := range ids {
				r, items, err := receipt(tx, x)
				if err != nil {
					return err
				}
				if r == nil {
					return refuse("there is no merge %s", x)
				}
				if mergeID != "" {
					if r.Items, r.Next, err = pageItems(items, from); err != nil {
						return err
					}
				}
				out = append(out, r)
			}
			return errRollback
		})
	})
	return out, err
}

// Settle tells the source that it was merged, with the destination's
// receipt: for its log only. Nothing later depends on it (see the package
// comment), so a lost one costs nothing.
func (m *Merger) Settle(r *Report) error {
	if err := checkMergeID(r.Merge); err != nil {
		return err
	}
	return m.Host.Locked(func(db *sql.DB) error {
		return m.tx(db, func(tx *sql.Tx) error {
			store, err := m.Adapter.StoreID(tx)
			if err != nil {
				return err
			}
			if r.Source != store || r.Destination == store || r.Destination == "" {
				return refuse("this receipt is not of a merge from this store")
			}
			if r.State != Applied {
				return refuse("this merge was not applied")
			}
			c := *r
			c.State, c.Direction, c.Items, c.Next = Settled, "out", nil, 0
			b, err := json.Marshal(c)
			if err != nil {
				return err
			}
			_, err = tx.Exec(`INSERT OR IGNORE INTO merge_log (id, peer, direction, at, state, receipt)
				VALUES (?, ?, 'out', ?, ?, ?)`, r.Merge, r.Destination, m.now().UTC().Format(time.RFC3339), Settled, string(b))
			return err
		})
	})
}

func decodeRecord(s string) (*Record, error) {
	var r Record
	err := json.NewDecoder(bytes.NewReader([]byte(s))).Decode(&r)
	return &r, err
}
