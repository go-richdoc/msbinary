// Copyright (c) the go-richdoc authors.
// SPDX-License-Identifier: BSD-3-Clause

package msbinary

// The layout below follows these pages of [MS-XLS], under
// https://learn.microsoft.com/en-us/openspecs/office_file_formats/ms-xls/ :
//
//	BoundSheet8                 b9ec509a-235d-424e-871d-f8e721106501
//	SST                         b6231b92-d32e-4626-badd-c3310a672bab
//	XLUnicodeRichExtendedString 173d9f51-e5d3-43da-8de2-be7f22e119b9
//	Continue                    999fae21-d3d9-42e8-8290-639782460c67
//	RkNumber                    04fa5340-122f-49db-93ea-00cc75501efc
//	MulRk                       d125fec1-fc58-4e11-8e87-762a762e0a3b
//	BErr                        91beb411-d175-4c4e-b65f-e3bfbc53064c
//
// as well as the record numbers, BOF, Formula and FormulaValue. The FilePass,
// String, Label, LabelSst, Number, BoolErr and RString layouts were not checked
// against their pages, and BErr does not list 0x2B (#GETTING_DATA).

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/go-filesystems/cfb"
)

const (
	recFormula    = 0x0006
	recEOF        = 0x000A
	recFilePass   = 0x002F
	recContinue   = 0x003C
	recBoundSheet = 0x0085
	recMulRk      = 0x00BD
	recRString    = 0x00D6
	recSST        = 0x00FC
	recLabelSST   = 0x00FD
	recNumber     = 0x0203
	recLabel      = 0x0204
	recBoolErr    = 0x0205
	recString     = 0x0207
	recArray      = 0x0221
	recTable      = 0x0236
	recRK         = 0x027E
	recShrFmla    = 0x04BC
	recBOF        = 0x0809

	biff8     = 0x0600
	lastCol   = 0xFF
	dtGlobals = 0x0005
)

var errorNames = map[byte]string{
	0x00: "#NULL!", 0x07: "#DIV/0!", 0x0F: "#VALUE!", 0x17: "#REF!",
	0x1D: "#NAME?", 0x24: "#NUM!", 0x2A: "#N/A", 0x2B: "#GETTING_DATA",
}

// biff walks the records of the Workbook stream.
type biff struct {
	m    *meter
	data []byte
	pos  int
}

func (b *biff) next() (uint16, []byte, error) {
	if err := b.m.tick(); err != nil {
		return 0, nil, err
	}
	if len(b.data)-b.pos < 4 {
		return 0, nil, damaged("record header past the end of the workbook")
	}
	typ, n := le16(b.data[b.pos:]), int(le16(b.data[b.pos+2:]))
	if len(b.data)-b.pos-4 < n {
		return 0, nil, damaged("record past the end of the workbook")
	}
	body := b.data[b.pos+4 : b.pos+4+n]
	b.pos += 4 + n
	return typ, body, nil
}

// continued returns a record's data with that of the Continue records after it.
func (b *biff) continued(first []byte) (*segments, error) {
	s := &segments{chunks: [][]byte{first}}
	for len(b.data)-b.pos >= 4 && le16(b.data[b.pos:]) == recContinue {
		_, body, err := b.next()
		if err != nil {
			return nil, err
		}
		s.chunks = append(s.chunks, body)
	}
	return s, nil
}

// segments reads data cut into a record and its continuations.
type segments struct {
	chunks [][]byte
	off    int // in chunks[0]
}

// more makes chunks[0] have something left to read.
func (s *segments) more() (crossed bool, err error) {
	for s.off >= len(s.chunks[0]) {
		if len(s.chunks) == 1 {
			return false, damaged("string past the end of its record")
		}
		s.chunks, s.off, crossed = s.chunks[1:], 0, true
	}
	return crossed, nil
}

func (s *segments) take(dst []byte) error {
	for len(dst) > 0 {
		if _, err := s.more(); err != nil {
			return err
		}
		n := copy(dst, s.chunks[0][s.off:])
		s.off += n
		dst = dst[n:]
	}
	return nil
}

// skip passes over formatting runs or phonetic data. Where a Continue record
// cuts them, it starts with their next byte: the byte that says how wide the
// characters are is only there when characters are cut. The specification does
// not say so in as many words. LibreOffice writes formatting runs cut this way
// (the oracle test has it do so); phonetic data cut so has no witness.
func (s *segments) skip(n int) error {
	for n > 0 {
		if _, err := s.more(); err != nil {
			return err
		}
		k := min(n, len(s.chunks[0])-s.off)
		s.off += k
		n -= k
	}
	return nil
}

// chars reads cch characters. Each continuation of the characters starts with
// a byte that says again how wide they are.
func (s *segments) chars(cch int, flags byte) (string, error) {
	units := make([]uint16, 0, cch)
	for len(units) < cch {
		crossed, err := s.more()
		if err != nil {
			return "", err
		}
		if crossed {
			flags = s.chunks[0][s.off]
			s.off++
			continue
		}
		c := s.chunks[0][s.off:]
		if flags&1 == 0 {
			units = append(units, uint16(c[0]))
			s.off++
			continue
		}
		if len(c) < 2 {
			return "", damaged("character split between records")
		}
		units = append(units, le16(c))
		s.off += 2
	}
	return string(utf16.Decode(units)), nil
}

// str reads an XLUnicodeRichExtendedString, of which XLUnicodeString is the
// case without formatting.
func (s *segments) str() (string, error) {
	var h [4]byte
	if err := s.take(h[:3]); err != nil {
		return "", err
	}
	cch, flags := int(le16(h[:])), h[2]
	runs, ext := 0, 0
	if flags&0x08 != 0 {
		if err := s.take(h[:2]); err != nil {
			return "", err
		}
		runs = int(le16(h[:]))
	}
	if flags&0x04 != 0 {
		if err := s.take(h[:4]); err != nil {
			return "", err
		}
		if ext = int(int32(le32(h[:]))); ext < 0 {
			return "", damaged("negative phonetic data size")
		}
	}
	text, err := s.chars(cch, flags)
	if err != nil {
		return "", err
	}
	// Two skips: the sum could overflow a 32-bit int.
	if err := s.skip(4 * runs); err != nil {
		return "", err
	}
	return text, s.skip(ext)
}

type boundSheet struct {
	offset uint32
	kind   byte
	hidden bool
	name   string
}

type cell struct {
	row, col int
	text     string
}

func readExcel(m *meter, f *cfb.File, res *Result) error {
	data, err := stream(f, "Workbook", m.lim)
	if err != nil {
		return err
	}
	b := &biff{m: m, data: data}
	sheets, sst, err := globals(b)
	if err != nil {
		return err
	}
	starts := make([]uint32, len(sheets))
	for i, sh := range sheets {
		starts[i] = sh.offset
	}
	slices.Sort(starts)
	seen := map[uint32]bool{}
	for i, sh := range sheets {
		if err := m.spend(len(sh.name) + 1); err != nil {
			return err
		}
		if sh.kind != 0 {
			res.Skipped = append(res.Skipped, sh.name)
			continue
		}
		if seen[sh.offset] {
			return damaged("two sheets at one offset")
		}
		seen[sh.offset] = true
		if uint64(sh.offset) > uint64(len(data)) {
			return damaged("sheet outside the workbook")
		}
		// A substream ends where the next one starts, so that no record is
		// read for two sheets.
		end := len(data)
		if next, _ := slices.BinarySearch(starts, sh.offset+1); next < len(starts) && uint64(starts[next]) < uint64(end) {
			end = int(starts[next])
		}
		b.data, b.pos = data[:end], int(sh.offset)
		text, err := sheet(b, sst)
		if err != nil {
			return err
		}
		res.Parts = append(res.Parts, Part{Kind: Sheet, Name: sh.name, Number: i + 1, Hidden: sh.hidden, Text: text})
	}
	return nil
}

func (b *biff) bof() (kind uint16, err error) {
	typ, body, err := b.next()
	switch {
	case err != nil:
		return 0, err
	case typ != recBOF || len(body) < 4:
		return 0, damaged("no BOF record")
	case le16(body) != biff8:
		return 0, fmt.Errorf("%w: not BIFF8", ErrUnsupportedVersion)
	}
	return le16(body[2:]), nil
}

// globals reads the workbook substream: the sheet list and the shared strings.
func globals(b *biff) (sheets []boundSheet, sst []string, err error) {
	kind, err := b.bof()
	if err != nil {
		return nil, nil, err
	}
	if kind != dtGlobals {
		return nil, nil, damaged("no workbook globals")
	}
	for {
		typ, body, err := b.next()
		if err != nil {
			return nil, nil, err
		}
		switch typ {
		case recEOF:
			return sheets, sst, nil
		case recFilePass:
			return nil, nil, ErrEncrypted
		case recBoundSheet:
			if len(body) < 8 {
				return nil, nil, damaged("short BoundSheet8")
			}
			s := &segments{chunks: [][]byte{body}, off: 8}
			name, err := s.chars(int(body[6]), body[7])
			if err != nil {
				return nil, nil, err
			}
			sheets = append(sheets, boundSheet{offset: le32(body), kind: body[5], hidden: body[4]&3 != 0, name: flat(name)})
		case recSST:
			if sst, err = sharedStrings(b, body); err != nil {
				return nil, nil, err
			}
		}
	}
}

func sharedStrings(b *biff, body []byte) ([]string, error) {
	s, err := b.continued(body)
	if err != nil {
		return nil, err
	}
	var h [8]byte
	if err := s.take(h[:]); err != nil {
		return nil, err
	}
	n := int32(le32(h[4:]))
	if n < 0 {
		return nil, damaged("negative string count")
	}
	// n is not trusted for allocation: each string consumes data.
	var sst []string
	for range n {
		if err := b.m.tick(); err != nil {
			return nil, err
		}
		text, err := s.str()
		if err != nil {
			return nil, err
		}
		text = flat(text)
		// They are all held at once, whether a cell uses them or not.
		if b.m.shared += len(text); b.m.shared > b.m.lim.MaxText {
			return nil, fmt.Errorf("%w: more than %d bytes of shared strings", ErrLimit, b.m.lim.MaxText)
		}
		sst = append(sst, text)
	}
	return sst, nil
}

var flattener = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ")

// flat keeps a cell on one line and in one column.
func flat(s string) string { return flattener.Replace(s) }

func number(v float64) string { return strconv.FormatFloat(v, 'g', 15, 64) }

func rk(v uint32) string {
	var f float64
	if v&2 != 0 {
		f = float64(int32(v) >> 2)
	} else {
		f = math.Float64frombits(uint64(v&^3) << 32)
	}
	if v&1 != 0 {
		f /= 100
	}
	return number(f)
}

func boolErr(value byte, isError bool) (string, error) {
	if !isError {
		if value != 0 {
			return "TRUE", nil
		}
		return "FALSE", nil
	}
	name, ok := errorNames[value]
	if !ok {
		return "", damaged("unknown error value")
	}
	return name, nil
}

// sheet reads the cells of the sheet substream at b.pos.
func sheet(b *biff, sst []string) (string, error) {
	if _, err := b.bof(); err != nil {
		return "", err
	}
	var cells []cell
	var pending *cell // a formula whose text is in the String record to come
	add := func(row, col int, text string) error {
		if col > lastCol {
			return damaged("column out of range")
		}
		if err := b.m.tick(); err != nil {
			return err
		}
		if err := b.m.spend(len(text) + 1); err != nil {
			return err
		}
		cells = append(cells, cell{row, col, text})
		return nil
	}
	depth := 0 // substreams nested in this one, such as embedded charts
	for {
		typ, body, err := b.next()
		if err != nil {
			return "", err
		}
		switch {
		case typ == recBOF:
			depth++
			continue
		case typ == recEOF && depth > 0:
			depth--
			continue
		case depth > 0:
			continue
		}
		if pending != nil && typ != recString {
			if typ == recShrFmla || typ == recArray || typ == recTable || typ == recContinue {
				continue
			}
			return "", damaged("formula string is missing")
		}
		var row, col int
		if len(body) >= 6 {
			row, col = int(le16(body)), int(le16(body[2:]))
		}
		text, ok := "", true
		switch typ {
		case recEOF:
			return join(b.m, cells)
		case recString:
			if pending == nil {
				continue
			}
			s, err := b.continued(body)
			if err != nil {
				return "", err
			}
			if text, err = s.str(); err != nil {
				return "", err
			}
			row, col, pending = pending.row, pending.col, nil
			text = flat(text)
		case recNumber:
			if ok = len(body) >= 14; ok {
				text = number(math.Float64frombits(binary.LittleEndian.Uint64(body[6:])))
			}
		case recRK:
			if ok = len(body) >= 10; ok {
				text = rk(le32(body[6:]))
			}
		case recMulRk:
			// rw, colFirst, then 6 bytes per cell, then colLast.
			if len(body) < 12 || (len(body)-6)%6 != 0 || int(le16(body[len(body)-2:]))-col+1 != (len(body)-6)/6 {
				return "", damaged("bad MulRk")
			}
			for i := range (len(body) - 6) / 6 {
				if err := add(row, col+i, rk(le32(body[4+6*i+2:]))); err != nil {
					return "", err
				}
			}
			continue
		case recLabelSST:
			if ok = len(body) >= 10 && uint64(le32(body[6:])) < uint64(len(sst)); ok {
				text = sst[le32(body[6:])]
			}
		case recLabel, recRString:
			if ok = len(body) >= 6; ok {
				s, err := b.continued(body[6:])
				if err != nil {
					return "", err
				}
				if text, err = s.str(); err != nil {
					return "", err
				}
				text = flat(text)
			}
		case recBoolErr:
			if ok = len(body) >= 8; ok {
				if text, err = boolErr(body[6], body[7] != 0); err != nil {
					return "", err
				}
			}
		case recFormula:
			if ok = len(body) >= 20; !ok {
				break
			}
			v := body[6:14]
			if le16(v[6:]) != 0xFFFF {
				text = number(math.Float64frombits(binary.LittleEndian.Uint64(v)))
				break
			}
			switch v[0] {
			case 0:
				pending = &cell{row: row, col: col}
				continue
			case 1, 2:
				if text, err = boolErr(v[2], v[0] == 2); err != nil {
					return "", err
				}
			case 3: // blank string
				continue
			default:
				return "", damaged("unknown formula value")
			}
		default:
			continue
		}
		if !ok {
			return "", damaged("bad cell record")
		}
		if err := add(row, col, text); err != nil {
			return "", err
		}
	}
}

// join lays the cells out in rows. Of two records for one cell, the last wins.
func join(m *meter, cells []cell) (string, error) {
	// A sort cannot be left: once the context is done, every cell compares
	// equal, which ends it soon, and its result is dropped.
	var compared int
	var cancelled error
	slices.SortStableFunc(cells, func(a, b cell) int {
		if cancelled == nil {
			compared++
			cancelled = m.pulse(compared)
		}
		if cancelled != nil {
			return 0
		}
		return cmp.Or(cmp.Compare(a.row, b.row), cmp.Compare(a.col, b.col))
	})
	if cancelled != nil {
		return "", cancelled
	}
	var out strings.Builder
	row, col := -1, 0
	for i, c := range cells {
		if err := m.pulse(i); err != nil {
			return "", err
		}
		if i+1 < len(cells) && cells[i+1].row == c.row && cells[i+1].col == c.col {
			continue
		}
		empty := c.col - col - 1 // cells between the one before and this one
		tabs := c.col - col
		separators := tabs
		if c.row != row {
			// The newline before the row; that of the first row stands for the
			// one [Result.Text] puts after the sheet.
			if row >= 0 {
				out.WriteByte('\n')
			}
			row, empty, tabs, separators = c.row, c.col, c.col, c.col+1
		}
		if err := m.blank(empty); err != nil {
			return "", err
		}
		// The first separator of a cell was paid for with it.
		if err := m.spend(max(separators-1, 0)); err != nil {
			return "", err
		}
		out.WriteString(strings.Repeat("\t", tabs))
		out.WriteString(c.text)
		col = c.col
	}
	return out.String(), nil
}
