package TCPServer

import (
	"errors"
	"io"
	"net"
	"syscall"
)

// isExpectedDisconnect reports whether err is a normal peer close rather than
// an IPC failure. Unix-socket peers commonly close with ECONNRESET when unread
// broadcast frames are still queued on the socket.
func isExpectedDisconnect(err error) bool {
	return errors.Is(err, io.EOF) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE)
}
