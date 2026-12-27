package selfprofile

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// sample is one stack of a profile, its functions innermost first, and one of the values it has.
type sample struct {
	functions []string
	value     int64
}

// samples reads a profile as Go's runtime/pprof writes it: a gzipped message of profile.proto
// (https://github.com/google/pprof/blob/main/proto/profile.proto), of which this takes the stacks and the value of each
// at the index value. BY HAND, as that repository's own reader is: the format's one library has no release, and what is
// read here is this process's own words.
func samples(gzipped []byte, value int) ([]sample, error) {
	unzipped, err := gzip.NewReader(bytes.NewReader(gzipped))
	if err != nil {
		return nil, fmt.Errorf("selfprofile: opening a profile: %w", err)
	}
	raw, err := io.ReadAll(unzipped)
	if err != nil {
		return nil, fmt.Errorf("selfprofile: unzipping a profile: %w", err)
	}
	var p message
	if err := p.read(raw); err != nil {
		return nil, fmt.Errorf("selfprofile: reading a profile: %w", err)
	}
	out := make([]sample, 0, len(p.samples))
	for _, s := range p.samples {
		if value >= len(s.values) {
			return nil, fmt.Errorf("selfprofile: a stack of a profile has %d values", len(s.values))
		}
		one := sample{value: int64(s.values[value])} //nolint:gosec // The format's own two's complement.
		for _, at := range s.locations {
			for _, function := range p.locations[at] {
				name := p.functions[function]
				if name >= uint64(len(p.words)) {
					return nil, errors.New("selfprofile: a function of a profile has no name")
				}
				one.functions = append(one.functions, p.words[name])
			}
		}
		out = append(out, one)
	}
	return out, nil
}

// message is what [samples] takes of a profile. A location is some functions, the innermost first where the compiler put
// one into another, and a function is its name, by its place among the words.
type message struct {
	samples   []struct{ locations, values []uint64 }
	locations map[uint64][]uint64
	functions map[uint64]uint64
	words     []string
}

func (p *message) read(raw []byte) error {
	const sampleField, locationField, functionField, wordField = 2, 4, 5, 6
	p.locations, p.functions = map[uint64][]uint64{}, map[uint64]uint64{}
	return fieldsOf(raw, func(field uint64, _ uint64, in []byte) error {
		switch field {
		case sampleField:
			return p.readSample(in)
		case locationField:
			return p.readLocation(in)
		case functionField:
			var id, name uint64
			err := fieldsOf(in, func(field, n uint64, _ []byte) error {
				switch field {
				case 1:
					id = n
				case 2:
					name = n
				}
				return nil
			})
			p.functions[id] = name
			return err
		case wordField:
			p.words = append(p.words, string(in))
		}
		return nil
	})
}

func (p *message) readSample(raw []byte) error {
	var s struct{ locations, values []uint64 }
	err := fieldsOf(raw, func(field, n uint64, packed []byte) (err error) {
		switch field {
		case 1:
			s.locations, err = numbers(s.locations, n, packed)
		case 2:
			s.values, err = numbers(s.values, n, packed)
		}
		return err
	})
	p.samples = append(p.samples, s)
	return err
}

func (p *message) readLocation(raw []byte) error {
	const idField, lineField = 1, 4
	var id uint64
	var functions []uint64
	err := fieldsOf(raw, func(field, n uint64, line []byte) error {
		switch field {
		case idField:
			id = n
		case lineField:
			return fieldsOf(line, func(field, n uint64, _ []byte) error {
				if field == 1 {
					functions = append(functions, n)
				}
				return nil
			})
		}
		return nil
	})
	p.locations[id] = functions
	return err
}

// numbers is to with one more of a repeated number: n, or all that packed holds.
func numbers(to []uint64, n uint64, packed []byte) ([]uint64, error) {
	if packed == nil {
		return append(to, n), nil
	}
	for len(packed) > 0 {
		n, took := binary.Uvarint(packed)
		if took <= 0 {
			return to, errCut
		}
		to, packed = append(to, n), packed[took:]
	}
	return to, nil
}

// errCut is a message that ends within a field.
var errCut = errors.New("it ends within a field")

// fieldsOf tells each field of a protocol buffer's message: a number, or the bytes of what has a length, never nil. A
// profile has no field of another kind.
func fieldsOf(raw []byte, tell func(field, n uint64, bytes []byte) error) error {
	const number, sized = 0, 2
	for len(raw) > 0 {
		key, took := binary.Uvarint(raw)
		if took <= 0 {
			return errCut
		}
		raw = raw[took:]
		n, took := binary.Uvarint(raw)
		if took <= 0 {
			return errCut
		}
		raw = raw[took:]
		var in []byte
		switch key & 7 {
		case number:
		case sized:
			if n > uint64(len(raw)) {
				return errCut
			}
			in, raw = raw[:n:n], raw[n:]
		default:
			return fmt.Errorf("a field of kind %d", key&7)
		}
		if err := tell(key>>3, n, in); err != nil {
			return err
		}
	}
	return nil
}
