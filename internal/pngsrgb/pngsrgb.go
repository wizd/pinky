// Package pngsrgb writes PNG files marked as sRGB, as phones write their
// screenshots, so that viewers that manage color show both alike.
package pngsrgb

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/png"
	"io"
)

// chunk is PNG's sRGB chunk with the perceptual rendering intent (0), as
// Android's screenshots carry it: its length, type, data and CRC.
var chunk = func() []byte {
	c := []byte{0, 0, 0, 1, 's', 'R', 'G', 'B', 0}
	return binary.BigEndian.AppendUint32(c, crc32.ChecksumIEEE(c[4:]))
}()

// headerLen is the length of a PNG's signature and IHDR chunk, which the
// sRGB chunk follows: 8 bytes, then 4 of length, 4 of type, 13 of data
// and 4 of CRC.
const headerLen = 8 + 4 + 4 + 13 + 4

// Encode writes img to w as a PNG, as png.Encode does, marked as sRGB.
func Encode(w io.Writer, img image.Image) error {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return err
	}
	b := buf.Bytes()
	if len(b) < headerLen || string(b[12:16]) != "IHDR" {
		return errors.New("pngsrgb: the PNG does not start with its header")
	}
	for _, part := range [][]byte{b[:headerLen], chunk, b[headerLen:]} {
		if _, err := w.Write(part); err != nil {
			return err
		}
	}
	return nil
}
