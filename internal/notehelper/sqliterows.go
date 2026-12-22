package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// A TABLE'S ROWS OUT OF A STORE HELD IN MEMORY ([foldStore]), read off the file
// format alone (sqlite.org/fileformat2.html), as agy-save folds one: the helper
// carries no database library. What is not of that form is refused, never
// guessed at.

// errStoreForm is a store whose pages are not laid out as SQLite lays them.
var errStoreForm = errors.New("the store is not laid out as SQLite lays one")

// storePages is a store by its pages, and those a walk has read: each is one
// tree's alone, so a second reading of it is a loop.
type storePages struct {
	data         []byte
	size, usable int
	read         map[int]bool
}

// tableRows is what columns hold in each row of table in store, in their order:
// an int64, a string, or nil for NULL and for any other kind.
func tableRows(store []byte, table string, columns ...string) ([][]any, error) {
	size, err := storePageSize(store)
	if err != nil {
		return nil, err
	}
	pages := storePages{data: store, size: size, usable: size - int(store[20]), read: map[int]bool{}}
	if pages.usable < 480 { // the format's own floor
		return nil, errStoreForm
	}
	root, sql := 0, ""
	if err = pages.rows(1, func(row []any) error { // type, name, tbl_name, rootpage, sql
		if len(row) == 5 && row[0] == "table" && row[1] == table {
			at, _ := row[3].(int64)
			root = int(at)
			sql, _ = row[4].(string)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if root == 0 {
		return nil, fmt.Errorf("the store holds no table %s", table)
	}
	names, places := tableColumns(sql), make([]int, len(columns))
	for i, column := range columns {
		if places[i] = slices.Index(names, column); places[i] < 0 {
			return nil, fmt.Errorf("the store's table %s has no column %s", table, column)
		}
	}
	var out [][]any
	err = pages.rows(root, func(row []any) error {
		picked := make([]any, len(places))
		for i, at := range places {
			if at < len(row) { // a row older than a column added since ends before it
				picked[i] = row[at]
			}
		}
		out = append(out, picked)
		return nil
	})
	return out, err
}

// tableColumns is the first word of each definition a CREATE TABLE lists, its
// columns' names in their order, then its constraints'.
func tableColumns(sql string) []string {
	_, list, _ := strings.Cut(sql, "(")
	var names []string
	depth, quoted, from := 0, false, 0
	for i, c := range list {
		switch {
		case c == '\'':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case c == ')' || c == ',' && depth == 0:
			if words := strings.Fields(list[from:i]); len(words) > 0 {
				names = append(names, strings.Trim(words[0], "\"`[]"))
			}
			if from = i + 1; c == ')' {
				return names
			}
		}
	}
	return names
}

// page is page n.
func (s storePages) page(n int) ([]byte, error) {
	if n < 1 || n > len(s.data)/s.size || s.read[n] {
		return nil, errStoreForm
	}
	s.read[n] = true
	return s.data[(n-1)*s.size:][:s.usable], nil
}

// rows gives row each row of the table whose tree stands at page root.
func (s storePages) rows(root int, row func([]any) error) error {
	const interior, leaf = 0x05, 0x0d
	page, err := s.page(root)
	if err != nil {
		return err
	}
	head := page
	if root == 1 {
		head = page[100:] // past the store's own header
	}
	kind, cells, places := head[0], int(binary.BigEndian.Uint16(head[3:])), head[8:]
	if kind == interior {
		places = head[12:]
	}
	if kind != interior && kind != leaf || 2*cells > len(places) {
		return errStoreForm
	}
	for i := range cells {
		at := int(binary.BigEndian.Uint16(places[2*i:]))
		if at+4 > len(page) {
			return errStoreForm
		}
		if kind == interior {
			if err = s.rows(int(binary.BigEndian.Uint32(page[at:])), row); err != nil {
				return err
			}
			continue
		}
		record, err := s.record(page[at:])
		if err != nil {
			return err
		}
		values, err := recordValues(record)
		if err != nil {
			return err
		}
		if err = row(values); err != nil {
			return err
		}
	}
	if kind == interior {
		return s.rows(int(binary.BigEndian.Uint32(head[8:])), row)
	}
	return nil
}

// record is the record of a leaf's cell, what its page has no room for read off
// its chain of overflow pages.
func (s storePages) record(cell []byte) ([]byte, error) {
	long, n := storeVarint(cell)
	_, id := storeVarint(cell[n:])
	if n == 0 || id == 0 || long > uint64(len(s.data)) {
		return nil, errStoreForm
	}
	cell = cell[n+id:]
	size, local := int(long), int(long) //nolint:gosec // no longer than the store
	if most := s.usable - 35; size > most {
		least := (s.usable-12)*32/255 - 23
		if local = least + (size-least)%(s.usable-4); local > most {
			local = least
		}
	}
	if local == size {
		if size > len(cell) {
			return nil, errStoreForm
		}
		return cell[:size], nil
	}
	if local+4 > len(cell) {
		return nil, errStoreForm
	}
	out := slices.Clone(cell[:local])
	for next := cell[local:]; len(out) < size; {
		page, err := s.page(int(binary.BigEndian.Uint32(next)))
		if err != nil {
			return nil, err
		}
		next = page
		out = append(out, page[4:][:min(size-len(out), len(page)-4)]...)
	}
	return out, nil
}

// recordValues is a record's values, a column each.
func recordValues(record []byte) ([]any, error) {
	long, n := storeVarint(record)
	if n == 0 || long < uint64(n) || long > uint64(len(record)) {
		return nil, errStoreForm
	}
	types, body := record[n:long], record[long:]
	var values []any
	for len(types) > 0 {
		kind, n := storeVarint(types)
		if n == 0 {
			return nil, errStoreForm
		}
		types = types[n:]
		size := uint64(0)
		switch {
		case kind >= 12:
			size = (kind - 12) / 2
		case kind == 5:
			size = 6
		case kind == 6 || kind == 7:
			size = 8
		case kind < 5:
			size = kind
		}
		if size > uint64(len(body)) {
			return nil, errStoreForm
		}
		held := body[:size]
		body = body[size:]
		switch {
		case kind >= 1 && kind <= 6:
			v := int64(int8(held[0])) //nolint:gosec // the sign is the first byte's
			for _, b := range held[1:] {
				v = v<<8 | int64(b)
			}
			values = append(values, v)
		case kind == 8 || kind == 9:
			values = append(values, int64(kind-8)) //nolint:gosec // 0 or 1
		case kind >= 13 && kind%2 == 1:
			values = append(values, string(held))
		default: // NULL, a float or a blob
			values = append(values, nil)
		}
	}
	return values, nil
}

// storeVarint is the number b opens with and its length, 0 for none whole: seven
// bits a byte, the ninth's all eight.
func storeVarint(b []byte) (uint64, int) {
	v := uint64(0)
	for i, c := range b[:min(len(b), 9)] {
		if i == 8 {
			return v<<8 | uint64(c), 9
		}
		if v = v<<7 | uint64(c&0x7f); c < 0x80 {
			return v, i + 1
		}
	}
	return 0, 0
}
