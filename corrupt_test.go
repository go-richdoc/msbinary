// Copyright (c) the go-richdoc authors.
// SPDX-License-Identifier: BSD-3-Clause

package msbinary

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"unicode/utf16"
)

// overstate rewrites the directory entry of the named stream so that it claims
// more bytes than its sector chain holds.
func overstate(t *testing.T, file []byte, name string) []byte {
	t.Helper()
	var enc []byte
	for _, u := range utf16.Encode([]rune(name)) {
		enc = append(enc, byte(u), byte(u>>8))
	}
	out := bytes.Clone(file)
	for off := 512; off+128 <= len(out); off += 128 {
		e := out[off : off+128]
		if bytes.HasPrefix(e, enc) && int(e[64]) == len(enc)+2 {
			copy(e[120:124], u32(1<<20))
			return out
		}
	}
	t.Fatalf("no directory entry for %s", name)
	return nil
}

func TestStreamShorterThanItsDirectoryEntry(t *testing.T) {
	for _, c := range []struct {
		name   string
		file   []byte
		stream string
	}{
		{"word", newWord([]int{3}, piece{text: "abc", ascii: true}).file(t), "WordDocument"},
		{"excel", cells(t, nil), "Workbook"},
		{"powerpoint", simpleDeck(t, nil), "PowerPoint Document"},
	} {
		t.Run(c.name, func(t *testing.T) {
			bad := overstate(t, c.file, c.stream)
			_, err := Parse(context.Background(), bytes.NewReader(bad), int64(len(bad)), Limits{})
			if !errors.Is(err, ErrTruncated) && !errors.Is(err, ErrLimit) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
