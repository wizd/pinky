package ios

import (
	"errors"
	"syscall"
)

// closedErrno reports whether err carries Windows' socket error for a
// connection that was reset or aborted. isClosedErr goes by the number
// here because Windows words the error in the system's language when its
// English text is not installed, and then none of the words isClosedErr
// looks for may be in it.
func closedErrno(err error) bool {
	return errors.Is(err, syscall.WSAECONNRESET) || errors.Is(err, syscall.WSAECONNABORTED)
}
