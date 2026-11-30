package agents

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows tells which app opens a type of file with shlwapi's
// AssocQueryStringW, which resolves it as the shell does when it opens one:
// the person's choice in Open with or Default apps first, then the apps
// that registered the type.

var procAssocQueryStringW = windows.NewLazySystemDLL("shlwapi.dll").NewProc("AssocQueryStringW")

const (
	// ASSOCF_INIT_IGNOREUNKNOWN: a type of file without an app has none,
	// rather than the Unknown type's, which is Windows' Open with dialog
	// (OpenWith.exe).
	assocfInitIgnoreUnknown = 0x400
	// ASSOCF_NOTRUNCATE: an answer longer than the buffer fails with
	// E_POINTER and the size it needs, rather than coming cut short.
	assocfNoTruncate = 0x20

	assocstrExecutable      = 2  // ASSOCSTR_EXECUTABLE
	assocstrFriendlyAppName = 4  // ASSOCSTR_FRIENDLYAPPNAME
	assocstrAppID           = 21 // ASSOCSTR_APPID, since Windows 10

	sOK                 = 0          // S_OK
	sFalse              = 1          // S_FALSE
	ePointer            = 0x80004003 // E_POINTER
	eInsufficientBuffer = 0x8007007A // HRESULT_FROM_WIN32(ERROR_INSUFFICIENT_BUFFER)
)

// opensWith asks Windows which app opens files of ext. It asks on a thread
// of its own with COM ready, which the shell may use to answer for an app
// from the Microsoft Store.
func opensWith(ext string) Opener {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// S_OK, or S_FALSE when COM was ready already, wants CoUninitialize;
	// RPC_E_CHANGED_MODE, a multithreaded apartment, serves as it is.
	switch windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE) {
	case nil, windows.Errno(sFalse):
		defer windows.CoUninitialize()
	}
	return Opener{
		Name:    assocString(assocstrFriendlyAppName, ext),
		Program: assocString(assocstrExecutable, ext),
		AppID:   assocString(assocstrAppID, ext),
	}
}

// assocString is AssocQueryStringW's answer of the kind str about ext, or
// "" when it has none: no app opens such files, or the app has no such
// name (a packaged app may have no program).
func assocString(str uint32, ext string) string {
	assoc, err := windows.UTF16PtrFromString(ext)
	if err != nil || procAssocQueryStringW.Find() != nil {
		return ""
	}
	size := uint32(windows.MAX_PATH)
	for range 4 {
		buf := make([]uint16, size)
		n := size
		hr, _, _ := procAssocQueryStringW.Call(assocfInitIgnoreUnknown|assocfNoTruncate, uintptr(str),
			uintptr(unsafe.Pointer(assoc)), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
		switch uint32(hr) {
		case sOK:
			return windows.UTF16ToString(buf)
		case ePointer, eInsufficientBuffer:
			// The answer needs n characters, its final NUL included. Some
			// kinds of answer say so with ERROR_INSUFFICIENT_BUFFER rather
			// than E_POINTER and may leave n as it was: the buffer doubles.
			if n <= size {
				n = 2 * size
			}
			if n > 1<<16 {
				return ""
			}
			size = n
		default:
			return ""
		}
	}
	return ""
}
