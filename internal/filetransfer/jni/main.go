//go:build android && cgo

package main

/*
#include <jni.h>

static jsize length(JNIEnv *env, jbyteArray a) {
	return (*env)->GetArrayLength(env, a);
}
static void readBytes(JNIEnv *env, jbyteArray a, jsize n, void *dst) {
	(*env)->GetByteArrayRegion(env, a, 0, n, dst);
}
static jbyteArray newBytes(JNIEnv *env, jsize n, const void *src) {
	jbyteArray a = (*env)->NewByteArray(env, n);
	if (a != NULL) (*env)->SetByteArrayRegion(env, a, 0, n, src);
	return a;
}
*/
import "C"

import (
	"unsafe"

	"github.com/DIYgod/pinky/internal/filetransfer"
)

//export Java_app_pinky_companion_FileTransferBridge_call
func Java_app_pinky_companion_FileTransferBridge_call(env *C.JNIEnv, _ C.jclass, input C.jbyteArray) C.jbyteArray {
	n := C.length(env, input)
	var raw []byte
	if n > 0 && n <= 64<<10 {
		raw = make([]byte, int(n))
		C.readBytes(env, input, n, unsafe.Pointer(&raw[0]))
	}
	b := filetransfer.MobileCall(raw)
	return C.newBytes(env, C.jsize(len(b)), unsafe.Pointer(&b[0]))
}

func main() {}
