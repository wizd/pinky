//go:build !windows

package ios

// closedErrno is isClosedErr's check by error number, which only Windows
// needs: elsewhere Go words socket errors in English, and isClosedErr's
// words cover them.
func closedErrno(error) bool { return false }
