// Copyright (c) the go-richdoc authors.
// SPDX-License-Identifier: BSD-3-Clause

package msbinary

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// The text returned never exceeds MaxText, the newlines of Result.Text
// included, whatever the limit.
func TestTextNeverExceedsMaxText(t *testing.T) {
	var rows, mixed [][]byte
	for r := range 20 {
		rows = append(rows, rec(recLabelSST, at(r, 1), u32(0)))
		mixed = append(mixed, rec(recNumber, at(r, r%3), f64(1)), rec(recNumber, at(r, 5), f64(1)))
	}
	var list, shapes []byte
	list = append(list, slidePersist(2, 256)...)
	list = append(list, header...)
	for range 5 {
		list = append(list, textBytes("ab")...)
		list = append(list, textBytes("")...)
		shapes = append(shapes, atom(rtOutlineTextRef, 0, u32(0))...)
		shapes = append(shapes, textBytes("c")...)
	}
	files := map[string][]byte{
		"empty cells in column 1": cells(t, sst(xstr("")), rows...),
		"mixed columns":           cells(t, nil, mixed...),
		"word":                    newWord([]int{4, 4}, piece{"abc\rdef\r", true}).file(t),
		// Nothing is trimmed, so the newlines alone pass the character count.
		"word, two parts": newWord([]int{3, 3}, piece{"abcdef", true}).file(t),
		"powerpoint":      simpleDeck(t, box(rtSlideListText, 0, list), box(rtSlide, 0, shapes)),
	}
	for name, file := range files {
		full := len(must(t, file).Text())
		parsed := 0
		for limit := 1; limit <= 2*full+64; limit++ {
			res, err := parse(file, Limits{MaxText: limit})
			if err != nil {
				if !errors.Is(err, ErrLimit) {
					t.Fatalf("%s: MaxText %d: %v", name, limit, err)
				}
				continue
			}
			parsed++
			if n := len(res.Text()); n > limit {
				t.Fatalf("%s: MaxText %d returned %d bytes", name, limit, n)
			}
		}
		if parsed == 0 {
			t.Errorf("%s: no limit accepted the file", name)
		}
	}
}

// looks counts how often the context is looked at.
type looks struct {
	context.Context
	n int
}

func (l *looks) Err() error {
	l.n++
	return l.Context.Err()
}

// Sorting the cells of a sheet is the longest step after they are read: the
// context is looked at during it, and a cancellation is returned.
func TestExcelJoinLooksAtTheContext(t *testing.T) {
	const n = 200000
	reversed := func() []cell {
		c := make([]cell, n)
		for i := range c {
			c[i] = cell{row: (n - i) / 200, col: (n - i) % 200, text: "a"}
		}
		return c
	}
	ctx := &looks{Context: context.Background()}
	lim := Limits{}.orDefaults()
	text, err := join(&meter{ctx: ctx, lim: lim}, reversed())
	if err != nil || strings.Count(text, "a") != n {
		t.Fatalf("%d cells, %v", strings.Count(text, "a"), err)
	}
	// The join alone looks once in 65536 cells.
	if ctx.n <= 2*(n>>16+1) {
		t.Errorf("context looked at %d times", ctx.n)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range [][]cell{reversed(), {{text: "a"}}} {
		if _, err := join(&meter{ctx: cancelled, lim: lim}, c); !errors.Is(err, context.Canceled) {
			t.Errorf("%d cells: %v", len(c), err)
		}
	}

	// The sort is cut short, not carried to its end.
	c := reversed()
	if _, err := join(&meter{ctx: cancelled, lim: lim}, c); err == nil {
		t.Fatal("no error")
	}
	if slices.IsSortedFunc(c, func(a, b cell) int { return cmp.Or(cmp.Compare(a.row, b.row), cmp.Compare(a.col, b.col)) }) {
		t.Error("the cells were all sorted after the cancellation")
	}

	// What the sort saw is returned: its cells are not laid out, in part, as
	// if they were the sheet.
	column := reversed()
	for i := range column {
		column[i].row, column[i].col = n-i, 0
	}
	text, err = join(&meter{ctx: &once{Context: context.Background()}, lim: lim}, column)
	if !errors.Is(err, context.Canceled) || text != "" {
		t.Errorf("%d bytes, %v", len(text), err)
	}
}

// The characters of a Word part are gone through again after they are read:
// the context is looked at there too.
func TestWordTextLooksAtTheContext(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	text, err := wordText(&meter{ctx: cancelled}, []uint16{'a'})
	if !errors.Is(err, context.Canceled) || text != "" {
		t.Errorf("%q, %v", text, err)
	}
}

// The outline texts of a slide list are joined after its records are read: the
// context is looked at there too.
func TestSlideListJoinLooksAtTheContext(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	body := slices.Concat(slidePersist(2, 256), header, header)
	// One record already counted: reading these three does not look.
	m := &meter{ctx: cancelled, lim: Limits{}.orDefaults(), records: 1}
	list, err := slideList(m, body)
	if !errors.Is(err, context.Canceled) || list != nil {
		t.Errorf("%d slides, %v", len(list), err)
	}
}

// once reports a cancellation the first time it is looked at, and then nothing:
// only a caller that keeps what it saw returns it.
type once struct {
	context.Context
	looked bool
}

func (o *once) Err() error {
	if o.looked {
		return nil
	}
	o.looked = true
	return context.Canceled
}
