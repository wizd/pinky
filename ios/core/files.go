//go:build ios && cgo

package main

/*
#include <stdlib.h>
*/
import "C"

import "github.com/DIYgod/pinky/internal/filetransfer"

//export PinkyFiles
func PinkyFiles(raw *C.char) *C.char {
	return C.CString(string(filetransfer.MobileCall([]byte(C.GoString(raw)))))
}
