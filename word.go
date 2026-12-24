// Copyright (c) the go-richdoc authors.
// SPDX-License-Identifier: BSD-3-Clause

package msbinary

// The layout below follows [MS-DOC]: Fib, FibBase, FibRgLw97, FibRgFcLcb97,
// Clx, PlcPcd, Pcd and FcCompressed.

import (
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"

	"github.com/go-filesystems/cfb"
)

var (
	le16 = binary.LittleEndian.Uint16
	le32 = binary.LittleEndian.Uint32
)

const (
	fibSize = 426 // up to and including lcbClx

	fEncrypted   = 0x0100
	fWhichTblStm = 0x0200
)

// cp1252 holds the bytes of a compressed piece that do not stand for the code
// point of the same value (FcCompressed).
var cp1252 = map[byte]uint16{
	0x82: 0x201A, 0x83: 0x0192, 0x84: 0x201E, 0x85: 0x2026, 0x86: 0x2020, 0x87: 0x2021,
	0x88: 0x02C6, 0x89: 0x2030, 0x8A: 0x0160, 0x8B: 0x2039, 0x8C: 0x0152, 0x91: 0x2018,
	0x92: 0x2019, 0x93: 0x201C, 0x94: 0x201D, 0x95: 0x2022, 0x96: 0x2013, 0x97: 0x2014,
	0x98: 0x02DC, 0x99: 0x2122, 0x9A: 0x0161, 0x9B: 0x203A, 0x9C: 0x0153, 0x9F: 0x0178,
}

// wordParts lists the subdocuments in the order of their character positions,
// with the offset of their length in the FIB. The reserved count at offset 88
// is ignored, as FibRgLw97 requires.
var wordParts = [...]struct {
	kind PartKind
	at   int
}{
	{Body, 76}, {Footnote, 80}, {Header, 84},
	{Comment, 92}, {Endnote, 96}, {TextBox, 100}, {HeaderTextBox, 104},
}

func readWord(m *meter, f *cfb.File, res *Result) error {
	doc, err := stream(f, "WordDocument", m.lim)
	if err != nil {
		return err
	}
	if len(doc) < 32 {
		return damaged("no FIB")
	}
	switch ident, nFib := le16(doc), le16(doc[2:]); {
	case ident == 0xA5DC:
		return fmt.Errorf("%w: Word 6 or 95", ErrUnsupportedVersion)
	case ident != 0xA5EC:
		return damaged("bad FIB signature")
	case le16(doc[10:])&fEncrypted != 0:
		return ErrEncrypted
	case nFib < 0x00C0:
		return fmt.Errorf("%w: Word document of nFib %d", ErrUnsupportedVersion, nFib)
	}
	// csw, cslw and cbRgFcLcb fix where the fields read below are.
	if len(doc) < fibSize || le16(doc[32:]) != 0x0E || le16(doc[62:]) != 0x16 || le16(doc[152:]) < 34 {
		return damaged("bad FIB")
	}

	var counts [len(wordParts)]int
	total := 0
	for i, p := range wordParts {
		n := int32(le32(doc[p.at:]))
		if n < 0 {
			return damaged("negative character count")
		}
		// Every character becomes at most one unit of text, so this also
		// bounds what is built below.
		if int(n) > m.lim.MaxText-total {
			return fmt.Errorf("%w: more than %d characters", ErrLimit, m.lim.MaxText)
		}
		counts[i], total = int(n), total+int(n)
	}

	name := "0Table"
	if le16(doc[10:])&fWhichTblStm != 0 {
		name = "1Table"
	}
	table, err := stream(f, name, m.lim)
	if err != nil {
		return err
	}
	units, err := pieces(m, doc, table, total)
	if err != nil {
		return err
	}

	for i, p := range wordParts {
		u := units[:counts[i]]
		units = units[counts[i]:]
		text, err := wordText(u)
		if err != nil {
			return err
		}
		if text == "" {
			continue
		}
		if err := m.spend(len(text)); err != nil {
			return err
		}
		res.Parts = append(res.Parts, Part{Kind: p.kind, Text: text})
	}
	return nil
}

// pieces reads the first total characters of the document through the piece
// table of the Clx.
func pieces(m *meter, doc, table []byte, total int) ([]uint16, error) {
	fc, lcb := uint64(le32(doc[418:])), uint64(le32(doc[422:]))
	if fc+lcb > uint64(len(table)) {
		return nil, damaged("Clx outside the table stream")
	}
	clx := table[fc : fc+lcb]
	// Skip the Prc entries in front of the Pcdt.
	for len(clx) >= 3 && clx[0] == 1 {
		if err := m.tick(); err != nil {
			return nil, err
		}
		n := 3 + int(le16(clx[1:]))
		if n > len(clx) {
			return nil, damaged("Prc outside the Clx")
		}
		clx = clx[n:]
	}
	if len(clx) < 5 || clx[0] != 2 {
		return nil, damaged("no piece table")
	}
	size := uint64(le32(clx[1:]))
	if size > uint64(len(clx)-5) || size < 4 || (size-4)%12 != 0 {
		return nil, damaged("bad piece table size")
	}
	plc := clx[5 : 5+int(size)]
	n := (len(plc) - 4) / 12
	cps, pcds := plc[:4*(n+1)], plc[4*(n+1):]

	units := make([]uint16, 0, total)
	if le32(cps) != 0 {
		return nil, damaged("piece table does not start at 0")
	}
	for i := 0; i < n && len(units) < total; i++ {
		if err := m.tick(); err != nil {
			return nil, err
		}
		start, end := le32(cps[4*i:]), le32(cps[4*i+4:])
		if end <= start {
			return nil, damaged("piece table not ascending")
		}
		count := int(min(uint64(end-start), uint64(total-len(units))))
		raw := le32(pcds[8*i+2:])
		off, width := uint64(raw&0x3FFFFFFF), 2
		if raw&0x40000000 != 0 {
			off, width = off/2, 1
		}
		if off+uint64(count)*uint64(width) > uint64(len(doc)) {
			return nil, damaged("piece outside the WordDocument stream")
		}
		b := doc[int(off):]
		for j := range count {
			if width == 2 {
				units = append(units, le16(b[2*j:]))
			} else if u, ok := cp1252[b[j]]; ok {
				units = append(units, u)
			} else {
				units = append(units, uint16(b[j]))
			}
		}
	}
	if len(units) < total {
		return nil, damaged("piece table shorter than the document")
	}
	return units, nil
}

// wordText turns the characters of one subdocument into text. Of a field (0x13
// instructions 0x14 result 0x15, possibly nested) only the result is kept.
func wordText(u []uint16) (string, error) {
	var open []bool // one per open field: still in its instructions
	hidden := 0     // how many of them are
	out := make([]uint16, 0, len(u))
	for _, c := range u {
		switch c {
		case 0x13:
			open = append(open, true)
			hidden++
			continue
		case 0x14, 0x15:
			if len(open) == 0 {
				return "", damaged("field mark without a field")
			}
			if last := len(open) - 1; open[last] {
				open[last] = false
				hidden--
			}
			if c == 0x15 {
				open = open[:len(open)-1]
			}
			continue
		}
		if hidden > 0 {
			continue
		}
		switch {
		case c == 0x07: // cell and row end
			c = '\t'
		case c == 0x0B || c == 0x0C || c == 0x0D || c == 0x0E: // breaks and paragraph end
			c = '\n'
		case c == 0x1E: // non-breaking hyphen
			c = '-'
		case c < 0x20 && c != '\t': // pictures, note marks, optional hyphens
			continue
		}
		out = append(out, c)
	}
	if len(open) != 0 {
		return "", damaged("unclosed field")
	}
	return strings.TrimRight(string(utf16.Decode(out)), "\n"), nil
}
