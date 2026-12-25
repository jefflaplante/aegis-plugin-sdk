// Package merge brings the records of one store of a plugin into another
// store of the same plugin, when the owner asks for it: the copy a phone
// keeps on its own (standalone) and the one beside the gateway.
//
// It is not a sync. A sync assumes one writer per record; here both stores
// have been written to. So a merge compares three states of each record:
// the source's, the destination's, and the one both held after the last
// merge (the base). A record only one side changed since then is taken or
// left; one both changed is a conflict, settled by the kind's rule or by
// the owner.
//
// The plugin supplies an Adapter (what its records are and how to write
// them) and a Host (its database and its lock). This package does the
// rest: the case table, hashing, the staged copy of the source, the plan,
// the backup, the journal, receipts and undo.
//
// A plan is the import itself, run in the transaction Apply would commit
// and rolled back, so what it reports is what Apply does. Apply is refused
// unless both stores and the choices are still those of the plan.
//
// # The base, and which side's copy of it counts
//
// The destination writes the base in the transaction that writes the
// records, and numbers it (the generation). An export carries the
// exporting store's base for its peer, so whichever side is the
// destination next sees both and uses the one with the higher generation.
// Nothing depends on the source having heard how a merge ended.
//
// The base is always the source's version, also where the destination kept
// its own: read later in the other direction, that says "only this side
// changed", and the kept version travels back without a second question.
//
// # Rows a device can read again
//
// An adapter may hold another sort of data, rows in the hundred thousands
// that a device reads off a source of its own. They have no base and no
// conflicts, and are only added: see Bulk.
package merge

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Format is the version of the exported pages and of the tools' arguments.
const Format = 1

// Rule says how a conflict of a kind is settled.
type Rule int

const (
	// Ask leaves it to the owner; the destination's is the default.
	Ask Rule = iota
	// Newest takes the later Record.Updated and lists it. Equal times go
	// to the larger hash, so both directions choose the same one.
	Newest
	// Plan is the coaching plan: the owner picks a store for all of it.
	Plan
	// Setting keeps the destination's unless the owner ticks it.
	Setting
)

// Kind is one kind of record.
type Kind struct {
	Name string
	Rule Rule
	// KeepBoth lets the owner keep both versions of a conflict, the
	// source's under a new id and name. It is then the default.
	KeepBoth bool
	// Content marks records that never change and are the same when their
	// content is, whatever their keys (the kept revisions of a routine).
	// They are only ever added.
	Content bool
	// Group is what the owner knows the kind as, for a store that may be
	// closed to it (Gated).
	Group string
}

// Record is one record as an adapter reads and writes it.
type Record struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
	// Ref is a name for the thing itself that is unique in its kind, ""
	// for none: records of two stores with one Ref are the same record.
	Ref string `json:"ref,omitempty"`
	// Updated is when the record was edited, RFC 3339, for Newest.
	Updated string `json:"updated_at,omitempty"`
	// Deleted marks a tombstone.
	Deleted bool            `json:"deleted,omitempty"`
	Body    json.RawMessage `json:"record,omitempty"`
}

// MapID translates the key of a record a body points at. ok is false when
// the record is not known; id then comes back as it was.
type MapID func(kind, id string) (string, bool)

// Adapter is what a plugin's records are. Every method that takes a tx
// works inside it and commits nothing.
type Adapter interface {
	// Schema is the version of the store's tables. Two stores merge only
	// at the same one.
	Schema() int
	// Kinds lists the kinds, one that others point at before them.
	Kinds() []Kind
	StoreID(tx *sql.Tx) (string, error)
	// Ready refuses (plugin.Refuse) while the store must not be merged: a
	// session is running.
	Ready(tx *sql.Tx) error
	// Records reads everything that can be merged, tombstones included.
	Records(tx *sql.Tx) ([]Record, error)
	Get(tx *sql.Tx, kind, key string) (Record, bool, error)
	// Map rewrites the keys of other records inside a body.
	Map(kind string, body json.RawMessage, f MapID) (json.RawMessage, error)
	// Meaning is the part of a body whose change is a change: without the
	// record's own key, sequence numbers, revisions, edit times, who wrote
	// it, and pointers at Content records. It is encoded as JSON and hashed.
	Meaning(kind string, body json.RawMessage) (any, error)
	// Parent is the record this one goes with when that is removed: the
	// session of a set. Empty for none.
	Parent(r Record) (kind, key string)
	// Title names a record for the owner. look finds others of its store.
	Title(r Record, look func(kind, key string) (Record, bool)) string
	// Copy is the record under a new key with suffix added to its name,
	// without its Ref. Only for a kind with KeepBoth.
	Copy(r Record, key, suffix string) (Record, error)
	// Put validates a record and writes it as a change of its own, so
	// every device takes it: over the row with its key, a removed one
	// too, or as a new row. It returns the key it was stored under, which
	// only a Content record may choose. It does not cascade.
	Put(tx *sql.Tx, r Record) (key string, err error)
	// Bury takes back a record an undone merge added, in the way every
	// device follows: a tombstone, or archived where the kind has none.
	Bury(tx *sql.Tx, kind, key string) error
	// Finish runs once after the writes, with the number of records
	// written of each kind: move revisions on, rebuild what is derived.
	Finish(tx *sql.Tx, written map[string]int) error
}

// Blender is an Adapter whose records can take a part of both versions: a
// day is complete when either store says so.
type Blender interface {
	// Blend is asked about a record both sides changed. It returns both
	// versions with whatever needs no question made equal. When they come
	// out with one Meaning, that is what is kept; else the owner is asked
	// between the two. Both come, and go back, under the destination's
	// keys.
	Blend(src, dst Record) (s, d Record, err error)
}

// Pair is a record of the source and one of the destination that may be
// the same thing under two keys.
type Pair struct {
	Source, Destination string // their keys
	// Sure marks them the same without asking. Else the owner is shown the
	// pair, and both are kept unless they say otherwise.
	Sure   bool
	Reason string
}

// Matcher is an Adapter that finds such pairs.
type Matcher interface {
	// Alike looks for pairs among the live records of a kind that have no
	// partner yet, the best first: of pairs that share a record only the
	// first counts. What the source's point at is under the destination's
	// keys already.
	Alike(kind string, src, dst []Record) []Pair
}

// Host is the store a Merger works on.
type Host interface {
	// Locked runs fn while holding the lock every writer of the store
	// takes.
	Locked(fn func(db *sql.DB) error) error
	// BackupDir is where copies from before a merge are kept.
	BackupDir() string
}

// Merger merges into, and exports from, one store.
type Merger struct {
	Host    Host
	Adapter Adapter
	// Plugin and Version name the plugin in the header.
	Plugin, Version string
	Now             func() time.Time

	// Shut lists groups the owner's device says are switched off, besides
	// those the store itself is closed to (Gated). The device that keeps
	// the store has switches of its own the store knows nothing of. It must
	// say the same for the state, the plan and the apply: a plan made
	// with other ones is refused.
	Shut []string

	// Step, when set, is called at each point a merge could stop; an error
	// stops it there. For tests.
	Step func(name string) error
}

func (m *Merger) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Merger) at(name string) error {
	if m.Step != nil {
		return m.Step(name)
	}
	return nil
}

const tables = `
CREATE TABLE IF NOT EXISTS merge_peer (peer TEXT PRIMARY KEY, gen INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS merge_base (
	peer TEXT NOT NULL, kind TEXT NOT NULL, key TEXT NOT NULL, hash TEXT NOT NULL,
	PRIMARY KEY (peer, kind, key)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS merge_alias (
	peer TEXT NOT NULL, kind TEXT NOT NULL, peer_id TEXT NOT NULL, local_id TEXT NOT NULL, canon TEXT NOT NULL,
	PRIMARY KEY (peer, kind, peer_id)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS merge_void (
	kind TEXT NOT NULL, key TEXT NOT NULL, hash TEXT NOT NULL, PRIMARY KEY (kind, key)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS merge_log (
	n INTEGER PRIMARY KEY AUTOINCREMENT, id TEXT NOT NULL UNIQUE, peer TEXT NOT NULL, direction TEXT NOT NULL,
	at TEXT NOT NULL, state TEXT NOT NULL, receipt TEXT NOT NULL, items TEXT NOT NULL DEFAULT '[]',
	before TEXT NOT NULL DEFAULT '{}');
CREATE TABLE IF NOT EXISTS merge_journal (
	merge_id TEXT NOT NULL, n INTEGER NOT NULL, kind TEXT NOT NULL, key TEXT NOT NULL,
	before TEXT, after_hash TEXT NOT NULL, content INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (merge_id, n)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS merge_stage (
	merge_id TEXT NOT NULL, page INTEGER NOT NULL, pages INTEGER NOT NULL, sha256 TEXT NOT NULL,
	header TEXT NOT NULL, data TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (merge_id, page)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS merge_export (
	page INTEGER PRIMARY KEY, header TEXT NOT NULL, sha256 TEXT NOT NULL, data TEXT NOT NULL, at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS merge_items (
	token TEXT NOT NULL, start INTEGER NOT NULL, next INTEGER NOT NULL, report TEXT NOT NULL, items TEXT NOT NULL,
	merge_id TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (token, start)) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS merge_cancelled (attempt TEXT PRIMARY KEY) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS merge_rows (
	merge_id TEXT NOT NULL, n INTEGER NOT NULL, undo TEXT NOT NULL, PRIMARY KEY (merge_id, n)) WITHOUT ROWID;`

// errRollback ends a transaction whose work was only to be looked at.
var errRollback = errors.New("rolled back")

// tx runs fn in one transaction on db. The merge's own tables are made
// first: a store that never merges never has them.
func (m *Merger) tx(db *sql.DB, fn func(tx *sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit
	if _, err := tx.Exec(tables); err != nil {
		return fmt.Errorf("merge tables: %w", err)
	}
	if err := fn(tx); err != nil {
		if errors.Is(err, errRollback) {
			return nil
		}
		return err
	}
	if err := m.at("commit"); err != nil {
		return err
	}
	return tx.Commit()
}
