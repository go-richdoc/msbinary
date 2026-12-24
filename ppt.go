// Copyright (c) the go-richdoc authors.
// SPDX-License-Identifier: BSD-3-Clause

package msbinary

// The layout below follows [MS-PPT]: PowerPoint Document Stream,
// CurrentUserAtom, UserEditAtom, PersistDirectoryAtom, PersistDirectoryEntry,
// SlideListWithTextContainer, NotesListWithTextContainer, SlidePersistAtom,
// NotesAtom, OutlineTextRefAtom and TextBytesAtom.

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/go-filesystems/cfb"
)

const (
	rtDocument         = 0x03E8
	rtSlide            = 0x03EE
	rtNotes            = 0x03F0
	rtNotesAtom        = 0x03F1
	rtSlidePersistAtom = 0x03F3
	rtOutlineTextRef   = 0x0F9E
	rtTextHeader       = 0x0F9F
	rtTextChars        = 0x0FA0
	rtTextBytes        = 0x0FA8
	rtSlideListText    = 0x0FF0
	rtUserEdit         = 0x0FF5
	rtCurrentUser      = 0x0FF6
	rtPersistDirectory = 0x1772

	tokenPlain     = 0xE391C05F
	tokenEncrypted = 0xF3D1C4DF

	maxDepth = 32
)

type record struct {
	container bool
	instance  uint16
	typ       uint16
	body      []byte
}

// recordAt reads the record at off and returns the offset that follows it.
func recordAt(m *meter, data []byte, off int) (record, int, error) {
	if err := m.tick(); err != nil {
		return record{}, 0, err
	}
	if off > len(data)-8 {
		return record{}, 0, damaged("record header outside its stream or container")
	}
	v, n := le16(data[off:]), uint64(le32(data[off+4:]))
	if n > uint64(len(data)-off-8) {
		return record{}, 0, damaged("record longer than its stream or container")
	}
	end := off + 8 + int(n)
	return record{container: v&0xF == 0xF, instance: v >> 4, typ: le16(data[off+2:]), body: data[off+8 : end]}, end, nil
}

// expect reads the record of the given type at off.
func expect(m *meter, data []byte, off uint32, typ uint16) (record, error) {
	if uint64(off) > uint64(len(data)) {
		return record{}, damaged("offset outside the stream")
	}
	r, _, err := recordAt(m, data, int(off))
	if err == nil && r.typ != typ {
		err = damaged(fmt.Sprintf("record 0x%04X where 0x%04X belongs", r.typ, typ))
	}
	return r, err
}

// children calls f for each record of a container body.
func children(m *meter, body []byte, f func(record) error) error {
	for off := 0; off < len(body); {
		r, next, err := recordAt(m, body, off)
		if err != nil {
			return err
		}
		if err := f(r); err != nil {
			return err
		}
		off = next
	}
	return nil
}

// persistDirectory follows the chain of user edits from the newest one and
// returns the offset of each persist object, and the identifier of the live
// document.
func persistDirectory(m *meter, data []byte, edit uint32) (map[uint32]uint32, uint32, error) {
	persist := map[uint32]uint32{}
	var document uint32
	for newest := true; ; newest = false {
		r, err := expect(m, data, edit, rtUserEdit)
		if err != nil {
			return nil, 0, err
		}
		if len(r.body) == 0x20 {
			return nil, 0, ErrEncrypted // it has encryptSessionPersistIdRef
		}
		if len(r.body) != 0x1C {
			return nil, 0, damaged("bad UserEditAtom size")
		}
		last := le32(r.body[8:])
		if newest {
			document = le32(r.body[16:])
		}
		dir, err := expect(m, data, le32(r.body[12:]), rtPersistDirectory)
		if err != nil {
			return nil, 0, err
		}
		for b := dir.body; len(b) > 0; {
			if len(b) < 4 {
				return nil, 0, damaged("bad persist directory")
			}
			head := le32(b)
			id, n := head&0xFFFFF, int(head>>20)
			b = b[4:]
			if n > len(b)/4 {
				return nil, 0, damaged("persist directory entry too long")
			}
			for i := range n {
				if err := m.tick(); err != nil {
					return nil, 0, err
				}
				// Newest first: an identifier already known has been
				// superseded.
				if _, ok := persist[id+uint32(i)]; !ok {
					persist[id+uint32(i)] = le32(b[4*i:])
				}
			}
			b = b[4*n:]
		}
		if last == 0 {
			return persist, document, nil
		}
		// Offsets only go down, so the chain cannot loop.
		if last >= edit {
			return nil, 0, damaged("user edit chain does not go backwards")
		}
		edit = last
	}
}

// listed is one slide or notes page of a list, with the outline texts that
// the list holds for it.
type listed struct {
	persistID, slideID uint32
	offset             uint32
	texts              []string
	used               []bool
}

func slideList(m *meter, body []byte) ([]*listed, error) {
	var list []*listed
	err := children(m, body, func(r record) error {
		if r.typ == rtSlidePersistAtom {
			if len(r.body) < 16 {
				return damaged("short SlidePersistAtom")
			}
			list = append(list, &listed{persistID: le32(r.body), slideID: le32(r.body[12:])})
			return nil
		}
		if len(list) == 0 {
			return nil
		}
		l := list[len(list)-1]
		switch r.typ {
		case rtTextHeader:
			l.texts = append(l.texts, "")
			l.used = append(l.used, false)
		case rtTextChars, rtTextBytes:
			if len(l.texts) == 0 {
				return damaged("text without a header")
			}
			text, err := pptText(m, r)
			if err != nil {
				return err
			}
			l.texts[len(l.texts)-1] = text
		}
		return nil
	})
	return list, err
}

var breaks = strings.NewReplacer("\r", "\n", "\v", "\n") // paragraph and line breaks

func pptText(m *meter, r record) (string, error) {
	var u []uint16
	if r.typ == rtTextBytes {
		u = make([]uint16, len(r.body))
		for i, c := range r.body {
			u[i] = uint16(c)
		}
	} else {
		if len(r.body)%2 != 0 {
			return "", damaged("odd UTF-16 text")
		}
		u = make([]uint16, len(r.body)/2)
		for i := range u {
			u[i] = le16(r.body[2*i:])
		}
	}
	text := strings.Trim(breaks.Replace(string(utf16.Decode(u))), "\n")
	return text, m.spend(len(text) + 1)
}

// page collects the text of the live slide or notes container of l, in the
// order of its shapes. It returns the slide identifier that a notes container
// names.
func page(m *meter, data []byte, l *listed, typ uint16) (string, uint32, error) {
	root, err := expect(m, data, l.offset, typ)
	if err != nil {
		return "", 0, err
	}
	var lines []string
	var notesOf uint32
	var walk func(body []byte, depth int) error
	walk = func(body []byte, depth int) error {
		return children(m, body, func(r record) error {
			switch {
			case r.container:
				if depth == maxDepth {
					return fmt.Errorf("%w: containers nested more than %d deep", ErrLimit, maxDepth)
				}
				return walk(r.body, depth+1)
			case r.typ == rtTextChars || r.typ == rtTextBytes:
				text, err := pptText(m, r)
				lines = append(lines, text)
				return err
			case r.typ == rtOutlineTextRef:
				if len(r.body) != 4 || uint64(le32(r.body)) >= uint64(len(l.texts)) {
					return damaged("bad outline text reference")
				}
				i := le32(r.body)
				l.used[i] = true
				lines = append(lines, l.texts[i])
				// Each use is paid again, so repeating one is bounded.
				return m.spend(len(l.texts[i]) + 1)
			case r.typ == rtNotesAtom:
				if len(r.body) < 4 {
					return damaged("short NotesAtom")
				}
				notesOf = le32(r.body)
			}
			return nil
		})
	}
	if err := walk(root.body, 0); err != nil {
		return "", 0, err
	}
	// Outline text that no shape refers to is still text of the slide.
	for i, text := range l.texts {
		if !l.used[i] {
			lines = append(lines, text)
		}
	}
	lines = slices.DeleteFunc(lines, func(s string) bool { return s == "" })
	return strings.Join(lines, "\n"), notesOf, nil
}

func readPowerPoint(m *meter, f *cfb.File, res *Result) error {
	user, err := stream(f, "Current User", m.lim)
	if err != nil {
		return err
	}
	cur, err := expect(m, user, 0, rtCurrentUser)
	if err != nil {
		return err
	}
	if len(cur.body) < 16 {
		return damaged("short CurrentUserAtom")
	}
	switch token := le32(cur.body[4:]); {
	case token == tokenEncrypted:
		return ErrEncrypted
	case token != tokenPlain:
		return damaged("bad CurrentUserAtom token")
	case le16(cur.body[14:]) != 0x03F4:
		return fmt.Errorf("%w: not a PowerPoint 97-2003 file", ErrUnsupportedVersion)
	}
	data, err := stream(f, "PowerPoint Document", m.lim)
	if err != nil {
		return err
	}
	persist, documentID, err := persistDirectory(m, data, le32(cur.body[8:]))
	if err != nil {
		return err
	}
	off, ok := persist[documentID]
	if !ok {
		return damaged("no document in the persist directory")
	}
	doc, err := expect(m, data, off, rtDocument)
	if err != nil {
		return err
	}
	var slides, notes []*listed
	err = children(m, doc.body, func(r record) error {
		if r.typ != rtSlideListText || (r.instance != 0 && r.instance != 2) {
			return nil // instance 1 lists the masters
		}
		list, err := slideList(m, r.body)
		if r.instance == 0 {
			slides = append(slides, list...)
		} else {
			notes = append(notes, list...)
		}
		return err
	})
	if err != nil {
		return err
	}

	// One object listed twice would be read, and returned, twice.
	seen := map[uint32]bool{}
	for _, l := range slices.Concat(slides, notes) {
		if l.offset, ok = persist[l.persistID]; !ok {
			return damaged("persist identifier not in the directory")
		}
		if seen[l.offset] {
			return damaged("persist object listed twice")
		}
		seen[l.offset] = true
	}

	noteText := map[uint32][]string{} // by slide identifier
	var order []uint32
	for _, l := range notes {
		text, of, err := page(m, data, l, rtNotes)
		if err != nil {
			return err
		}
		if _, ok := noteText[of]; !ok {
			order = append(order, of)
		}
		noteText[of] = append(noteText[of], text)
	}
	emit := func(number int, id uint32) {
		for _, text := range noteText[id] {
			if text != "" {
				res.Parts = append(res.Parts, Part{Kind: Notes, Number: number, Text: text})
			}
		}
		delete(noteText, id)
	}
	for i, l := range slides {
		text, _, err := page(m, data, l, rtSlide)
		if err != nil {
			return err
		}
		res.Parts = append(res.Parts, Part{Kind: Slide, Number: i + 1, Text: text})
		emit(i+1, l.slideID)
	}
	for _, id := range order {
		emit(0, id)
	}
	return nil
}
