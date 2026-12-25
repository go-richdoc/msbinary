// Copyright (c) the go-richdoc authors.
// SPDX-License-Identifier: BSD-3-Clause

//go:build looracle

package msbinary

// LibreOffice writes real Word, Excel and PowerPoint 97 files from the flat ODF
// sources below, and this package reads them back. It is the witness that the
// readers agree with something else than the builders of these tests.
//
//	go test -tags looracle -run TestLibreOfficeOracle -v

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func soffice(t *testing.T) string {
	for _, p := range []string{os.Getenv("SOFFICE"), "/Applications/LibreOffice.app/Contents/MacOS/soffice"} {
		if p != "" {
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	p, err := exec.LookPath("soffice")
	if err != nil {
		t.Skip("LibreOffice is not installed")
	}
	return p
}

var richText = strings.Repeat("ab", 2500)

// many returns distinct strings, enough of them, one long enough, that the
// shared string table has to be split over Continue records.
func many() []string {
	out := []string{strings.Repeat("long αβγ ", 2000) + "end", richText}
	for i := range 700 {
		out = append(out, fmt.Sprintf("item %d éàç", i), fmt.Sprintf("Ω%d 日本語のテキスト", i))
	}
	return out
}

func manySheet() string {
	var b strings.Builder
	b.WriteString(`<table:table table:name="Many">`)
	for _, s := range many() {
		if s == richText {
			// Every other letter bold: thousands of formatting runs, far more
			// than one record holds, so that a Continue record starts among them.
			s = strings.Repeat(`a<text:span text:style-name="B">b</text:span>`, len(richText)/2)
		}
		b.WriteString(`<table:table-row><table:table-cell office:value-type="string"><text:p>` + s + `</text:p></table:table-cell></table:table-row>`)
	}
	b.WriteString(`</table:table>`)
	return b.String()
}

const odfHead = `<?xml version="1.0" encoding="UTF-8"?>
<office:document office:version="1.3" office:mimetype="application/vnd.oasis.opendocument.%s"
 xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0"
 xmlns:of="urn:oasis:names:tc:opendocument:xmlns:of:1.2"
 xmlns:style="urn:oasis:names:tc:opendocument:xmlns:style:1.0"
 xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0"
 xmlns:table="urn:oasis:names:tc:opendocument:xmlns:table:1.0"
 xmlns:draw="urn:oasis:names:tc:opendocument:xmlns:drawing:1.0"
 xmlns:presentation="urn:oasis:names:tc:opendocument:xmlns:presentation:1.0"
 xmlns:fo="urn:oasis:names:tc:opendocument:xmlns:xsl-fo-compatible:1.0"
 xmlns:svg="urn:oasis:names:tc:opendocument:xmlns:svg-compatible:1.0">
`

func odf(kind, rest string) string {
	return strings.Replace(odfHead, "%s", kind, 1) + rest + "</office:document>\n"
}

var oracleText = odf("text", `<office:master-styles><style:master-page style:name="Standard" style:page-layout-name="pm"><style:header><text:p>Running header</text:p></style:header></style:master-page></office:master-styles>
<office:automatic-styles><style:page-layout style:name="pm"><style:page-layout-properties fo:page-width="21cm" fo:page-height="29.7cm" fo:margin="2cm"/><style:header-style><style:header-footer-properties fo:min-height="1cm"/></style:header-style></style:page-layout></office:automatic-styles>
<office:body><office:text>
<text:p>Plain ASCII paragraph.</text:p>
<text:p>Accents éàçœ, euro €, quotes “curly”.</text:p>
<text:p>Ελληνικά, кириллица, 日本語.</text:p>
<text:p>Before the note<text:note text:note-class="footnote"><text:note-citation>1</text:note-citation><text:note-body><text:p>The footnote body.</text:p></text:note-body></text:note> and after it.</text:p>
<text:p>Page <text:page-number text:select-page="current">1</text:page-number> field.</text:p>
<table:table table:name="T"><table:table-column table:number-columns-repeated="2"/><table:table-row><table:table-cell><text:p>cell one</text:p></table:table-cell><table:table-cell><text:p>cell two</text:p></table:table-cell></table:table-row></table:table>
</office:text></office:body>`)

var oracleSheet = odf("spreadsheet", `<office:automatic-styles><style:style style:name="B" style:family="text"><style:text-properties fo:font-weight="bold"/></style:style></office:automatic-styles><office:body><office:spreadsheet>`+manySheet()+`
<table:table table:name="First"><table:table-row>
<table:table-cell office:value-type="string"><text:p>shared text</text:p></table:table-cell>
<table:table-cell office:value-type="float" office:value="42"><text:p>42</text:p></table:table-cell>
<table:table-cell office:value-type="float" office:value="3.5"><text:p>3.5</text:p></table:table-cell>
</table:table-row><table:table-row>
<table:table-cell table:formula="of:=[.B1]*2" office:value-type="float" office:value="84"><text:p>84</text:p></table:table-cell>
<table:table-cell table:formula="of:=&quot;con&quot;&amp;&quot;cat&quot;"/>
<table:table-cell table:formula="of:=1=1" office:value-type="boolean" office:boolean-value="true"><text:p>TRUE</text:p></table:table-cell>
<table:table-cell table:formula="of:=1/0" office:value-type="float" office:value="0"><text:p>#DIV/0!</text:p></table:table-cell>
</table:table-row></table:table>
<table:table table:name="Ünïcode 日本"><table:table-row>
<table:table-cell office:value-type="string"><text:p>Ελληνικά 日本語</text:p></table:table-cell>
</table:table-row></table:table>
</office:spreadsheet></office:body>`)

func oracleSlide(name, title, notes string) string {
	return `<draw:page draw:name="` + name + `" draw:master-page-name="Default">
<draw:frame presentation:class="title" svg:x="2cm" svg:y="1cm" svg:width="20cm" svg:height="3cm"><draw:text-box><text:p>` + title + `</text:p></draw:text-box></draw:frame>
<draw:frame svg:x="2cm" svg:y="6cm" svg:width="20cm" svg:height="3cm"><draw:text-box><text:p>Free box on ` + name + `</text:p></draw:text-box></draw:frame>
<presentation:notes><draw:frame presentation:class="notes" svg:x="2cm" svg:y="14cm" svg:width="17cm" svg:height="10cm"><draw:text-box><text:p>` + notes + `</text:p></draw:text-box></draw:frame></presentation:notes>
</draw:page>`
}

var oracleSlides = odf("presentation", `<office:master-styles><style:master-page style:name="Default" style:page-layout-name="pm"/></office:master-styles>
<office:automatic-styles><style:page-layout style:name="pm"><style:page-layout-properties fo:page-width="28cm" fo:page-height="21cm"/></style:page-layout></office:automatic-styles>
<office:body><office:presentation>`+
	oracleSlide("one", "First title éà", "Notes of the first slide")+
	oracleSlide("two", "Second title 日本", "Notes of the second slide")+
	`</office:presentation></office:body>`)

func TestLibreOfficeOracle(t *testing.T) {
	bin := soffice(t)
	dir := t.TempDir()
	out, err := exec.Command(bin, "--version").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("witness: %s", bytes.TrimSpace(out))

	for _, c := range []struct {
		src, content, to, filter string
		format                   Format
		want                     map[PartKind][]string
		absent                   []string
	}{
		{"text.fodt", oracleText, "doc", "MS Word 97", Word, map[PartKind][]string{
			Body:     {"Plain ASCII paragraph.", "Accents éàçœ, euro €, quotes “curly”.", "Ελληνικά, кириллица, 日本語.", "Before the note", "and after it.", "field.", "cell one", "cell two"},
			Footnote: {"The footnote body."},
			Header:   {"Running header"},
		}, []string{"PAGE", "\x13", "\x14", "\x15"}},
		{"sheet.fods", oracleSheet, "xls", "MS Excel 97", Excel, map[PartKind][]string{
			Sheet: {"shared text", "42", "3.5", "84", "concat", "TRUE", "#DIV/0!", "Ελληνικά 日本語"},
		}, nil},
		{"slides.fodp", oracleSlides, "ppt", "MS PowerPoint 97", PowerPoint, map[PartKind][]string{
			Slide: {"First title éà", "Free box on one", "Second title 日本", "Free box on two"},
			Notes: {"Notes of the first slide", "Notes of the second slide"},
		}, nil},
	} {
		t.Run(c.to, func(t *testing.T) {
			src := filepath.Join(dir, c.src)
			if err := os.WriteFile(src, []byte(c.content), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, "--headless", "-env:UserInstallation=file://"+filepath.Join(dir, "profile"),
				"--convert-to", c.to+":"+c.filter, "--outdir", dir, src)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			file, err := os.ReadFile(strings.TrimSuffix(src, filepath.Ext(src)) + "." + c.to)
			if err != nil {
				t.Fatal(err)
			}
			res, err := Parse(ctx, bytes.NewReader(file), int64(len(file)), Limits{})
			if err != nil {
				t.Fatal(err)
			}
			if res.Format != c.format {
				t.Errorf("format %v", res.Format)
			}
			got := map[PartKind]string{}
			for _, p := range res.Parts {
				if p.Name == "Many" {
					if p.Text != strings.Join(many(), "\n") {
						t.Errorf("the shared strings differ, %d bytes", len(p.Text))
					}
					continue
				}
				t.Logf("part kind %v number %d name %q: %q", p.Kind, p.Number, p.Name, p.Text)
				got[p.Kind] += p.Text + "\n"
			}
			t.Logf("skipped: %q", res.Skipped)
			if c.format == Excel && (len(res.Parts) != 3 || res.Parts[0].Name != "Many") {
				t.Errorf("%d sheets", len(res.Parts))
			}
			for kind, wants := range c.want {
				for _, w := range wants {
					if !strings.Contains(got[kind], w) {
						t.Errorf("part kind %v lacks %q", kind, w)
					}
				}
			}
			for _, a := range c.absent {
				if strings.Contains(res.Text(), a) {
					t.Errorf("text holds %q", a)
				}
			}
		})
	}
}
