// Copyright (c) the go-richdoc authors.
// SPDX-License-Identifier: BSD-3-Clause

package msbinary

// Builders for the test files. No Office file is kept in the repository.

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/go-filesystems/cfb"
)

type strm struct {
	name string
	data []byte
}

func build(t testing.TB, streams ...strm) []byte {
	t.Helper()
	w := cfb.NewWriter()
	for _, s := range streams {
		if dir, _, ok := strings.Cut(s.name, "/"); ok {
			if err := w.AddStorage(dir, cfb.Attrs{}); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.AddStream(s.name, s.data, cfb.Attrs{}); err != nil {
			t.Fatal(err)
		}
	}
	var b bytes.Buffer
	if _, err := w.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func parse(file []byte, lim Limits) (*Result, error) {
	return parseCtx(context.Background(), file, lim)
}

func parseCtx(ctx context.Context, file []byte, lim Limits) (*Result, error) {
	var res *Result
	err := guarded(func() (err error) {
		res, err = Parse(ctx, bytes.NewReader(file), int64(len(file)), lim)
		return err
	})
	if errors.Is(err, errHung) {
		return nil, err // res still belongs to the call that does not end
	}
	return res, err
}

// refused asserts the error, what it says, and that no text comes with it.
func refused(t *testing.T, file []byte, lim Limits, want error, says ...string) {
	t.Helper()
	res, err := parse(file, lim)
	if errors.Is(err, errHung) {
		t.Fatal(err)
	}
	if !errors.Is(err, want) || res != nil {
		// The precision keeps a wrong answer with a long text from burying
		// the failures under it.
		t.Errorf("got %.80v, %v; want only %v", res, err, want)
		return
	}
	for _, s := range says {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("got %v; want it to say %q", err, s)
		}
	}
}

func must(t testing.TB, file []byte) *Result {
	t.Helper()
	res, err := parse(file, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func u16(v ...int) []byte {
	var b []byte
	for _, x := range v {
		b = binary.LittleEndian.AppendUint16(b, uint16(x))
	}
	return b
}

func u32(v ...int) []byte {
	var b []byte
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, uint32(x))
	}
	return b
}

func cat(b ...[]byte) []byte { return bytes.Join(b, nil) }

func wide(s string) []byte {
	var b []byte
	for _, x := range utf16.Encode([]rune(s)) {
		b = binary.LittleEndian.AppendUint16(b, x)
	}
	return b
}

// --- Word ---

type piece struct {
	text  string // for a compressed piece, one byte per character
	ascii bool
}

// The text starts here in the WordDocument stream.
const textAt = 1024

type wordFile struct {
	doc, table []byte
}

// newWord builds the two streams. counts are the lengths of the body,
// footnotes, headers, comments, endnotes, text boxes and header text boxes;
// without them the body has all the text.
func newWord(counts []int, pieces ...piece) wordFile {
	doc := make([]byte, textAt)
	put := func(at, v int) { binary.LittleEndian.PutUint32(doc[at:], uint32(v)) }
	copy(doc, u16(0xA5EC, 0x00C1))
	copy(doc[32:], u16(0x0E))
	copy(doc[62:], u16(0x16))
	copy(doc[152:], u16(0x5D))
	cps, pcds, total := u32(0), []byte(nil), 0
	for _, p := range pieces {
		var raw, n int
		if p.ascii {
			n = len(p.text)
			raw = len(doc)*2 | 0x40000000
			doc = append(doc, p.text...)
		} else {
			b := wide(p.text)
			n, raw = len(b)/2, len(doc)
			doc = append(doc, b...)
		}
		total += n
		cps = append(cps, u32(total)...)
		pcds = append(pcds, cat(u16(0), u32(raw), u16(0))...)
	}
	if counts == nil {
		counts = []int{total}
	}
	for i, n := range counts {
		put(wordParts[i].at, n)
	}
	plc := cat(cps, pcds)
	clx := cat([]byte{2}, u32(len(plc)), plc)
	put(418, 0)
	put(422, len(clx))
	return wordFile{doc, clx}
}

func (w wordFile) file(t testing.TB) []byte {
	return build(t, strm{"WordDocument", w.doc}, strm{"0Table", w.table})
}

// --- Excel ---

func rec(typ int, data ...[]byte) []byte {
	d := cat(data...)
	return cat(u16(typ, len(d)), d)
}

func bof(kind int) []byte { return rec(recBOF, u16(biff8, kind), make([]byte, 12)) }

var eof = rec(recEOF)

// xstr is an XLUnicodeString with one byte per character.
func xstr(s string) []byte { return cat(u16(len(s)), []byte{0}, []byte(s)) }

func sst(strings ...[]byte) []byte {
	return rec(recSST, u32(len(strings), len(strings)), cat(strings...))
}

type xsheet struct {
	name    string
	kind    byte
	records [][]byte
}

// book builds a Workbook stream; extra records go in the globals.
func book(extra []byte, sheets ...xsheet) []byte {
	var bodies [][]byte
	size := len(bof(dtGlobals)) + len(extra) + len(eof)
	for _, s := range sheets {
		size += 4 + 8 + len(s.name)
		bodies = append(bodies, cat(bof(0x10), cat(s.records...), eof))
	}
	out := bof(dtGlobals)
	offset := size
	for i, s := range sheets {
		out = append(out, rec(recBoundSheet, u32(offset), []byte{0, s.kind, byte(len(s.name)), 0}, []byte(s.name))...)
		offset += len(bodies[i])
	}
	return cat(out, extra, eof, cat(bodies...))
}

func xls(t testing.TB, stream []byte) []byte { return build(t, strm{"Workbook", stream}) }

// cells makes a workbook of one sheet holding the records.
func cells(t testing.TB, extra []byte, records ...[]byte) []byte {
	return xls(t, book(extra, xsheet{name: "S", records: records}))
}

func at(row, col int) []byte { return u16(row, col, 0) }

func f64(v float64) []byte { return binary.LittleEndian.AppendUint64(nil, math.Float64bits(v)) }

func formula(row, col int, value []byte) []byte {
	return rec(recFormula, at(row, col), value, make([]byte, 6))
}

func special(kind, v byte) []byte { return []byte{kind, 0, v, 0, 0, 0, 0xFF, 0xFF} }

// --- PowerPoint ---

func atom(typ, instance int, data ...[]byte) []byte {
	d := cat(data...)
	return cat(u16(instance<<4, typ), u32(len(d)), d)
}

func box(typ, instance int, data ...[]byte) []byte {
	d := cat(data...)
	return cat(u16(instance<<4|0xF, typ), u32(len(d)), d)
}

func slidePersist(id, slideID int) []byte {
	return atom(rtSlidePersistAtom, 0, u32(id, 0, 0, slideID, 0))
}

func textChars(s string) []byte { return atom(rtTextChars, 0, wide(s)) }
func textBytes(s string) []byte { return atom(rtTextBytes, 0, []byte(s)) }

var header = atom(rtTextHeader, 0, u32(0))

// deck appends persist objects and user edits to a PowerPoint Document stream.
type deck struct {
	data    []byte
	pending map[int]int // persist objects of the next user edit
	last    int         // offset of the previous user edit
}

func (d *deck) object(id int, b []byte) {
	if d.pending == nil {
		d.pending = map[int]int{}
	}
	d.pending[id] = len(d.data)
	d.data = append(d.data, b...)
}

// commit writes the persist directory and the user edit, and returns the
// offset of the latter.
func (d *deck) commit(document int) int {
	var entries []byte
	for id := range 64 {
		if off, ok := d.pending[id]; ok {
			entries = append(entries, u32(id|1<<20, off)...)
		}
	}
	d.pending = nil
	dir := len(d.data)
	d.data = append(d.data, atom(rtPersistDirectory, 0, entries)...)
	edit := len(d.data)
	d.data = append(d.data, atom(rtUserEdit, 0, u32(0, 0, d.last, dir, document, 0, 0))...)
	d.last = edit
	return edit
}

func currentUser(token uint32, edit, version int) []byte {
	return atom(rtCurrentUser, 0, u32(20), binary.LittleEndian.AppendUint32(nil, token), u32(edit), u16(0, version), []byte{3, 0, 0, 0})
}

func pptFile(t testing.TB, data []byte, edit int) []byte {
	return build(t, strm{"PowerPoint Document", data}, strm{"Current User", currentUser(tokenPlain, edit, 0x3F4)})
}

// simpleDeck has a document (persist 1) with the given lists, and the objects
// from persist 2 on.
func simpleDeck(t testing.TB, lists []byte, objects ...[]byte) []byte {
	d := &deck{}
	d.object(1, box(rtDocument, 0, lists))
	for i, o := range objects {
		d.object(2+i, o)
	}
	edit := d.commit(1)
	return pptFile(t, d.data, edit)
}
