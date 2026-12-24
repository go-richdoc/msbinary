// Copyright (c) the go-richdoc authors.
// SPDX-License-Identifier: BSD-3-Clause

package msbinary

// Work is charged before it is done, and no bytes are read twice unseen.

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/go-richdoc/richdoc"
)

// cancelAfter is a context that is cancelled after it was looked at n times, so
// that how often the context is looked at can be asserted without timing.
type cancelAfter struct {
	context.Context
	n int
}

func (c *cancelAfter) Err() error {
	if c.n--; c.n < 0 {
		return context.Canceled
	}
	return nil
}

// cancelled asserts that the parse looks at the context often enough inside one
// long text to be stopped there.
func cancelled(t *testing.T, file []byte) {
	t.Helper()
	res, err := parseCtx(&cancelAfter{context.Background(), 8}, file, Limits{})
	if !errors.Is(err, context.Canceled) || res != nil {
		t.Errorf("got %.80v, %v; want only %v", res, err, context.Canceled)
	}
}

// charged asserts that the file costs exactly n bytes of MaxText.
func charged(t *testing.T, file []byte, n int) {
	t.Helper()
	if _, err := parse(file, Limits{MaxText: n}); err != nil {
		t.Errorf("MaxText %d: %v", n, err)
	}
	refused(t, file, Limits{MaxText: n - 1}, ErrLimit, "bytes of text")
}

func slideDeck(t *testing.T, records ...[]byte) []byte {
	return simpleDeck(t, box(rtSlideListText, 0, slidePersist(2, 256)), box(rtSlide, 0, records...))
}

func TestPowerPointChargesWhatIsStored(t *testing.T) {
	// Every character is trimmed away, and every one is charged.
	charged(t, slideDeck(t, textBytes(strings.Repeat("\r", 1000))), 1001)
	charged(t, slideDeck(t, textChars(strings.Repeat("\r", 1000))), 1001)
	// What UTF-8 adds is charged too.
	charged(t, slideDeck(t, textBytes(strings.Repeat("\xE9", 100))), 201)
}

func TestLongTextsLookAtTheContext(t *testing.T) {
	long := strings.Repeat("x", 1<<20)
	cancelled(t, slideDeck(t, textBytes(long)))
	cancelled(t, newWord(nil, piece{long, true}).file(t))
}

// Each head and each offset of a persist directory is a record: the limit is
// met before the damage that follows them is reached.
func TestPowerPointPersistDirectoryIsCounted(t *testing.T) {
	for name, entries := range map[string][]byte{
		"empty entries": cat(make([]byte, 4*1000), []byte{0}),
		// Identifiers from 100 on, so the document, 1, is not among them.
		"offsets": cat(u32(1000<<20|100), make([]byte, 4*1000)),
	} {
		t.Run(name, func(t *testing.T) {
			data := atom(rtPersistDirectory, 0, entries)
			edit := len(data)
			data = append(data, atom(rtUserEdit, 0, u32(0, 0, 0, 0, 1, 0, 0))...)
			file := pptFile(t, data, edit)
			refused(t, file, Limits{MaxRecords: 100}, ErrLimit, "records")
			refused(t, file, Limits{}, ErrTruncated)
		})
	}
}

func TestTickLooksAtTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m := &meter{ctx: ctx, lim: Limits{MaxRecords: 1000}}
	if err := m.tick(); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v; want %v", err, context.Canceled)
	}
}

// Slide containers one inside the other's junk atom, all ending with the same
// text atom: each would read it again.
func TestPowerPointSharedText(t *testing.T) {
	const n = 40
	text := textBytes(strings.Repeat("\r", 1<<20))
	var blob []byte
	for i := range n {
		blob = append(blob, cat(u16(0xF, rtSlide), u32(16*(n-1-i)+8+len(text)))...)
		blob = append(blob, cat(u16(0, 0x1000), u32(16*(n-1-i)))...)
	}
	blob = append(blob, text...)

	var list []byte
	for i := range n {
		list = append(list, slidePersist(2+i, 256+i)...)
	}
	d := &deck{}
	d.object(1, box(rtDocument, 0, box(rtSlideListText, 0, list)))
	for i := range n {
		d.pending[2+i] = len(d.data) + 16*i
	}
	d.data = append(d.data, blob...)
	edit := d.commit(1)
	refused(t, pptFile(t, d.data, edit), Limits{}, ErrTruncated, "overlap")
}

func TestPowerPointSlideInsideDocument(t *testing.T) {
	slide := box(rtSlide, 0, textBytes("inside"))
	list := box(rtSlideListText, 0, slidePersist(2, 256))
	d := &deck{}
	d.object(1, box(rtDocument, 0, list, slide))
	d.pending[2] = 8 + len(list)
	edit := d.commit(1)
	refused(t, pptFile(t, d.data, edit), Limits{}, ErrTruncated, "overlap")
}

// Persist directory entries of no offsets cost a record each: user edits can
// share one directory of them.
func TestPowerPointEmptyDirectoryEntries(t *testing.T) {
	d := &deck{}
	d.object(1, box(rtDocument, 0))
	dir := len(d.data)
	d.data = append(d.data, atom(rtPersistDirectory, 0, make([]byte, 4*5000), u32(1|1<<20, 0))...)
	edit := len(d.data)
	d.data = append(d.data, atom(rtUserEdit, 0, u32(0, 0, 0, dir, 1, 0, 0))...)
	file := pptFile(t, d.data, edit)
	refused(t, file, Limits{MaxRecords: 1000}, ErrLimit, "records")
	must(t, file)
}

func TestPowerPointTwoTextsUnderOneHeader(t *testing.T) {
	lists := box(rtSlideListText, 0, slidePersist(2, 256), header, textChars("one"), textChars("two"))
	for name, slide := range map[string][]byte{
		"referred to": box(rtSlide, 0, atom(rtOutlineTextRef, 0, u32(0))),
		"left over":   box(rtSlide, 0),
	} {
		res := must(t, simpleDeck(t, lists, slide))
		if got := res.Parts[0].Text; got != "one\ntwo" {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

// Sheets whose BOF records follow one another would each read the same cells.
func TestExcelSharedSubstream(t *testing.T) {
	const n = 20
	sheetRec := func(offset int) []byte {
		return rec(recBoundSheet, u32(offset), []byte{0, 0, 1, 0}, []byte("S"))
	}
	start := len(bof(dtGlobals)) + n*len(sheetRec(0)) + len(eof)
	stream := bof(dtGlobals)
	var body []byte
	for i := range n {
		stream = append(stream, sheetRec(start+i*len(bof(0x10)))...)
		body = append(body, bof(0x10)...)
	}
	stream = append(stream, eof...)
	stream = append(stream, body...)
	stream = append(stream, rec(recNumber, at(0, 0), f64(1))...)
	for range n {
		stream = append(stream, eof...)
	}
	refused(t, xls(t, stream), Limits{}, ErrTruncated)
}

// The shared strings are all held, used or not.
func TestExcelSharedStringsAreBounded(t *testing.T) {
	file := cells(t, sst(xstr(strings.Repeat("a", 600)), xstr(strings.Repeat("b", 600))))
	refused(t, file, Limits{MaxText: 1000}, ErrLimit, "shared strings")
	if _, err := parse(file, Limits{MaxText: 1200}); err != nil {
		t.Error(err)
	}
}

// The empty cells of a row are cells: they are what a sparse sheet costs.
func TestExcelEmptyCellsAreCounted(t *testing.T) {
	for name, cols := range map[string][]int{"before": {255}, "between": {0, 200}} {
		var records [][]byte
		for row := range 100 {
			for _, col := range cols {
				records = append(records, rec(recNumber, at(row, col), f64(1)))
			}
		}
		file := cells(t, nil, records...)
		t.Log(name)
		refused(t, file, Limits{MaxEmptyCells: 5000}, ErrLimit, "empty cells")
		// They are records too.
		refused(t, file, Limits{MaxRecords: 1000, MaxEmptyCells: 30000}, ErrLimit, "records")
		if _, err := parse(file, Limits{MaxRecords: 30000, MaxEmptyCells: 30000}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// 65536 rows with 64 columns left empty are an ordinary sheet.
func TestExcelWideSparseSheet(t *testing.T) {
	var records [][]byte
	for row := range 1 << 16 {
		records = append(records, rec(recNumber, at(row, 64), f64(1)))
	}
	res := must(t, cells(t, nil, records...))
	if got, want := len(res.Parts[0].Text), (1<<16)*(64+2)-1; got != want {
		t.Errorf("got %d bytes of text, want %d", got, want)
	}
}

func TestExcelHiddenSheets(t *testing.T) {
	for state, want := range []bool{false, true, true} {
		stream := book(nil, xsheet{name: "S"})
		stream[len(bof(dtGlobals))+4+4] = byte(state)
		res := must(t, xls(t, stream))
		if res.Parts[0].Hidden != want {
			t.Errorf("state %d: hidden is %v", state, res.Parts[0].Hidden)
		}
	}
}

// A slide refers many times to a header of many tiny texts: what one reference
// costs must follow what it is charged, not how many texts there are.
func TestPowerPointOutlineReferenceCost(t *testing.T) {
	const texts, refs = 1000, 1000
	for name, c := range map[string]struct {
		text string
		want int // bytes of text returned
	}{
		"empty": {"", 0},
		"tiny":  {"x", refs*(2*texts) - 1},
	} {
		t.Run(name, func(t *testing.T) {
			list := box(rtSlideListText, 0, cat(slidePersist(2, 256), header, bytes.Repeat(textBytes(c.text), texts)))
			file := simpleDeck(t, list, box(rtSlide, 0, bytes.Repeat(atom(rtOutlineTextRef, 0, u32(0)), refs)))
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			res := must(t, file)
			runtime.ReadMemStats(&after)
			if got := len(res.Parts[0].Text); got != c.want {
				t.Errorf("got %d bytes of text, want %d", got, c.want)
			}
			if got := after.TotalAlloc - before.TotalAlloc; got > 24<<20 {
				t.Errorf("allocated %d bytes for a file of %d", got, len(file))
			}
		})
	}
}

func TestDocumentEmptyCells(t *testing.T) {
	res := &Result{Format: Excel, Parts: []Part{{Kind: Sheet, Name: "S", Text: "\t\tx"}}}
	blocks := res.Document().Blocks
	table, ok := blocks[len(blocks)-1].(richdoc.Table)
	if !ok || len(table.Rows) != 1 || len(table.Rows[0]) != 3 {
		t.Fatalf("got %v", blocks)
	}
	if r := table.Rows[0]; r[0].Inlines != nil || r[1].Inlines != nil || len(r[2].Inlines) != 1 {
		t.Errorf("got %v", r)
	}
}
