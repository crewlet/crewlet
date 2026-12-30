package module

import (
	"errors"
	"maps"
	"slices"
)

// MaxProducts bounds a module's products. Each is a form somebody fills in, and a
// connection the engine looks after.
const MaxProducts = 12

// ProductFile is where a package has the file of the product of that name.
func ProductFile(name string) string { return "products/" + name + ".yaml" }

// Product is the module's product of that name, and nil where it has none.
func (d *Definition) Product(name string) *Definition {
	if i := slices.IndexFunc(d.Products, func(p *Definition) bool { return p.Name == name }); i >= 0 {
		return d.Products[i]
	}
	return nil
}

// Module is the definition of the module d is a product of, and d itself for a module's.
func (d *Definition) Module() *Definition {
	if d.Base != nil {
		return d.Base
	}
	return d
}

// Ref is what a connection to d is to, by its names.
func (d *Definition) Ref() Ref {
	if d.Base != nil {
		return Ref{Installed: d.Base.Name, Product: d.Name}
	}
	return Ref{Installed: d.Name}
}

// ParseAll reads a module that has products: file is its own definition, and products
// are the files of its products, by name. It refuses them together, as [Parse] does one.
func ParseAll(file []byte, products map[string][]byte) (*Definition, error) {
	own, err := open(file)
	if err != nil {
		return nil, err
	}
	d := own.root.definition()
	own.declareAll(d)
	all := []*reader{own}
	for _, p := range own.products {
		body, there := products[p.name]
		switch {
		case p.name == d.Name:
			p.at.fail("is the module's own name, and a product has another")
			continue
		case !there:
			p.at.fail("is a product, and the package holds no %s", ProductFile(p.name))
			own.askedToo, own.peopleToo = true, true // for all that is known
			continue
		}
		r, err := open(body)
		if err != nil {
			return nil, inFile(ProductFile(p.name), err)
		}
		r.file, r.base = ProductFile(p.name), own
		of := r.root.product(p.name, d)
		r.declareAll(of)
		r.settle(of)
		r.settleIdle(of)
		own.askedToo = own.askedToo || len(r.asked) > 0
		own.peopleToo = own.peopleToo || of.People == nil && r.namesPeople(of)
		d.Products = append(d.Products, of)
		all = append(all, r)
	}
	for _, name := range slices.Sorted(maps.Keys(products)) {
		if !slices.ContainsFunc(own.products, func(p named) bool { return p.name == name }) {
			own.root.fail("lists no product %q, and the package holds %s: add it under products, or take the file out",
				name, ProductFile(name))
			own.askedToo = true
		}
	}
	own.settle(d)
	own.settleIdle(d)
	if refused := refusal(all); refused != nil {
		return nil, refused
	}
	return d, nil
}

// inFile is err, why a file is no YAML, with the file named in it.
func inFile(file string, err error) error {
	no, ok := errors.AsType[*Invalid](err)
	if !ok {
		return err
	}
	for i := range no.Problems {
		no.Problems[i].File = file
	}
	return no
}

// named is one entry of a list of names, and where it stands.
type named struct {
	name string
	at   at
}

// productNames reads the products a module says it has.
func (a at) productNames() {
	a.list(MaxProducts, func(v at) {
		name := v.phrase(MaxName)
		switch {
		case name == "":
			return
		case !IsName(name):
			v.fail("must be small letters, digits and single underscores, beginning with a letter")
			return
		case slices.ContainsFunc(a.r.products, func(p named) bool { return p.name == name }):
			v.fail("is a product already")
			return
		}
		a.r.products = append(a.r.products, named{name: name, at: v})
	})
}

// product reads the file of base's product of that name. It has every part a module's
// has but what the package says once for all of it: the format, the version, and the
// program, of which a product's file only says what is its own.
func (a at) product(name string, base *Definition) *Definition {
	d := &Definition{Name: name, Version: base.Version, Base: base}
	a.object(a.parts(d), "title", "summary", "category")
	if base.Program == nil {
		if d.Program != nil {
			a.r.program.fail("is of the module's program, and it has none: add program to module.yaml, with its protocol")
		}
		return d
	}
	if d.Program == nil && len(a.r.asked) > 0 {
		d.Program = &Program{}
	}
	if d.Program != nil {
		d.Program.Protocol = base.Program.Protocol
	}
	return d
}
