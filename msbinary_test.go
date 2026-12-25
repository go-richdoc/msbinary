// Copyright (c) the go-richdoc authors.
// SPDX-License-Identifier: BSD-3-Clause

package msbinary

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/go-filesystems/cfb"
	"github.com/go-richdoc/richdoc"
)

type brokenReader struct{}

func (brokenReader) ReadAt([]byte, int64) (int, error) { return 0, io.ErrClosedPipe }

// lateContext is cancelled after its first answers.
type lateContext struct {
	context.Context
	answers int
}

func (c *lateContext) Err() error {
	c.answers--
	if c.answers < 0 {
		return context.Canceled
	}
	return nil
}

func TestDetect(t *testing.T) {
	for _, c := range []struct {
		file   []byte
		format Format
		err    error
	}{
		{file: build(t, strm{"WordDocument", nil}), format: Word},
		{file: build(t, strm{"Workbook", nil}), format: Excel},
		{file: build(t, strm{"workbook", nil}, strm{"Book", nil}), format: Excel},
		{file: build(t, strm{"PowerPoint Document", nil}), format: PowerPoint},
		{file: build(t, strm{"Book", nil}), err: ErrUnsupportedVersion},
		{file: build(t, strm{"EncryptionInfo", nil}), err: ErrEncrypted},
		{file: build(t, strm{"EncryptedPackage", nil}), err: ErrEncrypted},
		{file: build(t, strm{"Other", nil}), err: ErrNotOffice},
		// An embedded object is not the document.
		{file: build(t, strm{"ObjectPool/WordDocument", nil}), err: ErrNotOffice},
		{file: nil, err: ErrNotOffice},
		{file: []byte("PK\x03\x04 a zip file"), err: ErrNotOffice},
		{file: []byte{9, 0, 4, 0, 0, 0}, err: ErrUnsupportedVersion},
		{file: []byte{9, 4, 6, 0, 0, 0}, err: ErrUnsupportedVersion},
		{file: cfbMagic[:5], err: ErrTruncated},
		{file: cat(cfbMagic, make([]byte, 100)), err: ErrTruncated},
	} {
		var got Format
		err := guarded(func() (err error) {
			got, err = Detect(bytes.NewReader(c.file), int64(len(c.file)))
			return err
		})
		if got != c.format || !errors.Is(err, c.err) {
			t.Errorf("Detect(%.12x) = %v, %v; want %v, %v", c.file, got, err, c.format, c.err)
		}
	}
	if _, err := Detect(brokenReader{}, 100); !errors.Is(err, ErrTruncated) || !errors.Is(err, io.ErrClosedPipe) {
		t.Error(err)
	}
}

func TestParseRefusals(t *testing.T) {
	file := newWord(nil, piece{"text", true}).file(t)
	refused(t, file, Limits{MaxInput: 100}, ErrLimit, "file of")
	refused(t, []byte("nothing"), Limits{}, ErrNotOffice)
	// A file cut anywhere gives an error and nothing else.
	for n := 256; n < len(file)-512; n += 256 {
		refused(t, file[:n], Limits{}, ErrTruncated)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// A context that is already done is answered before the file is looked at.
	for _, f := range [][]byte{file, []byte("nothing")} {
		if _, err := parseCtx(ctx, f, Limits{}); !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}
	late := &lateContext{Context: context.Background(), answers: 1}
	if res, err := parseCtx(late, file, Limits{}); !errors.Is(err, context.Canceled) || res != nil {
		t.Error(res, err)
	}
}

func TestStreamErrors(t *testing.T) {
	if err := cfbError(cfb.ErrLimit); !errors.Is(err, ErrLimit) || !errors.Is(err, cfb.ErrLimit) {
		t.Error(err)
	}
	file := build(t, strm{"WordDocument", []byte("12345")}, strm{"0Table/inner", nil})
	f, err := cfb.Open(bytes.NewReader(file), int64(len(file)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream(f, "WordDocument", Limits{MaxInput: 1}); !errors.Is(err, ErrLimit) {
		t.Error(err)
	}
	for _, name := range []string{"0Table", "1Table"} {
		err := guarded(func() error {
			_, err := stream(f, name, Limits{}.orDefaults())
			return err
		})
		if !errors.Is(err, ErrTruncated) {
			t.Error(err)
		}
	}
}

func TestNames(t *testing.T) {
	var got []string
	err := guarded(func() error {
		got = []string{Word.String(), Excel.String(), PowerPoint.String(), Format(0).String(),
			Body.String(), Notes.String(), PartKind(-1).String(), PartKind(99).String()}
		return nil
	})
	want := []string{"doc", "xls", "ppt", "unknown", "body", "notes", "unknown", "unknown"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%q %v", got, err)
	}
}

func TestTextAndDocument(t *testing.T) {
	r := &Result{Parts: []Part{
		{Kind: Body, Text: "one\n\ntwo"},
		{Kind: Footnote, Text: "note"},
		{Kind: Sheet, Name: "Data", Number: 1, Text: "a\tb\nc"},
		{Kind: Sheet, Name: "Empty", Number: 2},
		{Kind: Notes, Number: 3, Text: "said"},
	}}
	if want := "one\n\ntwo\nnote\nData\na\tb\nc\nEmpty\nsaid\n"; r.Text() != want {
		t.Errorf("%q", r.Text())
	}
	para := func(s string) richdoc.Block {
		return richdoc.Paragraph{Inlines: []richdoc.Inline{richdoc.Txt(s)}}
	}
	head := func(s string) richdoc.Block {
		return richdoc.Heading{Level: 2, Inlines: []richdoc.Inline{richdoc.Txt(s)}}
	}
	want := []richdoc.Block{
		para("one"), para("two"), head("footnotes"), para("note"), head("Data"),
		richdoc.Table{Rows: [][]richdoc.Cell{
			{richdoc.Td(richdoc.Txt("a")), richdoc.Td(richdoc.Txt("b"))},
			{richdoc.Td(richdoc.Txt("c"))},
		}},
		head("Empty"), head("notes 3"), para("said"),
	}
	if got := r.Document().Blocks; !reflect.DeepEqual(got, want) {
		t.Errorf("%#v", got)
	}
}

func TestWord(t *testing.T) {
	w := newWord([]int{23, 3, 3, 2, 2, 2, 2},
		piece{"H\xe9llo \x93w\x94\r", true},
		piece{"a\x07b\x1ec\x1f\x01d\x0be\x0cf\r", false},
		piece{"fn\rhd\rc\rn\rt\rh\r", true},
	)
	res := must(t, w.file(t))
	want := []Part{
		{Kind: Body, Text: "Héllo “w”\na\tb-cd\ne\nf"},
		{Kind: Footnote, Text: "fn"},
		{Kind: Header, Text: "hd"},
		{Kind: Comment, Text: "c"},
		{Kind: Endnote, Text: "n"},
		{Kind: TextBox, Text: "t"},
		{Kind: HeaderTextBox, Text: "h"},
	}
	if res.Format != Word || !reflect.DeepEqual(res.Parts, want) {
		t.Errorf("%+v", res.Parts)
	}
}

func TestWordFields(t *testing.T) {
	w := newWord(nil, piece{"a \x13 PAGE \x13 QUOTE x\x14 y\x15 \x14 7\x15 b \x13 XE \x15c \x13 IF \x14yes \x13 R \x14z\x15\x15.", false})
	res := must(t, w.file(t))
	if got := res.Parts[0].Text; got != "a  7 b c yes z." {
		t.Errorf("%q", got)
	}
	for s, says := range map[string]string{
		"\x14": "without a field", "a\x15": "without a field",
		"\x13open": "unclosed field", "\x13 \x14 result": "unclosed field",
	} {
		refused(t, newWord(nil, piece{s, true}).file(t), Limits{}, ErrTruncated, says)
	}
}

func TestWordTableStreamAndPrc(t *testing.T) {
	w := newWord(nil, piece{"x", true})
	prc := cat([]byte{1}, u16(2), []byte{0, 0})
	clx := cat(prc, prc, w.table)
	le := u32(len(clx))
	copy(w.doc[422:], le)
	copy(w.doc[10:], u16(fWhichTblStm))
	file := build(t, strm{"WordDocument", w.doc}, strm{"1Table", clx})
	if got := must(t, file).Text(); got != "x\n" {
		t.Errorf("%q", got)
	}
	refused(t, file, Limits{MaxRecords: 1}, ErrLimit)
	refused(t, file, Limits{MaxRecords: 2}, ErrLimit)
	// The limit is met among the Prc entries, before the fault behind them.
	copy(w.doc[422:], u32(2*len(prc)+3))
	bad := build(t, strm{"WordDocument", w.doc}, strm{"1Table", cat(prc, prc, []byte{3, 0, 0})})
	refused(t, bad, Limits{MaxRecords: 1}, ErrLimit, "records")
	refused(t, bad, Limits{}, ErrTruncated, "no piece table")
}

func TestWordHostile(t *testing.T) {
	good := func() wordFile { return newWord(nil, piece{"one", true}, piece{"two", false}) }
	set := func(b []byte, at int, v []byte) { copy(b[at:], v) }
	// Offsets in the Clx: clxt, lcb (1), CPs (5, 9, 13), Pcds (17, 25).
	for name, c := range map[string]struct {
		edit func(w *wordFile)
		want error
		says string
	}{
		"no FIB":        {func(w *wordFile) { w.doc = w.doc[:31] }, ErrTruncated, "no FIB"},
		"short FIB":     {func(w *wordFile) { w.doc = w.doc[:400] }, ErrTruncated, "bad FIB"},
		"Word 6":        {func(w *wordFile) { set(w.doc, 0, u16(0xA5DC)) }, ErrUnsupportedVersion, "Word 6 or 95"},
		"old nFib":      {func(w *wordFile) { set(w.doc, 2, u16(0x00BF)) }, ErrUnsupportedVersion, "nFib 191"},
		"signature":     {func(w *wordFile) { set(w.doc, 0, u16(1)) }, ErrTruncated, "signature"},
		"encrypted":     {func(w *wordFile) { set(w.doc, 10, u16(fEncrypted)) }, ErrEncrypted, ""},
		"csw":           {func(w *wordFile) { set(w.doc, 32, u16(1)) }, ErrTruncated, "bad FIB"},
		"cslw":          {func(w *wordFile) { set(w.doc, 62, u16(1)) }, ErrTruncated, "bad FIB"},
		"cbRgFcLcb":     {func(w *wordFile) { set(w.doc, 152, u16(33)) }, ErrTruncated, "bad FIB"},
		"negative":      {func(w *wordFile) { set(w.doc, 80, u32(-1)) }, ErrTruncated, "negative character count"},
		"huge":          {func(w *wordFile) { set(w.doc, 76, u32(1<<30)) }, ErrLimit, "characters"},
		"huge sum":      {func(w *wordFile) { set(w.doc, 76, u32(1<<23, 1<<23, 1<<23)) }, ErrLimit, "characters"},
		"Clx outside":   {func(w *wordFile) { set(w.doc, 418, u32(-1)) }, ErrTruncated, "Clx outside"},
		"Prc outside":   {func(w *wordFile) { set(w.table, 0, []byte{1, 0xFF, 0xFF}) }, ErrTruncated, "Prc outside"},
		"no Pcdt":       {func(w *wordFile) { set(w.table, 0, []byte{3}) }, ErrTruncated, "no piece table"},
		"empty Clx":     {func(w *wordFile) { set(w.doc, 422, u32(0)) }, ErrTruncated, "no piece table"},
		"PlcPcd long":   {func(w *wordFile) { set(w.table, 1, u32(-1)) }, ErrTruncated, "bad piece table size"},
		"PlcPcd short":  {func(w *wordFile) { set(w.table, 1, u32(0)) }, ErrTruncated, "bad piece table size"},
		"PlcPcd size":   {func(w *wordFile) { set(w.table, 1, u32(27)) }, ErrTruncated, "bad piece table size"},
		"first CP":      {func(w *wordFile) { set(w.table, 5, u32(1)) }, ErrTruncated, "does not start at 0"},
		"CP order":      {func(w *wordFile) { set(w.table, 9, u32(0)) }, ErrTruncated, "not ascending"},
		"piece outside": {func(w *wordFile) { set(w.table, 19, u32(0x3FFFFFFF)) }, ErrTruncated, "piece outside"},
		"too short":     {func(w *wordFile) { set(w.doc, 76, u32(99)) }, ErrTruncated, "shorter than the document"},
		"no pieces": {func(w *wordFile) {
			set(w.table, 1, u32(4))
			set(w.table, 5, u32(0))
		}, ErrTruncated, "shorter than the document"},
	} {
		t.Run(name, func(t *testing.T) {
			w := good()
			c.edit(&w)
			refused(t, w.file(t), Limits{}, c.want, c.says)
		})
	}
	refused(t, build(t, strm{"WordDocument", good().doc}), Limits{}, ErrTruncated, "no 0Table stream")
	// Few characters, more bytes of UTF-8 than allowed.
	refused(t, newWord(nil, piece{"ééé", false}).file(t), Limits{MaxText: 5}, ErrLimit)
}

func TestExcel(t *testing.T) {
	// A shared string whose characters go on in a Continue record, first wide
	// then narrow, one rich, one with phonetic data and line breaks.
	table := cat(
		rec(recSST, u32(4, 4), u16(6), []byte{1}, wide("ab")),
		rec(recContinue, []byte{1}, wide("cd")),
		rec(recContinue, []byte{0}, []byte("ef"),
			u16(2), []byte{0x08}, u16(1), []byte("ri"), u32(0),
			u16(1), []byte{0x04}, u32(3), []byte("p"), []byte{1, 2}),
		rec(recContinue, []byte{3}, u16(3), []byte{0}, []byte("a\tb")),
	)
	chart := xsheet{name: "Chart", kind: 2}
	first := xsheet{name: "First", records: [][]byte{
		rec(recLabelSST, at(0, 0), u32(0)),
		rec(recLabelSST, at(0, 1), u32(1)),
		rec(recLabelSST, at(0, 2), u32(2)),
		rec(recLabelSST, at(0, 3), u32(3)),
		rec(recNumber, at(1, 0), f64(3.25)),
		rec(recRK, at(1, 1), u32(100<<2|2)),
		rec(recRK, at(1, 2), u32(-7<<2|3)),
		rec(recRK, at(1, 3), u32(int(0x3FF00000))),
		rec(recMulRk, u16(2, 1), u16(0), u32(1<<2|2), u16(0), u32(2<<2|2), u16(2)),
		rec(recLabel, at(3, 0), xstr("lab")),
		rec(recRString, at(3, 1), xstr("rich"), u16(0)),
		rec(recBoolErr, at(3, 2), []byte{1, 0}),
		rec(recBoolErr, at(3, 3), []byte{0, 0}),
		rec(recBoolErr, at(3, 4), []byte{7, 1}),
		formula(4, 0, f64(6)),
		formula(4, 1, special(0, 0)),
		rec(recShrFmla, []byte("x")),
		rec(recString, xstr("cached")),
		formula(4, 2, special(1, 1)),
		formula(4, 3, special(2, 0x2A)),
		formula(4, 4, special(3, 0)),
		rec(recString, xstr("stray")),
		bof(0x20), // an embedded chart
		rec(recNumber, at(9, 9), f64(1)),
		bof(0x20), eof,
		eof,
		rec(0x1234, []byte("ignored")),
		rec(recLabel, at(5, 2), xstr("replaced")),
		rec(recLabel, at(5, 2), xstr("kept")),
		rec(recLabel, at(5, 0), cat(u16(4), []byte{0}, []byte("sp"))),
		rec(recContinue, []byte{0}, []byte("an")),
	}}
	res := must(t, xls(t, book(table, first, chart, xsheet{name: "Last"})))
	want := []Part{
		{Kind: Sheet, Name: "First", Number: 1, Text: "abcdef\tri\tp\ta b\n" +
			"3.25\t100\t-0.07\t1\n\t1\t2\nlab\trich\tTRUE\tFALSE\t#DIV/0!\n" +
			"6\tcached\tTRUE\t#N/A\nspan\t\tkept"},
		{Kind: Sheet, Name: "Last", Number: 3},
	}
	if res.Format != Excel || !reflect.DeepEqual(res.Parts, want) || !reflect.DeepEqual(res.Skipped, []string{"Chart"}) {
		t.Errorf("%+v %q", res.Parts, res.Skipped)
	}
}

func TestExcelHostile(t *testing.T) {
	str := rec(recString, xstr("s"))
	for name, c := range map[string]struct {
		records [][]byte
		says    string
	}{
		"short Number":       {[][]byte{rec(recNumber, at(0, 0))}, "bad cell record"},
		"short RK":           {[][]byte{rec(recRK, at(0, 0))}, "bad cell record"},
		"short LabelSst":     {[][]byte{rec(recLabelSST, at(0, 0))}, "bad cell record"},
		"SST index":          {[][]byte{rec(recLabelSST, at(0, 0), u32(0))}, "bad cell record"},
		"short Label":        {[][]byte{rec(recLabel, []byte{0})}, "bad cell record"},
		"short string":       {[][]byte{rec(recLabel, at(0, 0), u16(9), []byte{0})}, "string past"},
		"short BoolErr":      {[][]byte{rec(recBoolErr, at(0, 0))}, "bad cell record"},
		"error value":        {[][]byte{rec(recBoolErr, at(0, 0), []byte{99, 1})}, "unknown error value"},
		"short Formula":      {[][]byte{rec(recFormula, at(0, 0))}, "bad cell record"},
		"formula error":      {[][]byte{formula(0, 0, special(2, 99))}, "unknown error value"},
		"formula kind":       {[][]byte{formula(0, 0, special(9, 0))}, "unknown formula value"},
		"no String":          {[][]byte{formula(0, 0, special(0, 0)), rec(recNumber, at(1, 0), f64(1))}, "formula string is missing"},
		"bad String":         {[][]byte{formula(0, 0, special(0, 0)), rec(recString, u16(9), []byte{0})}, "string past"},
		"short MulRk":        {[][]byte{rec(recMulRk, u16(0, 0))}, "bad MulRk"},
		"MulRk size":         {[][]byte{rec(recMulRk, make([]byte, 13))}, "bad MulRk"},
		"MulRk columns":      {[][]byte{rec(recMulRk, u16(0, 0), u16(0), u32(0), u16(5))}, "bad MulRk"},
		"MulRk column range": {[][]byte{rec(recMulRk, u16(0, 256), u16(0), u32(0), u16(256))}, "column out of range"},
		"column range":       {[][]byte{rec(recNumber, at(0, 256), f64(1))}, "column out of range"},
		"string column":      {[][]byte{formula(0, 256, special(0, 0)), str}, "column out of range"},
		"split character":    {[][]byte{rec(recLabel, at(0, 0), u16(1), []byte{1, 'a'})}, "character split"},
		"runs missing":       {[][]byte{rec(recLabel, at(0, 0), u16(0), []byte{8})}, "string past"},
		"runs cut":           {[][]byte{rec(recLabel, at(0, 0), u16(0), []byte{8}, u16(1))}, "string past"},
		"phonetic missing":   {[][]byte{rec(recLabel, at(0, 0), u16(0), []byte{4})}, "string past"},
		// Three of the four bytes of the size, all zero: read as a size of 0, the
		// string would be whole.
		"phonetic cut":      {[][]byte{rec(recLabel, at(0, 0), u16(0), []byte{4, 0, 0, 0})}, "string past"},
		"phonetic negative": {[][]byte{rec(recLabel, at(0, 0), u16(0), []byte{4}, u32(-1))}, "negative phonetic"},
		"phonetic huge":     {[][]byte{rec(recLabel, at(0, 0), u16(0), []byte{12}, u16(1), u32(0x7FFFFFFF), u32(0))}, "string past"},
	} {
		t.Run(name, func(t *testing.T) { refused(t, cells(t, nil, c.records...), Limits{}, ErrTruncated, c.says) })
	}

	one := book(nil, xsheet{name: "S"})
	cut := func(n int) []byte { return xls(t, one[:n]) }
	refused(t, cut(len(one)-2), Limits{}, ErrTruncated, "record header past")
	refused(t, cells(t, nil, []byte{1, 0, 9}), Limits{}, ErrTruncated, "record past the end")

	// The BOF of a sheet is held to the same version as that of the workbook.
	old := bytes.Clone(one)
	copy(old[len(old)-len(eof)-len(bof(0x10))+4:], u16(0x500))
	refused(t, xls(t, old), Limits{}, ErrUnsupportedVersion, "not BIFF8")

	for name, c := range map[string]struct {
		stream []byte
		want   error
		says   string
	}{
		"empty":            {nil, ErrTruncated, "record header past"},
		"no BOF":           {eof, ErrTruncated, "no BOF record"},
		"short BOF":        {rec(recBOF, u16(biff8)), ErrTruncated, "no BOF record"},
		"BIFF5":            {rec(recBOF, u16(0x500, 5)), ErrUnsupportedVersion, "not BIFF8"},
		"not globals":      {bof(0x10), ErrTruncated, "no workbook globals"},
		"no EOF":           {bof(dtGlobals), ErrTruncated, "record header past"},
		"record cut":       {cat(bof(dtGlobals), u16(1, 9)), ErrTruncated, "record past the end"},
		"FilePass":         {book(rec(recFilePass, u16(1))), ErrEncrypted, ""},
		"short BoundSheet": {book(rec(recBoundSheet, u32(0))), ErrTruncated, "short BoundSheet8"},
		"long sheet name":  {book(rec(recBoundSheet, u32(0), []byte{0, 0, 9, 0})), ErrTruncated, "string past"},
		"sheet outside":    {book(rec(recBoundSheet, u32(-1), []byte{0, 0, 0, 0})), ErrTruncated, "sheet outside"},
		"sheet at the end": {book(rec(recBoundSheet, u32(len(book(nil))+12), []byte{0, 0, 0, 0})), ErrTruncated, "record header past"},
		"sheet not BOF":    {book(rec(recBoundSheet, u32(len(book(nil))+8), []byte{0, 0, 0, 0})), ErrTruncated, "no BOF record"},
		"same offset": {book(cat(
			rec(recBoundSheet, u32(0), []byte{0, 0, 0, 0}),
			rec(recBoundSheet, u32(0), []byte{0, 0, 0, 0}))), ErrTruncated, "two sheets"},
		"short SST":      {book(rec(recSST, u32(1))), ErrTruncated, "string past"},
		"negative SST":   {book(rec(recSST, u32(0, -1))), ErrTruncated, "negative string count"},
		"SST count":      {book(rec(recSST, u32(0, 1<<30))), ErrTruncated, "string past"},
		"SST string cut": {book(rec(recSST, u32(1, 1), u16(3))), ErrTruncated, "string past"},
	} {
		t.Run(name, func(t *testing.T) { refused(t, xls(t, c.stream), Limits{}, c.want, c.says) })
	}
}

func TestExcelLimits(t *testing.T) {
	number := rec(recNumber, at(0, 0), f64(1))
	refused(t, cells(t, nil, number), Limits{MaxText: 1}, ErrLimit) // sheet name
	refused(t, cells(t, nil, number), Limits{MaxText: 3}, ErrLimit) // cell
	far := rec(recNumber, at(0, 255), f64(1))
	refused(t, cells(t, nil, far), Limits{MaxText: 100}, ErrLimit) // separators
	// Records: BOF, BoundSheet8, SST, one string, Continue, EOF, BOF, cell.
	file := cells(t, sst(xstr("a")), number, rec(recMulRk, u16(1, 0), u16(0), u32(0), u16(0)),
		rec(recLabel, at(2, 0), xstr("b")), rec(recContinue),
		formula(3, 0, special(0, 0)), rec(recString, xstr("c")), rec(recContinue))
	must(t, file)
	for n := 1; n < 17; n++ {
		refused(t, file, Limits{MaxRecords: n}, ErrLimit)
	}
	shared := cells(t, cat(sst(xstr("a")), rec(recContinue)))
	for n := 1; n < 7; n++ {
		refused(t, shared, Limits{MaxRecords: n}, ErrLimit)
	}
	// One long shared string used by many cells is paid for each time.
	long := sst(xstr(strings.Repeat("x", 4000)))
	use := rec(recLabelSST, at(0, 0), u32(0))
	refused(t, cells(t, long, bytes.Repeat(use, 1000)), Limits{MaxText: 1 << 20}, ErrLimit)

	// Each limit is met where it is, with something else waiting behind it.
	refused(t, cells(t, nil), Limits{MaxText: 1}, ErrLimit, "text") // name of an empty sheet
	refused(t, cells(t, nil, number), Limits{MaxRecords: 5, MaxText: 3}, ErrLimit, "records")
	short := rec(recSST, u32(0, 1<<30), xstr("a"), xstr("b"))
	refused(t, xls(t, book(short)), Limits{MaxRecords: 3}, ErrLimit, "records")
}

func TestPowerPoint(t *testing.T) {
	d := &deck{}
	d.object(3, box(rtSlide, 0, box(0x040C, 0, textChars("old slide one"))))
	d.object(9, box(rtSlide, 0, textChars("deleted slide")))
	d.object(1, box(rtDocument, 0, box(rtSlideListText, 0, slidePersist(3, 256), slidePersist(9, 260))))
	d.commit(1)

	// The second edit replaces slide one and the document, and drops slide 9.
	d.object(3, box(rtSlide, 0,
		box(0x040C, 0,
			atom(rtOutlineTextRef, 0, u32(1)),
			textChars("in a box\rsecond line\vthird\r"),
			textChars("\r"),
		),
		atom(0x0BC1, 0, []byte("other")),
	))
	d.object(4, box(rtSlide, 0))
	d.object(5, box(rtNotes, 0, atom(rtNotesAtom, 0, u32(256, 0)), textBytes("speaker \xe9")))
	d.object(6, box(rtNotes, 0, atom(rtNotesAtom, 0, u32(999, 0)), textBytes("orphan")))
	d.object(7, box(rtNotes, 0, atom(rtNotesAtom, 0, u32(999, 0))))
	d.object(8, box(rtNotes, 0, atom(rtNotesAtom, 0, u32(256, 0)), textBytes("more")))
	d.object(1, box(rtDocument, 0,
		box(rtSlideListText, 1, slidePersist(33, 1)), // masters
		box(rtSlideListText, 0,
			header, // before any slide
			slidePersist(3, 256), header, textChars("Title 📎"), header, textBytes("Body"), header,
			slidePersist(4, 257), header, textChars("only in the outline"),
		),
		box(rtSlideListText, 2, slidePersist(5, 300), slidePersist(6, 301), slidePersist(7, 302), slidePersist(8, 303)),
	))
	edit := d.commit(1)

	res := must(t, pptFile(t, d.data, edit))
	want := []Part{
		{Kind: Slide, Number: 1, Text: "Body\nin a box\nsecond line\nthird\nTitle 📎"},
		{Kind: Notes, Number: 1, Text: "speaker é"},
		{Kind: Notes, Number: 1, Text: "more"},
		{Kind: Slide, Number: 2, Text: "only in the outline"},
		{Kind: Notes, Text: "orphan"},
	}
	if res.Format != PowerPoint || !reflect.DeepEqual(res.Parts, want) {
		t.Errorf("%+v", res.Parts)
	}
}

func TestPowerPointHostile(t *testing.T) {
	list := func(records ...[]byte) []byte { return box(rtSlideListText, 0, records...) }
	one := list(slidePersist(2, 256))
	deep := textChars("x")
	for range maxDepth + 1 {
		deep = box(0x040C, 0, deep)
	}
	for name, c := range map[string]struct {
		lists   []byte
		objects [][]byte
		want    error
		says    string
	}{
		"short persist atom": {list(atom(rtSlidePersistAtom, 0, u32(2))), nil, ErrTruncated, "short SlidePersistAtom"},
		"headless text":      {list(slidePersist(2, 1), textChars("x")), nil, ErrTruncated, "without a header"},
		"odd text":           {list(slidePersist(2, 1), header, atom(rtTextChars, 0, []byte{1})), nil, ErrTruncated, "odd UTF-16"},
		"cut record":         {u16(0, 0), nil, ErrTruncated, "record header outside"},
		"long record":        {cat(u16(0, 0), u32(-1)), nil, ErrTruncated, "record longer"},
		"unknown persist":    {one, nil, ErrTruncated, "not in the directory"},
		"listed twice":       {list(slidePersist(2, 1), slidePersist(2, 2)), [][]byte{box(rtSlide, 0)}, ErrTruncated, "listed twice"},
		"not a slide":        {one, [][]byte{box(rtNotes, 0)}, ErrTruncated, "where 0x03EE belongs"},
		"not notes":          {box(rtSlideListText, 2, slidePersist(2, 1)), [][]byte{box(rtSlide, 0)}, ErrTruncated, "where 0x03F0 belongs"},
		"outline reference":  {one, [][]byte{box(rtSlide, 0, atom(rtOutlineTextRef, 0, u32(0)))}, ErrTruncated, "bad outline text reference"},
		"short reference":    {one, [][]byte{box(rtSlide, 0, atom(rtOutlineTextRef, 0))}, ErrTruncated, "bad outline text reference"},
		"short NotesAtom":    {one, [][]byte{box(rtSlide, 0, atom(rtNotesAtom, 0))}, ErrTruncated, "short NotesAtom"},
		"too deep":           {one, [][]byte{box(rtSlide, 0, deep)}, ErrLimit, "nested more than"},
		"short atom in notes": {box(rtSlideListText, 2, slidePersist(2, 1)),
			[][]byte{box(rtNotes, 0, atom(rtNotesAtom, 0))}, ErrTruncated, "short NotesAtom"},
	} {
		t.Run(name, func(t *testing.T) {
			refused(t, simpleDeck(t, c.lists, c.objects...), Limits{}, c.want, c.says)
		})
	}

	// The same outline text shown by many shapes is paid for each time.
	refs := bytes.Repeat(atom(rtOutlineTextRef, 0, u32(0)), 1000)
	file := simpleDeck(t, list(slidePersist(2, 1), header, textChars(strings.Repeat("x", 4000))), box(rtSlide, 0, refs))
	refused(t, file, Limits{MaxText: 1 << 20}, ErrLimit)

	small := simpleDeck(t, list(slidePersist(2, 1), header, textChars("abc")), box(rtSlide, 0, textChars("def")))
	must(t, small)
	refused(t, small, Limits{MaxText: 3}, ErrLimit)
	for n := 1; n < 10; n++ {
		refused(t, small, Limits{MaxRecords: n}, ErrLimit)
	}
}

func TestPowerPointEdits(t *testing.T) {
	d := &deck{}
	d.object(1, box(rtDocument, 0))
	edit := d.commit(1)
	must(t, pptFile(t, d.data, edit))

	docStream := strm{"PowerPoint Document", d.data}
	user := func(b []byte) []byte { return build(t, docStream, strm{"Current User", b}) }
	refused(t, build(t, docStream), Limits{}, ErrTruncated, "no Current User stream")
	refused(t, user(nil), Limits{}, ErrTruncated, "record header outside")
	refused(t, user(atom(rtUserEdit, 0)), Limits{}, ErrTruncated, "where 0x0FF6 belongs")
	refused(t, user(atom(rtCurrentUser, 0, u32(20))), Limits{}, ErrTruncated, "short CurrentUserAtom")
	refused(t, user(currentUser(tokenEncrypted, edit, 0x3F4)), Limits{}, ErrEncrypted)
	refused(t, user(currentUser(1, edit, 0x3F4)), Limits{}, ErrTruncated, "token")
	refused(t, user(currentUser(tokenPlain, edit, 0x3F3)), Limits{}, ErrUnsupportedVersion, "97-2003")
	refused(t, user(currentUser(tokenPlain, -1, 0x3F4)), Limits{}, ErrTruncated, "offset outside")
	refused(t, user(currentUser(tokenPlain, len(d.data), 0x3F4)), Limits{}, ErrTruncated, "record header outside")

	// Each stream below ends with one user edit at the offset given.
	dir := func(entries ...int) []byte { return atom(rtPersistDirectory, 0, u32(entries...)) }
	userEdit := func(last, dirAt, document int) []byte {
		return atom(rtUserEdit, 0, u32(0, 0, last, dirAt, document, 0, 0))
	}
	doc := box(rtDocument, 0) // at 0, 8 bytes
	for name, c := range map[string]struct {
		parts [][]byte // the last one is the current edit
		want  error
		says  string
	}{
		"not a user edit":  {[][]byte{doc}, ErrTruncated, "where 0x0FF5 belongs"},
		"encrypted":        {[][]byte{doc, atom(rtUserEdit, 0, make([]byte, 32))}, ErrEncrypted, ""},
		"edit size":        {[][]byte{doc, atom(rtUserEdit, 0, make([]byte, 12))}, ErrTruncated, "bad UserEditAtom size"},
		"no directory":     {[][]byte{doc, userEdit(0, 0, 1)}, ErrTruncated, "where 0x1772 belongs"},
		"cut directory":    {[][]byte{doc, atom(rtPersistDirectory, 0, u16(1)), userEdit(0, 8, 1)}, ErrTruncated, "bad persist directory"},
		"long entry":       {[][]byte{doc, dir(1|9<<20, 0), userEdit(0, 8, 1)}, ErrTruncated, "entry too long"},
		"no document":      {[][]byte{doc, dir(1|1<<20, 0), userEdit(0, 8, 2)}, ErrTruncated, "no document"},
		"document offset":  {[][]byte{doc, dir(1|1<<20, 999), userEdit(0, 8, 1)}, ErrTruncated, "offset outside"},
		"loop":             {[][]byte{doc, dir(), userEdit(16, 8, 1)}, ErrTruncated, "does not go backwards"},
		"forward":          {[][]byte{doc, dir(), userEdit(9999, 8, 1)}, ErrTruncated, "does not go backwards"},
		"previous missing": {[][]byte{doc, dir(), userEdit(8, 8, 1)}, ErrTruncated, "where 0x0FF5 belongs"},
	} {
		t.Run(name, func(t *testing.T) {
			data := cat(c.parts...)
			current := len(data) - len(c.parts[len(c.parts)-1])
			refused(t, pptFile(t, data, current), Limits{}, c.want, c.says)
		})
	}

	// The limit is met among the directory entries, before the fault behind them.
	data := cat(doc, dir(1|2<<20, 0, 0), userEdit(9999, 8, 1))
	current := len(data) - len(userEdit(0, 0, 0))
	refused(t, pptFile(t, data, current), Limits{MaxRecords: 3}, ErrLimit, "records")
}
