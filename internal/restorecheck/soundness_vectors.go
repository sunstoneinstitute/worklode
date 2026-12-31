package restorecheck

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"
)

// pgvector ships no checker for its hnsw index, so this one reads the pages
// itself. The layout is that of pgvector's src/hnsw.h, format version 1, which
// has not changed since pgvector 0.5; another version is reported, not guessed.
const (
	pageSize        = 8192
	pageHeaderSize  = 24
	hnswMagic       = 0xA953A953
	hnswVersion     = 1
	hnswPageID      = 0xFF90
	hnswHeapTIDs    = 10 // rows with equal vectors that share one element
	hnswElement     = 1
	hnswNeighbors   = 2
	hnswElementData = 72 // offset of the vector in an element
	noBlock         = math.MaxUint32

	pagesPerRead = 64
	// The index and the row hold the same unit vector. Computing it again may
	// round the last digit differently under another build of pgvector.
	vectorTolerance = 1e-6
)

// tid is the place of a row or an index entry.
type tid struct {
	block uint32
	item  uint16
}

func (t tid) String() string { return fmt.Sprintf("(%d,%d)", t.block, t.item) }

func readTID(b []byte) tid {
	le := binary.LittleEndian
	return tid{uint32(le.Uint16(b))<<16 | uint32(le.Uint16(b[2:])), le.Uint16(b[4:])}
}

// hnswItem is what later steps need to know about one entry of the index.
type hnswItem struct {
	kind, level, version uint8
	gone                 bool // deleted, or being deleted
	linked               bool // neighbours: an element points here
	count                uint16
}

// damaged is a finding made while reading the index. It gives the place of the
// damage, never a number found there: that may be a piece of stored text.
type damaged string

func (d damaged) Error() string { return string(d) }

func damagedf(format string, args ...any) error { return damaged(fmt.Sprintf(format, args...)) }

// checkVectors checks a vector index: every page and link is readable, and
// every row that has a vector is in the index exactly once, with that vector.
// A link that was changed to lead to another valid element is not noticed; it
// could make a search a little less exact, never wrong about a row.
func checkVectors(ix soundIndex) func(context.Context, *pgx.Conn) (string, error) {
	return func(ctx context.Context, conn *pgx.Conn) (string, error) {
		err := inTx(ctx, conn, pgx.ReadWrite, func(tx pgx.Tx) error {
			// Keeps the copy's autovacuum from moving entries between the reads.
			if _, err := tx.Exec(ctx, `LOCK TABLE ONLY `+ix.table+` IN SHARE UPDATE EXCLUSIVE MODE`); err != nil {
				return err
			}
			h := hnswCheck{ctx: ctx, tx: tx, ix: ix}
			return h.run()
		})
		var d damaged
		if errors.As(err, &d) {
			return string(d), nil
		}
		return "", err
	}
}

type hnswCheck struct {
	ctx    context.Context
	tx     pgx.Tx
	ix     soundIndex
	m      int          // links per layer
	dims   int          // of every vector
	rows   map[tid]tid  // where the index should point -> the row's current place
	items  [][]hnswItem // by block and item - 1
	blocks uint32
}

func (h *hnswCheck) run() error {
	if err := h.tx.QueryRow(h.ctx, `SELECT pg_catalog.pg_relation_size($1::regclass) / 8192`, h.ix.name).Scan(&h.blocks); err != nil {
		return err
	}
	if err := h.expectedRows(); err != nil {
		return err
	}
	entry, err := h.metaPage()
	if err != nil {
		return err
	}
	if err := h.elements(); err != nil {
		return err
	}
	if len(h.rows) > 0 {
		for root := range h.rows {
			return damagedf("%d row(s) are missing from the index, one is %s", len(h.rows), root)
		}
	}
	if entry.block != noBlock && h.item(entry).kind != hnswElement {
		return damagedf("the entry point is no element")
	}
	return h.links()
}

// item returns the entry at t, or a zero item when there is none.
func (h *hnswCheck) item(t tid) *hnswItem {
	if t.block < uint32(len(h.items)) && t.item >= 1 && int(t.item) <= len(h.items[t.block]) {
		return &h.items[t.block][t.item-1]
	}
	return &hnswItem{}
}

// expectedRows collects the rows that must be in the index. An index points at
// the first version of a row on its page, also after updates that left the
// indexed columns alone (heap-only tuples), so each row is traced back to it.
func (h *hnswCheck) expectedRows() error {
	cond := ""
	if h.ix.normalizes { // a zero vector has no direction, so it is not indexed
		cond = ` AND ` + h.ix.ext + `.vector_norm(` + h.ix.column + `) > 0`
	}
	rows, err := h.tx.Query(h.ctx, `SELECT `+tidColumns("ctid")+` FROM ONLY `+h.ix.table+` WHERE `+h.ix.column+` IS NOT NULL`+cond)
	if err != nil {
		return err
	}
	visible := map[tid]bool{}
	var block int64
	var item int32
	if _, err := pgx.ForEachRow(rows, []any{&block, &item}, func() error {
		visible[tid{uint32(block), uint16(item)}] = true
		return nil
	}); err != nil {
		return err
	}

	h.rows = make(map[tid]tid, len(visible))
	type version struct {
		target  int32 // of a redirect
		flags   int32 // 1 normal, 2 redirect
		next    tid
		hot     bool // updated to a heap-only version on the same page
		only    bool // is itself one, so no index points at it
		from    uint32
		updater uint32 // 0 when it cannot be told
	}
	current := map[uint16]version{}
	at := int64(-1)
	flush := func() {
		for start, v := range current {
			i, seen := start, 0
			switch {
			case v.flags == 2:
				i = uint16(v.target)
			case v.only:
				continue
			}
			for v, updater := current[i], uint32(0); v.flags == 1 && seen < len(current); seen++ {
				if updater != 0 && v.from != updater {
					break
				}
				if here := (tid{uint32(at), i}); visible[here] {
					h.rows[tid{uint32(at), start}] = here
					delete(visible, here)
				}
				if !v.hot || v.next.block != uint32(at) {
					break
				}
				i, updater = v.next.item, v.updater
				if v = current[i]; !v.only {
					break
				}
			}
		}
		clear(current)
	}
	rows, err = h.tx.Query(h.ctx, `SELECT b, lp::int4, lp_off::int4, lp_flags::int4, `+tidColumns("coalesce(t_ctid, '(0,0)')")+`,
			coalesce(t_infomask2, 0)::int4, coalesce(t_infomask, 0)::int4, coalesce(t_xmin, '0')::text::int8, coalesce(t_xmax, '0')::text::int8
		FROM pg_catalog.generate_series(0, pg_catalog.pg_relation_size($1::text::regclass) / 8192 - 1) b,
			LATERAL `+soundSchema+`.heap_page_items(`+soundSchema+`.get_raw_page($1::text, 'main', b)) ORDER BY b`, h.ix.table)
	if err != nil {
		return err
	}
	var b, xmin, xmax int64
	var lp, off, flags, mask2, mask int32
	if _, err := pgx.ForEachRow(rows, []any{&b, &lp, &off, &flags, &block, &item, &mask2, &mask, &xmin, &xmax}, func() error {
		if b != at {
			flush()
			at = b
		}
		v := version{target: off, flags: flags, next: tid{uint32(block), uint16(item)}, from: uint32(xmin),
			hot: mask2&0x4000 != 0 && mask&0x0800 == 0, only: mask2&0x8000 != 0}
		if mask&0x1000 == 0 { // the updater is not a multixact
			v.updater = uint32(xmax)
		}
		current[uint16(lp)] = v
		return nil
	}); err != nil {
		return err
	}
	flush()
	for t := range visible {
		return damagedf("%d row(s) of the table have no first version, one is %s", len(visible), t)
	}
	return nil
}

func tidColumns(expr string) string {
	return `(` + expr + `::text::point)[0]::int8, (` + expr + `::text::point)[1]::int4`
}

func (h *hnswCheck) metaPage() (entry tid, err error) {
	var p []byte
	if err := h.tx.QueryRow(h.ctx, `SELECT `+soundSchema+`.get_raw_page($1::text, 'main', 0)`, h.ix.name).Scan(&p); err != nil {
		return tid{}, err
	}
	le, meta := binary.LittleEndian, p[pageHeaderSize:]
	if magic, version := le.Uint32(meta), le.Uint32(meta[4:]); magic != hnswMagic || version != hnswVersion {
		return tid{}, damagedf("the first page does not describe a vector index of format %d", hnswVersion)
	}
	h.dims, h.m = int(le.Uint32(meta[8:])), int(le.Uint16(meta[12:]))
	if h.dims < 1 || h.dims > 2000 || h.m < 2 || h.m > 100 {
		return tid{}, damagedf("the first page gives impossible settings")
	}
	entry = tid{le.Uint32(meta[16:]), le.Uint16(meta[20:])}
	if insert := le.Uint32(meta[24:]); insert == 0 || insert >= h.blocks {
		return tid{}, damagedf("the page for new entries does not exist")
	}
	return entry, nil
}

// eachPage passes every page after the first, with its entries.
func (h *hnswCheck) eachPage(visit func(block uint32, page []byte, entries [][]byte) error) error {
	for from := uint32(1); from < h.blocks; from += pagesPerRead {
		rows, err := h.tx.Query(h.ctx, `SELECT `+soundSchema+`.get_raw_page($1::text, 'main', b)
			FROM pg_catalog.generate_series($2::int8, $3::int8) b ORDER BY b`, h.ix.name, int64(from), int64(min(from+pagesPerRead, h.blocks)-1))
		if err != nil {
			return err
		}
		pages, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		if err != nil {
			return err
		}
		for i, p := range pages {
			block := from + uint32(i)
			entries, err := pageEntries(block, p)
			if err != nil {
				return err
			}
			if err := visit(block, p, entries); err != nil {
				return err
			}
		}
	}
	return nil
}

func pageEntries(block uint32, p []byte) ([][]byte, error) {
	le := binary.LittleEndian
	lower, upper, special := int(le.Uint16(p[12:])), int(le.Uint16(p[14:])), int(le.Uint16(p[16:]))
	if upper == 0 { // never written: links() sees whether anything leads here
		return nil, nil
	}
	if special != pageSize-8 || le.Uint16(p[special+6:]) != hnswPageID || lower < pageHeaderSize || lower > upper || upper > special {
		return nil, damagedf("page %d is not a page of a vector index", block)
	}
	entries := make([][]byte, (lower-pageHeaderSize)/4)
	for i := range entries {
		lp := le.Uint32(p[pageHeaderSize+4*i:])
		off, state, size := int(lp&0x7fff), lp>>15&3, int(lp>>17)
		if state != 1 || off < upper || off+size > special || size < 4 {
			return nil, damagedf("entry (%d,%d) is unreadable", block, i+1)
		}
		entries[i] = p[off : off+size]
	}
	return entries, nil
}

// elements reads every entry, checks the pages' chain, and compares each
// element with the row it stands for, removing that row from h.rows.
func (h *hnswCheck) elements() error {
	le := binary.LittleEndian
	h.items = make([][]hnswItem, h.blocks)
	next := make([]uint32, h.blocks)
	written := make([]bool, h.blocks)
	type entry struct {
		at  tid
		vec []byte
	}
	batch := map[tid]entry{} // by the row's current place
	compare := func() error {
		places := make([]string, 0, len(batch))
		for t := range batch {
			places = append(places, t.String())
		}
		vector := h.ix.column
		if h.ix.normalizes {
			vector = h.ix.ext + `.l2_normalize(` + vector + `)`
		}
		rows, err := h.tx.Query(h.ctx, `SELECT `+tidColumns("ctid")+`, `+h.ix.ext+`.vector_send(`+vector+`)
			FROM ONLY `+h.ix.table+` WHERE ctid = ANY($1::text[]::pg_catalog.tid[])`, places)
		if err != nil {
			return err
		}
		var block int64
		var item int32
		var want []byte
		_, err = pgx.ForEachRow(rows, []any{&block, &item, &want}, func() error {
			e := batch[tid{uint32(block), uint16(item)}]
			if !sameVector(e.vec, want) {
				return damagedf("the element %s does not hold the vector of its row (%d,%d)", e.at, block, item)
			}
			return nil
		})
		clear(batch)
		return err
	}
	if err := h.eachPage(func(block uint32, p []byte, entries [][]byte) error {
		written[block] = le.Uint16(p[14:]) != 0
		if written[block] {
			next[block] = le.Uint32(p[pageSize-8:])
		}
		h.items[block] = make([]hnswItem, len(entries))
		for i, b := range entries {
			at, it := tid{block, uint16(i + 1)}, &h.items[block][i]
			it.kind = b[0]
			if it.kind == hnswNeighbors {
				it.version, it.count = b[1], le.Uint16(b[2:])
				if len(b) < 4+6*int(it.count) {
					return damagedf("the links %s are cut short", at)
				}
				continue
			}
			if it.kind != hnswElement || len(b) < hnswElementData+8+4*h.dims {
				return damagedf("the entry %s is neither an element nor links", at)
			}
			it.level, it.version = b[1], b[3]
			it.gone = b[2] != 0 || readTID(b[4:]).item == 0
			if it.gone {
				continue
			}
			if int(le.Uint16(b[hnswElementData+4:])) != h.dims {
				return damagedf("the element %s has the wrong number of dimensions", at)
			}
			for n := range hnswHeapTIDs {
				root := readTID(b[4+6*n:])
				if root.item == 0 {
					break
				}
				// A place that is not expected is a row deleted since the last
				// vacuum. If it is not, the row that should be here is missing.
				if row, ok := h.rows[root]; ok {
					delete(h.rows, root)
					batch[row] = entry{at, b[hnswElementData+8 : hnswElementData+8+4*h.dims]}
				}
			}
		}
		if len(batch) >= 500 {
			return compare()
		}
		return nil
	}); err != nil {
		return err
	}
	if err := compare(); err != nil {
		return err
	}
	// The pages form one chain. A page nobody wrote is what a crash during
	// growth leaves; it is harmless unless the chain leads to it.
	for block, from := uint32(1), uint32(0); block != noBlock; {
		if block == 0 || block >= h.blocks || !written[block] {
			return damagedf("page %d leads to a page that does not exist or was read already", from)
		}
		written[block], from, block = false, block, next[block]
	}
	for block, left := range written {
		if left {
			return damagedf("page %d is not in the chain of pages", block)
		}
	}
	return nil
}

func sameVector(index, row []byte) bool {
	const header = 4 // dimensions and an unused field, as vector_send writes them
	if len(row) != header+len(index) {
		return false
	}
	for i := 0; i < len(index); i += 4 {
		a := math.Float32frombits(binary.LittleEndian.Uint32(index[i:]))
		b := math.Float32frombits(binary.BigEndian.Uint32(row[header+i:]))
		if !(math.Abs(float64(a)-float64(b)) <= vectorTolerance*max(1, math.Abs(float64(b)))) { // also false for NaN
			return false
		}
	}
	return true
}

// links checks that each element has its own list of links, of the length its
// level needs, and that every link leads to an element. pgvector itself copes
// with a link to an element that was deleted or has a lower level.
func (h *hnswCheck) links() error {
	return h.eachPage(func(block uint32, _ []byte, entries [][]byte) error {
		for i, b := range entries {
			at := tid{block, uint16(i + 1)}
			it := h.item(at)
			if it.kind == hnswNeighbors {
				for n := range int(it.count) {
					if to := readTID(b[4+6*n:]); to.item != 0 && h.item(to).kind != hnswElement {
						return damagedf("a link in %s leads to no element", at)
					}
				}
				continue
			}
			if it.gone {
				continue
			}
			own := readTID(b[4+6*hnswHeapTIDs:])
			list := h.item(own)
			if list.kind != hnswNeighbors || list.linked || list.version != it.version || int(list.count) != (int(it.level)+2)*h.m {
				return damagedf("the element %s has no valid list of links", at)
			}
			list.linked = true
		}
		return nil
	})
}
