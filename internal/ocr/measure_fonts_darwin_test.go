//go:build darwin && ocrmeasure

package ocr

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
)

// faceNames lists the full names of the faces in a font file.
func faceNames(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	coll, err := opentype.ParseCollection(data)
	if err != nil {
		return nil, err
	}
	var out []string
	var buf sfnt.Buffer
	for i := 0; i < coll.NumFonts(); i++ {
		f, err := coll.Font(i)
		if err != nil {
			return out, err
		}
		n, _ := f.Name(&buf, sfnt.NameIDFull)
		out = append(out, n)
	}
	return out, nil
}

// loadFace finds the face whose full name is name (or the first, for "")
// in a font file.
func loadFace(path, name string) (*sfnt.Font, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	coll, err := opentype.ParseCollection(data)
	if err != nil {
		return nil, err
	}
	var buf sfnt.Buffer
	var seen []string
	for i := 0; i < coll.NumFonts(); i++ {
		f, err := coll.Font(i)
		if err != nil {
			return nil, err
		}
		n, _ := f.Name(&buf, sfnt.NameIDFull)
		if name == "" || strings.EqualFold(n, name) {
			return f, nil
		}
		seen = append(seen, n)
	}
	return nil, fmt.Errorf("%s has no face %q (has %q)", path, name, seen)
}
