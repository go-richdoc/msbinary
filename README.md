# msbinary

Text of the legacy Office binary files: Word 97-2003 `.doc`, Excel 97-2003
`.xls` (BIFF8) and PowerPoint 97-2003 `.ppt`. Pure Go, read only, on the
compound file reader of
[go-filesystems/cfb](https://github.com/go-filesystems/cfb).

```go
res, err := msbinary.Parse(ctx, file, size, msbinary.Limits{})
if err != nil {
	return err
}
fmt.Println(res.Format)      // doc, xls or ppt
fmt.Println(res.Text())      // all the parts
for _, p := range res.Parts {
	fmt.Println(p.Kind, p.Number, p.Name, p.Text)
}
doc := res.Document()        // *richdoc.Document
```

The format is found from the streams of the root storage, never from the file
name. `Detect` does that alone.

## What is read

| format | parts | not read |
|---|---|---|
| Word | body, footnotes, headers and footers, comments, endnotes, text boxes, header text boxes, each apart | formatting; field codes (the field result is kept); embedded objects |
| Excel | one part per worksheet, with its name: strings, numbers, booleans, errors, cached formula results; cells separated by tabs, rows by newlines | comments, text boxes, headers and footers, chart text; chart and macro sheets are named in `Skipped` |
| PowerPoint | slide and notes text, as of the last save | headers and footers, comments, masters, embedded objects |

Things to know before comparing documents:

- **Word** text that is tracked as deleted, and hidden text, is included: both
  are character properties, which are not read. For the same reason a symbol
  inserted from a font (Insert Symbol) comes out as `(`, the placeholder
  stored in its place. A table row is not separated from the next one: its end
  is one more tab.
- **Excel** number formats are not applied. A date is its serial number, a
  percentage its fraction. A formula result is the one cached in the file,
  whatever wrote it; nothing is calculated. Hidden and very hidden sheets are
  returned, with `Part.Hidden` set; hidden rows and columns are returned
  unmarked.
- **PowerPoint** text of earlier edits, which the file still holds, is not
  reported: only what the persist directory of the last edit reaches. A date,
  time, slide number, header or footer field in a text comes out as its
  placeholder character (for example `*`), not as what the slide shows.
- `Document()` gives sheets as tables, so a sparse sheet gives many empty
  cells. Memory is described below.

## Errors

A failed `Parse` returns no result: there is no partial text.

| error | meaning |
|---|---|
| `ErrNotOffice` | not one of the three formats |
| `ErrEncrypted` | protected by a password (including the encrypted OOXML container) |
| `ErrUnsupportedVersion` | Word 6 or 95, Excel 5 or 95 (BIFF5) and older, PowerPoint 95 |
| `ErrTruncated` | cut or inconsistent |
| `ErrLimit` | a limit of `Limits` was reached |

## Bounds

| `Limits` field | default | bounds |
|---|---|---|
| `MaxInput` | 64 MiB | size of the file, and of each stream read |
| `MaxText` | 16 MiB | bytes of text, separators included; PowerPoint text as stored; Excel shared strings, used or not |
| `MaxRecords` | 8 Mi | records, cells (empty ones included), pieces and references followed |
| `MaxEmptyCells` | 6 Mi | empty cells before and between the cells of Excel rows |

The context is checked while reading, also inside one long text and while the
cells of a sheet are sorted and laid out. Offsets and
counts from the file are checked before use, and the chain of PowerPoint edits
can only go backwards. A file may refer to the same bytes more than once:

- **Word** pieces may name the same bytes, and nothing in the specification
  forbids it, so their text is returned each time. Every character read is
  charged to `MaxText`, however often its bytes are referenced.
- **PowerPoint** persist objects (document, slides, notes) that overlap, or are
  listed twice, are refused. Text referred to by slides through outline
  references is charged each time.
- **Excel** worksheets are each read up to where the next one begins, and a
  shared string is charged each time a cell names it.

Macros and embedded objects are never executed or followed.

## Memory

Both steps cost far more than the file or its text. The figures are heap,
measured on arm64; they are examples, not bounds.

`Parse` has a peak of its own: 878 MB for a 50 MB `.xls` of MulRk cells,
995 MB for a `.ppt` holding 66 MB of empty text headers.

`Document()` holds more than the parts, and a small file is enough: 737 MiB
for a 70,656-byte `.ppt`, about 434 MiB for a 348,672-byte `.xls`, 797 MB for a
56 KB `.doc`. Per byte of text it is about ninety bytes for one long run of rows
or lines that are empty or nearly so (about 1.4 GiB at the default `MaxText`),
and more where the parts are many and tiny: 378 bytes with 1.6 million one-cell
sheets. A part's heading alone is about 110 bytes, and an empty table cell about
64.

Where memory is scarce, lower `MaxInput`, `MaxText`, `MaxRecords` and
`MaxEmptyCells`, and use the parts rather than `Document()`.

## What was checked against the specification

The layouts follow [MS-DOC], [MS-XLS] and [MS-PPT]; the source files cite the
pages of learn.microsoft.com that were read. Not checked against such a page:
the Word control characters 0x07, 0x0B to 0x0E and 0x1E, the Excel records
FilePass, String, Label, LabelSst, Number, BoolErr and RString, and the error
code 0x2B (the BErr page does not list it). The specification does not say
plainly whether a formatting run or phonetic data cut by an Excel Continue
record starts with a flag byte; none is expected. LibreOffice writes runs that
way; phonetic data cut so has no witness.

## Testing

The tests build their files in memory, with the writer of `cfb`: no Office file
is in the repository. That only shows that the readers agree with the builders,
so a second test has LibreOffice write real `.doc`, `.xls` and `.ppt` files and
reads them back:

```sh
go test -tags looracle -run TestLibreOfficeOracle -v
```

It is not run by CI, and is skipped without LibreOffice (`$SOFFICE`, the macOS
application or `soffice` on the `PATH`). It passes with LibreOffice 25.8.2.2.

What no independent writer has checked: encrypted files, fast-saved Word files
with several pieces, PowerPoint files with several edits, and files written by
Microsoft Office itself.

`FuzzParse` fuzzes whole files and `FuzzStreams` the streams inside a sound
container.

## Licence

BSD-3-Clause.
