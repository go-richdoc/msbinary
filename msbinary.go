// Copyright (c) the go-richdoc authors.
// SPDX-License-Identifier: BSD-3-Clause

// Package msbinary reads the text of legacy Microsoft Office files: Word
// 97-2003 (.doc), Excel 97-2003 (.xls, BIFF8) and PowerPoint 97-2003 (.ppt).
//
// The format is detected from the streams of the compound file, never from a
// file name. Macros and embedded objects are never executed or followed. The
// input is treated as hostile: every offset and count is checked, every bound
// in [Limits] refuses, and an error never comes with partial text.
//
// The result is what the file stores, not what an application would display.
// In a Word file, text deleted under revision tracking and text formatted as
// hidden are returned with the rest. In a workbook, the cells of hidden sheets
// are returned and their [Part.Hidden] is set; hidden rows and columns are
// returned and not marked. Do not use the result to decide what a reader of
// the document can see. The README lists what is not read.
package msbinary

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/go-filesystems/cfb"
	"github.com/go-richdoc/richdoc"
)

// The errors of this package. Each error returned wraps one of them, except a
// context's own error.
var (
	ErrNotOffice          = errors.New("msbinary: not a legacy Office file")
	ErrEncrypted          = errors.New("msbinary: file is encrypted")
	ErrUnsupportedVersion = errors.New("msbinary: unsupported format version")
	ErrTruncated          = errors.New("msbinary: file is truncated or damaged")
	ErrLimit              = errors.New("msbinary: limit exceeded")
)

// Format is the application format of a file.
type Format int

// The formats read.
const (
	Word Format = iota + 1
	Excel
	PowerPoint
)

// String returns "doc", "xls" or "ppt".
func (f Format) String() string {
	switch f {
	case Word:
		return "doc"
	case Excel:
		return "xls"
	case PowerPoint:
		return "ppt"
	}
	return "unknown"
}

// PartKind says which part of a file a text comes from.
type PartKind int

// The part kinds. Body to HeaderTextBox are Word, Sheet is Excel, Slide and
// Notes are PowerPoint.
const (
	Body PartKind = iota + 1
	Footnote
	Header // headers and footers
	Comment
	Endnote
	TextBox
	HeaderTextBox
	Sheet
	Slide
	Notes
)

var kindNames = [...]string{"unknown", "body", "footnotes", "headers", "comments", "endnotes",
	"text boxes", "header text boxes", "sheet", "slide", "notes"}

// String names the kind.
func (k PartKind) String() string {
	if k < 0 || int(k) >= len(kindNames) {
		return kindNames[0]
	}
	return kindNames[k]
}

// Part is one run of text.
type Part struct {
	Kind PartKind
	// Name is the sheet name.
	Name string
	// Number is the 1-based sheet or slide number. Notes carry the number of
	// their slide, or 0 when they name none that is listed.
	Number int
	// Hidden says that a sheet is marked hidden or very hidden.
	Hidden bool
	// Text has lines separated by "\n". In a sheet, a line is a row with its
	// cells separated by "\t".
	Text string
}

// Result is the text of a file.
type Result struct {
	Format Format
	Parts  []Part
	// Skipped names the sheets that hold no cells to read: chart, macro and
	// Visual Basic sheets.
	Skipped []string
}

// Text returns the text of all parts, one after the other. Sheet names are
// included, on their own line before the cells.
func (r *Result) Text() string {
	var b strings.Builder
	for _, p := range r.Parts {
		for _, s := range [2]string{p.Name, p.Text} {
			if s != "" {
				b.WriteString(s)
				b.WriteByte('\n')
			}
		}
	}
	return b.String()
}

// Document returns the text as a richdoc document: a level-2 heading before
// each part but the Word body, a table for each sheet, a paragraph per line
// otherwise. Character formatting is not read.
//
// The document costs far more memory than the text, and a small file is enough:
// heap measured on arm64 reached 737 MiB for a presentation of 70,656 bytes.
// For one long run of rows or lines that are empty or nearly so, it holds about
// ninety bytes for each byte of text, about 1.4 GiB at the default
// [Limits.MaxText]; where the parts are many and tiny it holds more, 378 bytes
// with 1.6 million sheets of one cell. A part has a heading even when it has no
// text, about a hundred and ten bytes each; for a parsed file
// [Limits.MaxRecords] bounds their number. A sheet with sparse cells makes many
// empty table cells, about sixty-four bytes each, bounded by
// [Limits.MaxEmptyCells]. Parsing has a peak of its own, hundreds of megabytes
// for some files of tens of megabytes. Lower the limits, or use the parts
// directly, where memory is scarce.
func (r *Result) Document() *richdoc.Document {
	d := &richdoc.Document{}
	for _, p := range r.Parts {
		if p.Kind != Body {
			title := p.Name
			if title == "" {
				title = p.Kind.String()
				if p.Number > 0 {
					title = fmt.Sprintf("%s %d", title, p.Number)
				}
			}
			d.Blocks = append(d.Blocks, richdoc.Heading{Level: 2, Inlines: []richdoc.Inline{richdoc.Txt(title)}})
		}
		if p.Text == "" {
			continue
		}
		var table richdoc.Table
		for line := range strings.SplitSeq(p.Text, "\n") {
			switch {
			case p.Kind == Sheet:
				row := make([]richdoc.Cell, 0, strings.Count(line, "\t")+1)
				for c := range strings.SplitSeq(line, "\t") {
					// An empty cell holds nothing, not an empty text.
					var cell richdoc.Cell
					if c != "" {
						cell = richdoc.Td(richdoc.Txt(c))
					}
					row = append(row, cell)
				}
				table.Rows = append(table.Rows, row)
			case line != "":
				d.Blocks = append(d.Blocks, richdoc.Paragraph{Inlines: []richdoc.Inline{richdoc.Txt(line)}})
			}
		}
		if p.Kind == Sheet {
			d.Blocks = append(d.Blocks, table)
		}
	}
	return d
}

// Limits bounds the work done on one file. A zero field means its default.
type Limits struct {
	// MaxInput is the largest file accepted, and the largest stream read.
	// Default 64 MiB.
	MaxInput int64
	// MaxText is the most text returned, in bytes of UTF-8, as long as
	// [Result.Text] gives it, separators included. A PowerPoint text
	// is charged as stored, before its line ends are trimmed, and the shared
	// strings of a workbook may not be longer than this either. Default 16 MiB.
	MaxText int
	// MaxRecords is the most records, cells (the empty ones before and between
	// the cells of a row included), pieces and directory entries processed.
	// Default 8 Mi: an ordinary wide and sparse sheet has millions of empty
	// cells.
	MaxRecords int
	// MaxEmptyCells is the most empty cells that rows of a workbook may hold
	// before and between their cells, which also count as records. Each costs
	// [Result.Document] about sixty-four bytes. Default 6 Mi.
	MaxEmptyCells int
}

func (l Limits) orDefaults() Limits {
	if l.MaxInput <= 0 {
		l.MaxInput = 64 << 20
	}
	if l.MaxText <= 0 {
		l.MaxText = 16 << 20
	}
	if l.MaxRecords <= 0 {
		l.MaxRecords = 8 << 20
	}
	if l.MaxEmptyCells <= 0 {
		l.MaxEmptyCells = 6 << 20
	}
	return l
}

// meter is the running account of one parse.
type meter struct {
	ctx     context.Context
	lim     Limits
	records int
	text    int
	shared  int // bytes of shared strings
	empty   int // empty cells
}

// count counts n records or cells.
func (m *meter) count(n int) error {
	if n > m.lim.MaxRecords-m.records {
		return fmt.Errorf("%w: more than %d records", ErrLimit, m.lim.MaxRecords)
	}
	m.records += n
	return nil
}

// blank counts n empty cells, which are cells too.
func (m *meter) blank(n int) error {
	if n > m.lim.MaxEmptyCells-m.empty {
		return fmt.Errorf("%w: more than %d empty cells", ErrLimit, m.lim.MaxEmptyCells)
	}
	m.empty += n
	return m.count(n)
}

// tick counts one record and looks at the context now and then.
func (m *meter) tick() error {
	m.records++
	if m.records > m.lim.MaxRecords {
		return fmt.Errorf("%w: more than %d records", ErrLimit, m.lim.MaxRecords)
	}
	if m.records&255 == 1 {
		return m.ctx.Err()
	}
	return nil
}

// pulse looks at the context now and then in a loop over the characters of one
// text, which can be long.
func (m *meter) pulse(i int) error {
	if i&0xFFFF == 0 {
		return m.ctx.Err()
	}
	return nil
}

// spend counts n bytes of returned text.
func (m *meter) spend(n int) error {
	if n > m.lim.MaxText-m.text {
		return fmt.Errorf("%w: more than %d bytes of text", ErrLimit, m.lim.MaxText)
	}
	m.text += n
	return nil
}

func damaged(what string) error { return fmt.Errorf("%w: %s", ErrTruncated, what) }

var cfbMagic = []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}

// container opens the compound file and says what it holds. Only the streams
// of the root storage are looked at, so an embedded object is never taken for
// the document.
func container(r io.ReaderAt, size int64, lim Limits) (*cfb.File, Format, error) {
	if size > lim.MaxInput {
		return nil, 0, fmt.Errorf("%w: file of %d bytes", ErrLimit, size)
	}
	head := make([]byte, min(max(size, 0), 8))
	if _, err := r.ReadAt(head, 0); err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, fmt.Errorf("%w: %w", ErrTruncated, err)
	}
	if !bytes.Equal(head, cfbMagic) {
		switch {
		// A bare BIFF2, BIFF3 or BIFF4 stream: Excel before compound files.
		case len(head) >= 4 && head[0] == 0x09 && (head[1] == 0 || head[1] == 2 || head[1] == 4) &&
			(head[2] == 4 || head[2] == 6) && head[3] == 0:
			return nil, 0, fmt.Errorf("%w: BIFF4 or older", ErrUnsupportedVersion)
		case len(head) > 0 && bytes.HasPrefix(cfbMagic, head):
			return nil, 0, damaged("shorter than a compound file header")
		}
		return nil, 0, ErrNotOffice
	}
	f, err := cfb.Open(r, size)
	if err != nil {
		return nil, 0, cfbError(err)
	}
	has := func(name string) bool {
		e := f.Lookup(name)
		return e != nil && !e.IsDir()
	}
	switch {
	case has("EncryptedPackage") || has("EncryptionInfo"):
		return nil, 0, ErrEncrypted
	case has("WordDocument"):
		return f, Word, nil
	case has("Workbook"):
		return f, Excel, nil
	case has("Book"):
		return nil, 0, fmt.Errorf("%w: BIFF5 or older", ErrUnsupportedVersion)
	case has("PowerPoint Document"):
		return f, PowerPoint, nil
	}
	return nil, 0, fmt.Errorf("%w: no document stream", ErrNotOffice)
}

func cfbError(err error) error {
	if errors.Is(err, cfb.ErrLimit) {
		return fmt.Errorf("%w: %w", ErrLimit, err)
	}
	return fmt.Errorf("%w: %w", ErrTruncated, err)
}

// stream reads a whole stream of the root storage.
func stream(f *cfb.File, name string, lim Limits) ([]byte, error) {
	e := f.Lookup(name)
	if e == nil || e.IsDir() {
		return nil, damaged("no " + name + " stream")
	}
	b, err := f.ReadAll(e, lim.MaxInput)
	if err != nil {
		return nil, cfbError(err)
	}
	return b, nil
}

// Detect says which format the file is, from its streams. It does not read the
// document, so a nil error does not say that [Parse] will succeed.
func Detect(r io.ReaderAt, size int64) (Format, error) {
	_, format, err := container(r, size, Limits{}.orDefaults())
	return format, err
}

// Parse reads the text of the file of the given size.
func Parse(ctx context.Context, r io.ReaderAt, size int64, lim Limits) (*Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m := &meter{ctx: ctx, lim: lim.orDefaults()}
	f, format, err := container(r, size, m.lim)
	if err != nil {
		return nil, err
	}
	res := &Result{Format: format}
	switch format {
	case Word:
		err = readWord(m, f, res)
	case Excel:
		err = readExcel(m, f, res)
	default:
		err = readPowerPoint(m, f, res)
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}
