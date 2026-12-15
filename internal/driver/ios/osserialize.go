package ios

import (
	"encoding/binary"
	"fmt"
	"math"
)

// IOKit's binary serialization (xnu's OSSerializeBinary, what
// IOCFSerialize writes with kIOCFSerializeToBinary), as far as the
// hinge's vendor-defined HID reports need it: a dictionary of strings and
// doubles. A signature word, then one word per object, its type in the top
// byte and its length in the low three, the payload padded to four bytes;
// the last object of a collection carries the end bit. Checked against
// IOCFSerialize on macOS 27 (osserialize_test.go).

const (
	osSignature = 0x000000d3
	osEnd       = 0x80000000
	osDict      = 0x01000000
	osNumber    = 0x04000000
	osSymbol    = 0x08000000 // a dictionary key, its length counting the NUL
	osString    = 0x09000000 // its length without a NUL
	// osDoubleBits is the length IOCFSerialize gives a double (a CFNumber
	// of kCFNumberDoubleType), its eight bytes following.
	osDoubleBits = 63
)

// osPair is one entry of a dictionary to serialize: the value a string or
// a float64.
type osPair struct {
	key   string
	value any
}

// osSerializeDict serializes a dictionary, its entries in this order.
func osSerializeDict(pairs []osPair) ([]byte, error) {
	b := binary.LittleEndian.AppendUint32(nil, osSignature)
	b = binary.LittleEndian.AppendUint32(b, osEnd|osDict|uint32(len(pairs)))
	for i, p := range pairs {
		b = osAppend(b, osSymbol, append([]byte(p.key), 0), false)
		end := i == len(pairs)-1
		switch v := p.value.(type) {
		case string:
			b = osAppend(b, osString, []byte(v), end)
		case float64:
			word := uint32(osNumber | osDoubleBits)
			if end {
				word |= osEnd
			}
			b = binary.LittleEndian.AppendUint32(b, word)
			b = binary.LittleEndian.AppendUint64(b, math.Float64bits(v))
		default:
			return nil, fmt.Errorf("serialize %s: %T is neither a string nor a float64", p.key, p.value)
		}
	}
	return b, nil
}

// osAppend appends one object of kind with this payload, padded to four
// bytes.
func osAppend(b []byte, kind uint32, payload []byte, end bool) []byte {
	word := kind | uint32(len(payload))
	if end {
		word |= osEnd
	}
	b = binary.LittleEndian.AppendUint32(b, word)
	b = append(b, payload...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}
