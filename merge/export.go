package merge

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"
)

const (
	// pageRaw is the most JSON in one page before it is packed. Packed and
	// in base64 even text that does not compress stays under 768 KiB, so a
	// page fits a request and an answer of 1 MiB.
	pageRaw = 540 << 10
	// pageMax bounds a page unpacked, for one record larger than pageRaw.
	pageMax = 8 << 20
	// stageFor is how long an unapplied copy of a source is kept.
	stageFor = 24 * time.Hour
)

// Header describes an exported store.
type Header struct {
	Format  int            `json:"format"`
	Plugin  string         `json:"plugin"`
	Version string         `json:"version"`
	Schema  int            `json:"schema"`
	Store   string         `json:"store_id"`
	Peer    string         `json:"peer"`
	Gen     int64          `json:"gen"`
	Digest  string         `json:"digest"`
	Counts  map[string]int `json:"counts"`
	// Omitted counts, by group, what the peer is closed to.
	Omitted map[string]int `json:"omitted,omitempty"`
}

// Page is one page of an export. Data is opaque to whoever carries it:
// base64 of gzip of JSON, so no client re-encodes a number on the way.
type Page struct {
	Header Header `json:"header"`
	Page   int    `json:"page"`
	Pages  int    `json:"pages"`
	SHA256 string `json:"sha256,omitempty"`
	Data   string `json:"data,omitempty"`
}

// wire is a record with what the exporting store remembers of it for the
// peer. Absent marks a memory of a record the store no longer has.
type wire struct {
	Record
	Base    string `json:"base,omitempty"`
	PeerKey string `json:"peer_key,omitempty"`
	Canon   string `json:"canon,omitempty"`
	Absent  bool   `json:"absent,omitempty"`
	// A line is a record or a chunk of rows.
	Chunk *Chunk            `json:"chunk,omitempty"`
	Rows  []json.RawMessage `json:"rows,omitempty"`
}

// Export reads page n (from 1) for a merge into the store peer, whose
// State says what it takes. Page 0 is the header alone, read afresh.
//
// The first page cuts them all, in one reading of the store, and keeps
// them in it: beside a gateway every page is a process of its own.
// digest is the first page's, "" for the first. The kept pages go when the
// header is read again before Apply, with the next export, or in a day.
func (m *Merger) Export(peer, state string, n int, digest string) (*Page, error) {
	var out *Page
	err := m.Host.Locked(func(db *sql.DB) error {
		return m.tx(db, func(tx *sql.Tx) error {
			if n < 0 {
				return refuse("there is no page %d", n)
			}
			if n == 0 || digest == "" {
				if _, err := tx.Exec(`DELETE FROM merge_export`); err != nil {
					return err
				}
				h, err := m.cutExport(tx, peer, state, n > 0)
				if err != nil {
					return err
				}
				if digest != "" && digest != h.Digest {
					return refuse("changed, start again: the store was written to since it was copied")
				}
				if n == 0 {
					out = &Page{Header: *h}
					return nil
				}
			}
			var err error
			out, err = m.keptPage(tx, peer, n, digest)
			return err
		})
	})
	return out, err
}

// keptPage reads a page of the export being carried.
func (m *Merger) keptPage(tx *sql.Tx, peer string, n int, digest string) (*Page, error) {
	if _, err := tx.Exec(`DELETE FROM merge_export WHERE at < ?`, m.now().Add(-stageFor).Unix()); err != nil {
		return nil, err
	}
	p := &Page{Page: n}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM merge_export`).Scan(&p.Pages); err != nil {
		return nil, err
	}
	if p.Pages == 0 {
		return nil, refuse("start again: the copy these pages are of is not kept any more")
	}
	if n > p.Pages {
		return nil, refuse("there is no page %d: this export has %d", n, p.Pages)
	}
	var header string
	if err := tx.QueryRow(`SELECT header, sha256, data FROM merge_export WHERE page = ?`, n).Scan(&header, &p.SHA256, &p.Data); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(header), &p.Header); err != nil {
		return nil, err
	}
	if p.Header.Peer != peer || (digest != "" && digest != p.Header.Digest) {
		return nil, refuse("start again: another export was started after this one")
	}
	return p, nil
}

// cutExport reads the store and returns the header; with keep it cuts the
// pages and keeps them.
func (m *Merger) cutExport(tx *sql.Tx, peer, state string, keep bool) (*Header, error) {
	if err := m.Adapter.Ready(tx); err != nil {
		return nil, err
	}
	store, err := m.Adapter.StoreID(tx)
	if err != nil {
		return nil, err
	}
	if peer == "" || peer == store {
		return nil, refuse("name the store this is exported for: the other one's store_id")
	}
	theirs, err := m.readState(state)
	if err != nil {
		return nil, err
	}
	snap, err := m.read(tx)
	if err != nil {
		return nil, err
	}
	mem, err := remember(tx, peer)
	if err != nil {
		return nil, err
	}
	h := &Header{Format: Format, Plugin: m.Plugin, Version: m.Version, Schema: m.Adapter.Schema(), Store: store,
		Peer: peer, Gen: mem.Gen, Counts: map[string]int{}, Omitted: map[string]int{}}
	m.shut(snap, theirs, h.Omitted)
	h.Digest = snap.digest()
	for _, r := range snap.recs {
		if !r.Deleted {
			h.Counts[r.Kind]++
		}
	}
	if !keep {
		return h, nil
	}
	var chunks []Chunk
	bulk, _ := m.Adapter.(Bulk)
	if bulk != nil {
		all, err := bulk.Chunks(tx)
		if err != nil {
			return nil, err
		}
		for _, c := range all {
			switch {
			case theirs.closedTo(c.Group):
				h.Omitted[c.Group] += c.N
			case theirs.Chunks[c.Name] != c.Digest:
				chunks = append(chunks, c)
			}
		}
	}
	header, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	page, at := 0, m.now().Unix()
	c := &cutter{page: func(raw []byte) error {
		data, err := pack(raw)
		if err != nil {
			return err
		}
		page++
		_, err = tx.Exec(`INSERT INTO merge_export (page, header, sha256, data, at) VALUES (?, ?, ?, ?, ?)`,
			page, string(header), sum(data), data, at)
		return err
	}}
	for _, w := range wires(snap, mem) {
		if err := c.add(w); err != nil {
			return nil, err
		}
	}
	for i := range chunks {
		rows, err := bulk.Rows(tx, chunks[i].Name)
		if err != nil {
			return nil, err
		}
		if err := c.add(wire{Chunk: &chunks[i], Rows: rows}); err != nil {
			return nil, err
		}
	}
	return h, c.end()
}

func wires(snap *snapshot, mem *memory) []wire {
	aliases := map[id]alias{}
	for _, a := range mem.Aliases {
		aliases[id{a.Kind, a.Local}] = a
	}
	var out []wire
	for _, r := range snap.recs {
		at := id{r.Kind, r.Key}
		out = append(out, wire{Record: r.Record, Base: mem.Base[at], PeerKey: aliases[at].Peer, Canon: aliases[at].Canon})
	}
	// In a fixed order: every page is a call of its own, and all have to cut
	// the same list.
	var absent []id
	for at := range mem.Base {
		if snap.by[at] == nil {
			absent = append(absent, at)
		}
	}
	sort.Slice(absent, func(i, j int) bool { return absent[i].String() < absent[j].String() })
	for _, at := range absent {
		out = append(out, wire{Record: Record{Kind: at.kind, Key: at.key}, Base: mem.Base[at],
			PeerKey: aliases[at].Peer, Canon: aliases[at].Canon, Absent: true})
	}
	return out
}

// cutter encodes records into pages of at most pageRaw bytes, at least
// one, and hands each on as soon as it is full.
type cutter struct {
	cur  bytes.Buffer
	n    int
	page func(raw []byte) error
}

func (c *cutter) add(w wire) error {
	b, err := json.Marshal(w)
	if err != nil {
		return err
	}
	if c.cur.Len() > 0 && c.cur.Len()+len(b)+2 > pageRaw {
		if err := c.flush(); err != nil {
			return err
		}
	}
	c.cur.Write(b)
	c.cur.WriteByte('\n')
	return nil
}

func (c *cutter) flush() error {
	c.n++
	err := c.page(c.cur.Bytes())
	c.cur.Reset()
	return err
}

func (c *cutter) end() error {
	if c.cur.Len() > 0 || c.n == 0 {
		return c.flush()
	}
	return nil
}

func pack(b []byte) (string, error) {
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if _, err := z.Write(b); err != nil {
		return "", err
	}
	if err := z.Close(); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// unzip reads what pack made.
func unzip(data string) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return nil, err
	}
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(z, pageMax+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > pageMax {
		return nil, errors.New("a page is too large")
	}
	return raw, nil
}

func unpack(data string) ([]wire, error) {
	raw, err := unzip(data)
	if err != nil {
		return nil, err
	}
	var out []wire
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		var w wire
		if err := dec.Decode(&w); errors.Is(err, io.EOF) {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// Stage keeps one page of a source for the merge named mergeID. The same
// page again changes nothing. It returns how many of the pages are here.
func (m *Merger) Stage(mergeID string, p *Page) (have int, err error) {
	if err := checkMergeID(mergeID); err != nil {
		return 0, err
	}
	if p.Pages < 1 || p.Page < 1 || p.Page > p.Pages {
		return 0, refuse("page %d of %d is not a page", p.Page, p.Pages)
	}
	if sum(p.Data) != p.SHA256 {
		return 0, refuse("page %d arrived damaged (its SHA-256 differs): send it again", p.Page)
	}
	if _, err := unpack(p.Data); err != nil {
		return 0, refuse("page %d cannot be read: %v", p.Page, err)
	}
	header, err := json.Marshal(p.Header)
	if err != nil {
		return 0, err
	}
	err = m.Host.Locked(func(db *sql.DB) error {
		return m.tx(db, func(tx *sql.Tx) error {
			now := m.now()
			if _, err := tx.Exec(`DELETE FROM merge_stage WHERE at < ?`, now.Add(-stageFor).Unix()); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM merge_items WHERE at < ?`, now.Add(-stageFor).Unix()); err != nil {
				return err
			}
			store, err := m.Adapter.StoreID(tx)
			if err != nil {
				return err
			}
			if err := m.fits(p.Header, store); err != nil {
				return err
			}
			var n int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM merge_log WHERE id = ?`, mergeID).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				return refuse("the merge %s is finished: start a new one", mergeID)
			}
			// A page of another export under this id means it started again.
			if _, err := tx.Exec(`DELETE FROM merge_stage WHERE merge_id = ? AND (header <> ? OR pages <> ?)`,
				mergeID, string(header), p.Pages); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT OR REPLACE INTO merge_stage (merge_id, page, pages, sha256, header, data, at)
				VALUES (?, ?, ?, ?, ?, ?, ?)`, mergeID, p.Page, p.Pages, p.SHA256, string(header), p.Data, now.Unix()); err != nil {
				return err
			}
			return tx.QueryRow(`SELECT COUNT(*) FROM merge_stage WHERE merge_id = ?`, mergeID).Scan(&have)
		})
	})
	return have, err
}

func checkMergeID(s string) error {
	if len(s) < 8 || len(s) > 64 {
		return refuse("merge names the merge: 8 to 64 characters, new for each one")
	}
	return nil
}

// fits checks that a source can be merged into this store.
func (m *Merger) fits(h Header, store string) error {
	switch {
	case h.Plugin != m.Plugin:
		return refuse("this is a copy of %s, not of %s", h.Plugin, m.Plugin)
	case h.Format > Format || h.Schema > m.Adapter.Schema():
		return refuse("update %s on the destination first: the source is newer (schema %d, here %d)", m.Plugin, h.Schema, m.Adapter.Schema())
	case h.Format < Format || h.Schema < m.Adapter.Schema():
		return refuse("update %s on the source first: the destination is newer (schema %d, there %d)", m.Plugin, m.Adapter.Schema(), h.Schema)
	case h.Store == store || h.Store == "":
		return refuse("the source and the destination are the same store")
	case h.Peer != store:
		return refuse("this copy was exported for another store")
	}
	return nil
}

// staged reads the staged source of a merge: its records, and a sum over
// all of its pages.
func (m *Merger) staged(tx *sql.Tx, mergeID string) (h Header, ws []wire, all string, err error) {
	var header string
	pages, have := 0, 0
	if err := each(tx, `SELECT header, sha256 FROM merge_stage WHERE merge_id = ? ORDER BY page`, func(v []string) {
		header = v[0]
		all += v[1]
		have++
	}, 2, mergeID); err != nil {
		return h, nil, "", err
	}
	if have == 0 {
		return h, nil, "", refuse("nothing is staged for this merge: send the source's pages first")
	}
	if err := tx.QueryRow(`SELECT MAX(pages) FROM merge_stage WHERE merge_id = ?`, mergeID).Scan(&pages); err != nil {
		return h, nil, "", err
	}
	if have != pages {
		return h, nil, "", refuse("%d of %d pages are here: send the rest first", have, pages)
	}
	if err := eachPage(tx, mergeID, func(page []wire) error {
		for _, w := range page {
			if w.Chunk == nil {
				ws = append(ws, w)
			}
		}
		return nil
	}); err != nil {
		return h, nil, "", err
	}
	return h, ws, sum(all), json.Unmarshal([]byte(header), &h)
}

// eachPage reads the staged pages one after the other.
func eachPage(tx *sql.Tx, mergeID string, fn func([]wire) error) error {
	for n := 1; ; n++ {
		var data string
		err := tx.QueryRow(`SELECT data FROM merge_stage WHERE merge_id = ? AND page = ?`, mergeID, n).Scan(&data)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		page, err := unpack(data)
		if err != nil {
			return fmt.Errorf("a staged page: %w", err)
		}
		if err := fn(page); err != nil {
			return err
		}
	}
}
