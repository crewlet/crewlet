package pack

import (
	"errors"
	"fmt"
	"io"
	"io/fs"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/words"
)

// Folder reads the files of a module where its author keeps them. The folder
// may hold others, such as the program's source: none of them is packed.
func Folder(dir fs.FS) (Files, error) {
	var f Files
	var missing []words.Said
	for _, p := range parts {
		body, err := one(dir, p)
		switch {
		case errors.Is(err, fs.ErrNotExist) && p.optional:
		case errors.Is(err, fs.ErrNotExist):
			missing = append(missing, words.Said(p.name))
		case err != nil:
			return Files{}, err
		default:
			*p.held(&f) = body
		}
	}
	var err error
	if f.Products, err = products(dir); err != nil {
		return Files{}, err
	}
	if len(missing) == 0 {
		return f, f.check()
	}
	// ALL THAT IS WRONG IN ONE GO: an author asks what is wrong with the definition long
	// before there is a logo.
	lacks := fmt.Errorf("the folder has no %s, which every module needs", words.And(missing))
	if f.Definition != nil {
		if _, wrong := module.ParseAll(f.Definition, f.Products); wrong != nil {
			lacks = fmt.Errorf("%w. In its %s:\n%w", lacks, Definition, wrong)
		}
	}
	return Files{}, lacks
}

// Look reads the module that a folder holds, or as much of one as has a definition: whoever
// only looks at it needs no logo and no program yet.
func Look(dir fs.FS) (*module.Definition, error) {
	raw, err := one(dir, part{name: Definition, max: maxDefinition})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("the folder has no %s, which every module needs", Definition)
	}
	if err != nil {
		return nil, err
	}
	of, err := products(dir)
	if err != nil {
		return nil, err
	}
	return module.ParseAll(raw, of)
}

// products are the files of a module's products by their names, nil for a module of none.
func products(dir fs.FS) (map[string][]byte, error) {
	found, err := fs.Glob(dir, module.ProductFile("*"))
	if err != nil {
		return nil, err
	}
	var out map[string][]byte
	for _, file := range found {
		body, wrong := one(dir, part{name: file, max: maxDefinition})
		if wrong != nil {
			return nil, wrong
		}
		if out == nil {
			out = map[string][]byte{}
		}
		out[productIn(file)] = body
	}
	return out, nil
}

func one(dir fs.FS, p part) ([]byte, error) {
	file, err := dir.Open(p.name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	body, err := io.ReadAll(io.LimitReader(file, p.max+1))
	if err == nil && int64(len(body)) > p.max {
		err = tooLarge(p.name, int64(len(body)), p.max)
	}
	return body, err
}
