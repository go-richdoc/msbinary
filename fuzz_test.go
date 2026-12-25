// Copyright (c) the go-richdoc authors.
// SPDX-License-Identifier: BSD-3-Clause

package msbinary

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

var fuzzLimits = Limits{MaxInput: 1 << 22, MaxText: 1 << 20, MaxRecords: 1 << 16}

// check parses file and asserts what must hold whatever the bytes are: a typed
// error and no result, or a result within the limits.
func check(t *testing.T, file []byte) {
	t.Helper()
	res, err := Parse(context.Background(), bytes.NewReader(file), int64(len(file)), fuzzLimits)
	if err != nil {
		if res != nil {
			t.Fatalf("partial result with %v", err)
		}
		for _, want := range []error{ErrNotOffice, ErrEncrypted, ErrUnsupportedVersion, ErrTruncated, ErrLimit} {
			if errors.Is(err, want) {
				return
			}
		}
		t.Fatalf("untyped error %v", err)
	}
	n := 0
	for _, p := range res.Parts {
		n += len(p.Text)
	}
	if n > fuzzLimits.MaxText {
		t.Fatalf("%d bytes of text", n)
	}
	_ = res.Text()
	_ = res.Document()
}

// FuzzParse fuzzes whole files, so mostly the container and the detection.
func FuzzParse(f *testing.F) {
	f.Add(newWord([]int{3}, piece{text: "abc", ascii: true}).file(f))
	f.Add(cells(f, nil))
	f.Add(simpleDeck(f, nil))
	f.Fuzz(check)
}

// FuzzStreams puts fuzzed streams in a sound container, so that mutations
// reach the three readers.
func FuzzStreams(f *testing.F) {
	w := newWord([]int{3}, piece{text: "abc", ascii: true})
	f.Add(uint8(0), w.doc, w.table)
	f.Add(uint8(1), book(nil, xsheet{name: "S"}), []byte{})
	d := &deck{}
	d.object(1, box(rtDocument, 0, box(rtSlideListText, 0, slidePersist(2, 256), header, textBytes("abc"))))
	d.object(2, box(rtSlide, 0))
	edit := d.commit(1)
	f.Add(uint8(2), d.data, currentUser(tokenPlain, edit, 0x3F4))
	f.Fuzz(func(t *testing.T, kind uint8, main, aux []byte) {
		if len(main)+len(aux) > 1<<20 {
			t.Skip()
		}
		switch kind % 3 {
		case 0:
			check(t, build(t, strm{"WordDocument", main}, strm{"0Table", aux}, strm{"1Table", aux}))
		case 1:
			check(t, build(t, strm{"Workbook", main}))
		default:
			check(t, build(t, strm{"PowerPoint Document", main}, strm{"Current User", aux}))
		}
	})
}
