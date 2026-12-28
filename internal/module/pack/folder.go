package pack

import (
	"errors"
	"fmt"
	"io"
	"io/fs"

	"github.com/crewlet/crewlet/internal/module"
)

// Folder reads the files of a module where its author keeps them. The folder
// may hold others, such as the program's source: none of them is packed.
func Folder(dir fs.FS) (Files, error) {
	var f Files
	for _, p := range parts {
		body, err := one(dir, p)
		switch {
		case errors.Is(err, fs.ErrNotExist) && p.optional:
		case errors.Is(err, fs.ErrNotExist):
			return Files{}, fmt.Errorf("the folder has no %s, which every module needs", p.name)
		case err != nil:
			return Files{}, err
		default:
			*p.held(&f) = body
		}
	}
	found, err := fs.Glob(dir, module.ProductFile("*"))
	if err != nil {
		return Files{}, err
	}
	for _, file := range found {
		body, err := one(dir, part{name: file, max: maxDefinition})
		if err != nil {
			return Files{}, err
		}
		if f.Products == nil {
			f.Products = map[string][]byte{}
		}
		f.Products[productIn(file)] = body
	}
	return f, f.check()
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
