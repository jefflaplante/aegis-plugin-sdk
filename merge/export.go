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
}

// Export reads page n (from 1) for a merge into the store peer. Page 0 is
// the header alone. digest is the first page's, "" for the first: when the
// store has changed since, the export has to start again.
func (m *Merger) Export(peer string, n int, digest string) (*Page, error) {
	var out *Page
	err := m.Host.Locked(func(db *sql.DB) error {
		return m.tx(db, func(tx *sql.Tx) error {
			if err := m.Adapter.Ready(tx); err != nil {
				return err
			}
			store, err := m.Adapter.StoreID(tx)
			if err != nil {
				return err
			}
			if peer == "" || peer == store {
				return refuse("name the store this is exported for: the other one's store_id")
			}
			snap, err := m.read(tx)
			if err != nil {
				return err
			}
			mem, err := remember(tx, peer)
			if err != nil {
				return err
			}
			h := Header{Format: Format, Plugin: m.Plugin, Version: m.Version, Schema: m.Adapter.Schema(), Store: store,
				Peer: peer, Gen: mem.Gen, Digest: snap.digest(), Counts: map[string]int{}}
			if digest != "" && digest != h.Digest {
				return refuse("changed, start again: the store was written to while it was being read")
			}
			for _, r := range snap.recs {
				if !r.Deleted {
					h.Counts[r.Kind]++
				}
			}
			pages, err := cut(wires(snap, mem))
			if err != nil {
				return err
			}
			if n < 0 || n > len(pages) {
				return refuse("there is no page %d: this export has %d", n, len(pages))
			}
			out = &Page{Header: h, Page: n, Pages: len(pages)}
			if n > 0 {
				if out.Data, err = pack(pages[n-1]); err != nil {
					return err
				}
				out.SHA256 = sum(out.Data)
			}
			return errRollback
		})
	})
	return out, err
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

// cut encodes records into pages of at most pageRaw bytes, at least one.
func cut(ws []wire) ([][]byte, error) {
	var pages [][]byte
	var cur bytes.Buffer
	for _, w := range ws {
		b, err := json.Marshal(w)
		if err != nil {
			return nil, err
		}
		if cur.Len() > 0 && cur.Len()+len(b)+2 > pageRaw {
			pages = append(pages, append([]byte{}, cur.Bytes()...))
			cur.Reset()
		}
		cur.Write(b)
		cur.WriteByte('\n')
	}
	return append(pages, append([]byte{}, cur.Bytes()...)), nil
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

func unpack(data string) ([]wire, error) {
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

// staged reads the whole staged source of a merge.
func (m *Merger) staged(tx *sql.Tx, mergeID string) (Header, []wire, error) {
	var h Header
	var ws []wire
	var header string
	pages, have := 0, 0
	rows, err := tx.Query(`SELECT pages, header, data FROM merge_stage WHERE merge_id = ? ORDER BY page`, mergeID)
	if err != nil {
		return h, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var data string
		if err := rows.Scan(&pages, &header, &data); err != nil {
			return h, nil, err
		}
		page, err := unpack(data)
		if err != nil {
			return h, nil, fmt.Errorf("a staged page: %w", err)
		}
		ws = append(ws, page...)
		have++
	}
	if err := rows.Err(); err != nil {
		return h, nil, err
	}
	if have == 0 {
		return h, nil, refuse("nothing is staged for this merge: send the source's pages first")
	}
	if have != pages {
		return h, nil, refuse("%d of %d pages are here: send the rest first", have, pages)
	}
	return h, ws, json.Unmarshal([]byte(header), &h)
}
