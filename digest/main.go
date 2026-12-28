package main

import (
	"fmt"
	"os"
)

func main() {
	src, err := os.ReadFile(os.Args[1])
	if err != nil {
		panic(err)
	}
	for _, name := range os.Args[2:] {
		d, err := Fingerprint(os.Args[1], src, name)
		fmt.Println("DIGEST", os.Args[1], name, d, err)
	}
}
