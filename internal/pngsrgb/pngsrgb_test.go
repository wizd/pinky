package pngsrgb

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestEncode(t *testing.T) {
	rgba := image.NewRGBA(image.Rect(0, 0, 7, 5))
	for i := range rgba.Pix {
		rgba.Pix[i] = byte(i * 37)
	}
	paletted := image.NewPaletted(image.Rect(0, 0, 3, 2), color.Palette{color.Black, color.White})
	paletted.Pix[1] = 1
	for _, img := range []image.Image{rgba, paletted} {
		var got, plain bytes.Buffer
		if err := Encode(&got, img); err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(&plain, img); err != nil {
			t.Fatal(err)
		}
		b := got.Bytes()
		// The chunks, in order, each with a correct CRC.
		var types []string
		for at := 8; at < len(b); {
			n := int(binary.BigEndian.Uint32(b[at:]))
			typ, data := b[at+4:at+8], b[at+8:at+8+n]
			if crc := binary.BigEndian.Uint32(b[at+8+n:]); crc != crc32.ChecksumIEEE(b[at+4:at+8+n]) {
				t.Errorf("chunk %s: CRC %08x", typ, crc)
			}
			if string(typ) == "sRGB" && !bytes.Equal(data, []byte{0}) {
				t.Errorf("sRGB rendering intent %v, want 0", data)
			}
			types = append(types, string(typ))
			at += 12 + n
		}
		if len(types) < 3 || types[0] != "IHDR" || types[1] != "sRGB" || types[len(types)-1] != "IEND" {
			t.Errorf("%T: chunks %v, want IHDR, sRGB first", img, types)
		}
		if want := append(append(plain.Bytes()[:headerLen:headerLen], chunk...), plain.Bytes()[headerLen:]...); !bytes.Equal(b, want) {
			t.Errorf("%T: not png.Encode's PNG with the sRGB chunk", img)
		}
		dec, err := png.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		for y := range img.Bounds().Dy() {
			for x := range img.Bounds().Dx() {
				if a, b := color.NRGBAModel.Convert(dec.At(x, y)), color.NRGBAModel.Convert(img.At(x, y)); a != b {
					t.Fatalf("%T: pixel %d,%d is %v, want %v", img, x, y, a, b)
				}
			}
		}
	}
	if crc := binary.BigEndian.Uint32(chunk[9:]); crc != 0xaece1ce9 {
		t.Errorf("the sRGB chunk's CRC is %08x, want aece1ce9", crc)
	}
}
