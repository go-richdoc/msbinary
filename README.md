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
  are character properties, which are not read. A table row is not separated
  from the next one: its end is one more tab.
- **Excel** number formats are not applied. A date is its serial number, a
  percentage its fraction. A formula result is the one cached in the file,
  whatever wrote it; nothing is calculated.
- **PowerPoint** text of earlier edits, which the file still holds, is not
  reported: only what the persist directory of the last edit reaches.
- `Document()` gives sheets as tables, so a sparse sheet gives many empty
  cells.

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
| `MaxText` | 16 MiB | bytes of text, separators included |
| `MaxRecords` | 4 Mi | records, pieces and references followed |

The context is checked while reading. Offsets and counts from the file are
checked before use, the chain of PowerPoint edits can only go backwards, and no
part of a file can be read through twice by being referenced twice. Macros and
embedded objects are never executed or followed.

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
