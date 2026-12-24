package merge

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"time"
)

// Outcome is what a merge does with one record.
type Outcome string

const (
	Same   Outcome = "same"   // both hold it, equal
	Add    Outcome = "add"    // only the source holds it
	Update Outcome = "update" // the source's version replaces the destination's
	Keep   Outcome = "keep"   // the destination's stays, and differs or is its own
	Delete Outcome = "delete" // removed here, because it was removed there
	Both   Outcome = "both"   // the destination's stays, the source's comes beside it
	Skip   Outcome = "skip"   // the source's is not copied; the reason says why
)

// BothSides is the choice that keeps both versions.
const BothSides = "both"

// Choices are the owner's answers. A side is named by its store_id, so one
// set of answers means the same in both directions.
type Choices struct {
	// Plan is the store whose coaching plan is used, "" for the
	// destination's.
	Plan string `json:"plan,omitempty"`
	// Settings names the store a setting is taken from, by its key.
	Settings map[string]string `json:"settings,omitempty"`
	// Kinds answers every conflict of a kind, Items one of them by its id
	// in the report. An item's answer goes before its kind's.
	Kinds map[string]string `json:"kinds,omitempty"`
	Items map[string]string `json:"items,omitempty"`
	// Alike answers every pair of a kind that looks the same: the store
	// whose version is kept. Items answers one of them, and goes first.
	Alike map[string]string `json:"alike,omitempty"`
}

// decision is what is known, and decided, about one record.
type decision struct {
	kind  Kind
	s, d  *rec
	key   string // under the destination's keys
	canon string // under the keys both agree on
	base  string // "" for none

	out      Outcome
	conflict bool
	// ask is set while the owner has not answered.
	ask    bool
	reason string
	// dflt is the default answer, for a conflict that is asked.
	dflt string
	// asS and asD are the two versions as a Blender made them, under the
	// destination's keys; write is the one of them to write.
	asS, asD, write *rec
	// like is the pair this record is one of.
	like *likeness
}

func (d *decision) id() string {
	if d.like != nil {
		return d.like.id
	}
	return d.kind.Name + "/" + d.canon
}

// likeness is a pair that looks the same, and what the owner said.
type likeness struct {
	id     string
	reason string
	other  *rec   // the destination's
	keep   string // the store whose version is kept, BothSides for two records
}

func live(r *rec) bool { return r != nil && !r.Deleted }

// comparison pairs the records of two stores.
type comparison struct {
	m            *Merger
	src, dst     *snapshot
	srcID, dstID string
	ch           Choices
	all          []*decision
	// toLocal gives the destination's key for a source's record.
	toLocal map[id]string
	aliases map[id]alias // by the source's key
	known   []alias      // those of them an earlier merge found
	likes   map[id]*likeness
	mem     *memory // what the merge starts from, by the destination's keys
}

// compare pairs the records and decides about each. physical says which
// keys and Refs the destination's tables hold, records an undone merge
// left behind included.
func (m *Merger) compare(src, dst *snapshot, ws []wire, h Header, own *memory, ch Choices, refs map[id]string, dstID string) (*comparison, error) {
	c := &comparison{m: m, src: src, dst: dst, srcID: h.Store, dstID: dstID, ch: ch,
		toLocal: map[id]string{}, aliases: map[id]alias{}, likes: map[id]*likeness{}}
	if err := c.pair(ws, h, own, refs); err != nil {
		return nil, err
	}
	c.remembered(ws, h, own)

	srcCanon := func(kind, key string) (string, bool) {
		if a, ok := c.aliases[id{kind, key}]; ok {
			return a.Canon, true
		}
		return key, true
	}
	back := map[id]string{}
	for at, a := range c.aliases {
		back[id{at.kind, a.Local}] = a.Canon
	}
	dstCanon := func(kind, key string) (string, bool) {
		if v, ok := back[id{kind, key}]; ok {
			return v, true
		}
		return key, true
	}
	var err error
	for _, r := range src.recs {
		if r.canon, err = m.hash(r.Record, srcCanon); err != nil {
			return nil, refuse("the source's %v", err)
		}
	}
	for _, r := range dst.recs {
		if r.canon, err = m.hash(r.Record, dstCanon); err != nil {
			return nil, err
		}
	}

	kinds, _ := m.kinds()
	paired := map[id]bool{}
	bySum := map[id]string{} // the destination's Content records by hash
	for _, r := range dst.recs {
		if kinds[r.Kind].Content {
			if at := (id{r.Kind, r.canon}); bySum[at] == "" {
				bySum[at] = r.Key
			}
		}
	}
	for _, r := range src.recs {
		k := kinds[r.Kind]
		if k.Content {
			d := &decision{kind: k, s: r, canon: r.canon, out: Add}
			if key := bySum[id{r.Kind, r.canon}]; key != "" {
				d.out, d.key, d.d = Same, key, dst.by[id{r.Kind, key}]
				c.toLocal[id{r.Kind, r.Key}] = key
			}
			c.all = append(c.all, d)
			continue
		}
		at := id{r.Kind, r.Key}
		canon, _ := srcCanon(r.Kind, r.Key)
		d := &decision{kind: k, s: r, key: c.toLocal[at], canon: canon}
		d.d = dst.by[id{r.Kind, d.key}]
		d.base = c.mem.Base[id{r.Kind, d.key}]
		d.like = c.likes[at]
		paired[id{r.Kind, d.key}] = true
		c.all = append(c.all, d)
	}
	for _, r := range dst.recs {
		k := kinds[r.Kind]
		if k.Content || paired[id{r.Kind, r.Key}] {
			continue
		}
		canon, _ := dstCanon(r.Kind, r.Key)
		c.all = append(c.all, &decision{kind: k, d: r, key: r.Key, canon: canon, base: c.mem.Base[id{r.Kind, r.Key}], out: Keep})
	}
	for _, d := range c.all {
		if d.kind.Content {
			continue
		}
		d.first()
		if d.like != nil && d.like.keep != BothSides {
			d.conflict = false
			if d.out != Same {
				d.out = Keep
				if d.like.keep == c.srcID {
					d.out = Update
				}
			}
		}
		if err := c.blend(d, dstCanon); err != nil {
			return nil, err
		}
	}
	return c, c.settle()
}

// pair finds, for every source record, the destination's key for it: by
// what an earlier merge remembered, by key, by Ref, or by what a Matcher
// says of it.
func (c *comparison) pair(ws []wire, h Header, own *memory, refs map[id]string) error {
	taken := map[id]bool{} // destination records with a partner
	set := func(kind, s, d, canon string) {
		c.toLocal[id{kind, s}] = d
		taken[id{kind, d}] = true
		if s != d || canon != s {
			c.aliases[id{kind, s}] = alias{Kind: kind, Peer: s, Local: d, Canon: canon}
		}
	}
	free := func(kind, s, d string) bool {
		_, done := c.toLocal[id{kind, s}]
		return !done && !taken[id{kind, d}]
	}
	var known []alias
	for _, w := range ws {
		if w.PeerKey != "" {
			// The source calls it Key, this store calls it PeerKey.
			known = append(known, alias{Kind: w.Kind, Peer: w.Key, Local: w.PeerKey, Canon: w.Canon})
		}
	}
	if own.Gen > h.Gen {
		known = append(append([]alias{}, own.Aliases...), known...)
	} else {
		known = append(known, own.Aliases...)
	}
	for _, a := range known {
		if free(a.Kind, a.Peer, a.Local) {
			set(a.Kind, a.Peer, a.Local, a.Canon)
		}
	}
	for _, a := range c.aliases {
		c.known = append(c.known, a)
	}
	for _, r := range c.src.recs {
		if c.dst.by[id{r.Kind, r.Key}] != nil && free(r.Kind, r.Key, r.Key) {
			set(r.Kind, r.Key, r.Key, r.Key)
		}
	}
	for _, r := range c.src.recs {
		if r.Ref == "" {
			continue
		}
		if key, ok := refs[id{r.Kind, r.Ref}]; ok && free(r.Kind, r.Key, key) {
			set(r.Kind, r.Key, key, min(r.Key, key))
		}
	}
	if err := c.match(free, set); err != nil {
		return err
	}
	for _, r := range c.src.recs {
		if _, done := c.toLocal[id{r.Kind, r.Key}]; !done {
			c.toLocal[id{r.Kind, r.Key}] = r.Key
		}
	}
	return nil
}

// match pairs what a Matcher finds, one kind after the other, so that a
// kind is compared once what it points at has its partners.
func (c *comparison) match(free func(kind, s, d string) bool, set func(kind, s, d, canon string)) error {
	ma, ok := c.m.Adapter.(Matcher)
	if !ok {
		return nil
	}
	toLocal := func(kind, key string) (string, bool) {
		if v, ok := c.toLocal[id{kind, key}]; ok {
			return v, true
		}
		return key, true
	}
	hasPartner := map[id]bool{}
	for at, key := range c.toLocal {
		hasPartner[id{at.kind, key}] = true
	}
	for _, k := range c.m.Adapter.Kinds() {
		if k.Content || k.Rule == Plan || k.Rule == Setting {
			continue
		}
		var src, dst []Record
		for _, r := range c.src.recs {
			if _, done := c.toLocal[id{k.Name, r.Key}]; r.Kind != k.Name || r.Deleted || done {
				continue
			}
			x := r.Record
			var err error
			if x.Body, err = c.m.Adapter.Map(x.Kind, x.Body, toLocal); err != nil {
				return refuse("the source's %s %s: %v", x.Kind, x.Key, err)
			}
			src = append(src, x)
		}
		for _, r := range c.dst.recs {
			if r.Kind == k.Name && !r.Deleted && !hasPartner[id{k.Name, r.Key}] {
				dst = append(dst, r.Record)
			}
		}
		if len(src) == 0 || len(dst) == 0 {
			continue
		}
		used := map[string]bool{}
		for _, p := range ma.Alike(k.Name, src, dst) {
			s, d := c.src.by[id{k.Name, p.Source}], c.dst.by[id{k.Name, p.Destination}]
			if s == nil || d == nil || used["s"+p.Source] || used["d"+p.Destination] || !free(k.Name, p.Source, p.Destination) {
				continue
			}
			used["s"+p.Source], used["d"+p.Destination] = true, true
			first, last := min(p.Source, p.Destination), max(p.Source, p.Destination)
			if p.Sure {
				set(k.Name, p.Source, p.Destination, first)
				continue
			}
			l := &likeness{id: k.Name + "/" + first + "~" + last, reason: p.Reason, other: d, keep: BothSides}
			if v, ok := c.ch.Items[l.id]; ok {
				l.keep = v
			} else if v, ok := c.ch.Alike[k.Name]; ok {
				l.keep = v
			}
			c.likes[id{k.Name, p.Source}] = l
			switch l.keep {
			case BothSides:
			case c.srcID, c.dstID:
				set(k.Name, p.Source, p.Destination, first)
			default:
				return refuse("the choice for %s names neither store", l.id)
			}
		}
	}
	return nil
}

// blend has a Blender settle what it can of a conflict.
func (c *comparison) blend(d *decision, dstCanon MapID) error {
	bl, ok := c.m.Adapter.(Blender)
	if !ok || !d.conflict || !live(d.s) || !live(d.d) || d.kind.Rule == Plan || d.kind.Rule == Setting {
		return nil
	}
	s := d.s.Record
	s.Key = d.key
	var err error
	if s.Body, err = c.m.Adapter.Map(s.Kind, s.Body, func(kind, key string) (string, bool) {
		if v, ok := c.toLocal[id{kind, key}]; ok {
			return v, true
		}
		return key, false
	}); err != nil {
		return refuse("the source's %s: %v", d.id(), err)
	}
	x, y, err := bl.Blend(s, d.d.Record)
	if err != nil {
		return err
	}
	d.asS, d.asD = &rec{Record: x}, &rec{Record: y}
	for _, r := range []*rec{d.asS, d.asD} {
		if r.canon, err = c.m.hash(r.Record, dstCanon); err != nil {
			return err
		}
	}
	return nil
}

// take uses the source's or the destination's version of a record both
// changed, as blended.
func (d *decision) take(source bool) {
	x := d.asD
	if source {
		x = d.asS
	}
	switch {
	case x == nil && source:
		d.out = Update
		if d.s.Deleted {
			d.out = Delete
		}
	case x == nil || x.canon == d.d.canon:
		d.out = Keep
	default:
		d.out, d.write = Update, x
	}
}

// remembered picks the base with the higher generation. Two stores that
// both undid or merged elsewhere can stand at one number: then neither is
// used, and what differs is asked about.
func (c *comparison) remembered(ws []wire, h Header, own *memory) {
	c.mem = &memory{Gen: max(own.Gen, h.Gen), Base: map[id]string{}}
	switch {
	case own.Gen > h.Gen:
		for at, v := range own.Base {
			c.mem.Base[at] = v
		}
	case h.Gen > own.Gen:
		for _, w := range ws {
			if w.Base == "" {
				continue
			}
			key := w.Key
			if v, ok := c.toLocal[id{w.Kind, w.Key}]; ok {
				key = v
			}
			c.mem.Base[id{w.Kind, key}] = w.Base
		}
	}
}

// first applies the case table to one record.
func (d *decision) first() {
	s, dd := d.s, d.d
	switch {
	case s == nil:
		// Absent is never deleted: the source may have pruned it, or
		// never had it.
		d.out = Keep
	case d.kind.Rule == Plan || d.kind.Rule == Setting:
		switch {
		case dd != nil && s.canon == dd.canon:
			d.out = Same
		case dd == nil && d.kind.Rule == Plan:
			d.out = Add
		default:
			d.out, d.conflict = Keep, true
		}
	case dd == nil && s.Deleted:
		d.out = Same
	case dd == nil:
		d.out = Add
	case s.canon == dd.canon:
		d.out = Same
	case d.base != "" && dd.canon == d.base:
		d.out = Update
		if s.Deleted {
			d.out = Delete
		}
	case d.base != "" && s.canon == d.base:
		d.out = Keep
	default:
		d.out, d.conflict = Keep, true
	}
}

// settle answers the conflicts, parents first, and makes what belongs to a
// removed record follow it.
func (c *comparison) settle() error {
	byKey := map[id]*decision{}
	children := map[id][]*decision{}
	for _, d := range c.all {
		if d.kind.Content {
			continue
		}
		byKey[id{d.kind.Name, d.key}] = d
		if kind, key := c.parent(d); key != "" {
			children[id{kind, key}] = append(children[id{kind, key}], d)
		}
	}
	// A record removed on one side while something under it changed on the
	// other was edited there, whatever its own fields say.
	for at, kids := range children {
		p := byKey[at]
		if p == nil || p.s == nil || p.d == nil || p.conflict || p.s.Deleted == p.d.Deleted {
			continue
		}
		for _, k := range kids {
			side := k.d
			if p.d.Deleted {
				side = k.s
			}
			if live(side) && side.canon != k.base {
				p.conflict = true
				p.reason = "removed on one side, and what belongs to it changed on the other"
				break
			}
		}
	}
	for _, k := range c.m.Adapter.Kinds() {
		for _, d := range c.all {
			if d.kind.Name != k.Name || d.kind.Content {
				continue
			}
			kind, key := c.parent(d)
			p := byKey[id{kind, key}]
			if key != "" && p != nil && p.s != nil && p.d != nil && p.s.Deleted != p.d.Deleted {
				if err := c.follow(d, p); err != nil {
					return err
				}
				continue
			}
			if d.conflict {
				if err := c.answer(d); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// parent is a record's parent under the destination's keys.
func (c *comparison) parent(d *decision) (kind, key string) {
	if d.d != nil {
		return c.m.Adapter.Parent(d.d.Record)
	}
	kind, key = c.m.Adapter.Parent(d.s.Record)
	if v, ok := c.toLocal[id{kind, key}]; ok {
		key = v
	}
	return kind, key
}

// follow decides about a record whose parent only one side removed.
func (c *comparison) follow(d, p *decision) error {
	removed := p.out == Delete || (p.out == Keep && p.d.Deleted)
	if !removed && live(d.d) && live(d.s) {
		// Both hold it, although one had removed its parent: the parent
		// says nothing about it.
		if d.conflict {
			return c.answer(d)
		}
		return nil
	}
	d.conflict, d.ask = false, false
	switch {
	case removed && live(d.d):
		d.out, d.reason = Delete, "what it belongs to is removed"
	case removed && live(d.s):
		d.out, d.reason = Skip, "what it belongs to was removed here"
	case removed:
		d.out = Same
	case live(d.d):
		d.out = Keep
	case live(d.s) && d.d == nil:
		d.out = Add
	case live(d.s):
		d.out = Update
	default:
		d.out = Same
	}
	return nil
}

// answer settles one conflict.
func (c *comparison) answer(d *decision) error {
	switch d.kind.Rule {
	case Plan, Setting:
		want := c.ch.Plan
		if d.kind.Rule == Setting {
			want = c.ch.Settings[d.canon]
		}
		d.dflt = c.dstID
		switch want {
		case "", c.dstID:
			d.out = Keep
		case c.srcID:
			d.out = Update
			if d.d == nil {
				d.out = Add
			}
		default:
			return refuse("the choice for %s names neither store", d.id())
		}
		return nil
	}
	if d.asS != nil && d.asS.canon == d.asD.canon {
		d.reason = "changed on both sides, and both changes are kept"
		d.take(false)
		return nil
	}
	if d.kind.Rule == Newest {
		if live(d.s) && live(d.d) {
			d.reason = "edited on both sides, the later edit is kept"
			d.take(later(d.s, d.d))
			return nil
		}
	}
	// Asked. The default is what loses nothing the owner has now.
	switch {
	case !live(d.s) || !live(d.d):
		d.dflt = c.dstID
		if live(d.s) {
			d.dflt = c.srcID
		}
		if d.reason == "" {
			d.reason = "removed on one side, edited on the other"
		}
	case d.kind.KeepBoth:
		d.dflt, d.reason = BothSides, "differs"
	default:
		d.dflt, d.reason = c.dstID, "differs"
	}
	want, ok := c.ch.Items[d.id()]
	if !ok {
		want, ok = c.ch.Kinds[d.kind.Name]
		if ok && want == BothSides && !(d.kind.KeepBoth && live(d.s) && live(d.d)) {
			// An answer for the whole kind that this one cannot take.
			ok = false
		}
	}
	if !ok {
		d.ask, want = true, d.dflt
	}
	switch want {
	case c.dstID, c.srcID:
		d.take(want == c.srcID)
	case BothSides:
		if !d.kind.KeepBoth || !live(d.s) || !live(d.d) {
			return refuse("%s cannot be kept in both versions", d.id())
		}
		d.out = Both
	default:
		return refuse("the choice for %s names neither store", d.id())
	}
	return nil
}

// later says whether a's edit wins over b's.
func later(a, b *rec) bool {
	at, aerr := time.Parse(time.RFC3339, a.Updated)
	bt, berr := time.Parse(time.RFC3339, b.Updated)
	switch {
	case aerr != nil && berr == nil:
		return false
	case berr != nil && aerr == nil:
		return true
	case aerr == nil && !at.Equal(bt):
		return at.After(bt)
	}
	return a.canon > b.canon
}

// copyKey is the key of the source's version kept beside the
// destination's: the same in the plan and when it is applied.
func copyKey(d *decision) string {
	h := sha1.Sum([]byte("merge copy\n" + d.id() + "\n" + d.s.canon))
	b := h[:16]
	b[6] = b[6]&0x0f | 0x50
	b[8] = b[8]&0x3f | 0x80
	x := hex.EncodeToString(b)
	return fmt.Sprintf("%s-%s-%s-%s-%s", x[:8], x[8:12], x[12:16], x[16:20], x[20:])
}

// states are the digests of both sides under the keys they agree on, over
// what is live and leaving out the plan and the settings: equal when the
// two stores hold the same.
func (c *comparison) states() (src, dst string) {
	var a, b []string
	seen := map[string]bool{}
	line := func(d *decision, r *rec) string {
		if d.kind.Content {
			return d.kind.Name + "\x00" + r.canon
		}
		return d.kind.Name + "\x00" + d.canon + "\x00" + r.canon
	}
	for _, d := range c.all {
		if d.kind.Rule == Plan || d.kind.Rule == Setting {
			continue
		}
		if live(d.s) {
			if l := line(d, d.s); !seen["s"+l] {
				seen["s"+l] = true
				a = append(a, l)
			}
		}
		if live(d.d) && !d.kind.Content {
			b = append(b, line(d, d.d))
		}
	}
	kinds, _ := c.m.kinds()
	for _, r := range c.dst.recs {
		if kinds[r.Kind].Content {
			if l := r.Kind + "\x00" + r.canon; !seen["d"+l] {
				seen["d"+l] = true
				b = append(b, l)
			}
		}
	}
	return digestLines(a), digestLines(b)
}
