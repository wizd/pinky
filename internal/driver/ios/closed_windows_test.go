package ios

import (
	"fmt"
	"net"
	"os"
	"syscall"
	"testing"
)

// A reset or aborted connection is known by its number, so a Windows that
// words the error in another language than English still reconnects.
func TestClosedErrno(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.WSAECONNRESET, syscall.WSAECONNABORTED} {
		err := fmt.Errorf("could not read frame. %w", &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("wsarecv", errno)})
		if !closedErrno(err) || !isClosedErr(err) {
			t.Errorf("error %d: not taken for a closed connection", int(errno))
		}
	}
	if closedErrno(fmt.Errorf("connect: %w", syscall.ERROR_FILE_NOT_FOUND)) {
		t.Error("another Windows error was taken for a closed connection")
	}
}
