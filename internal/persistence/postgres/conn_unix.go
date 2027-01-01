//go:build unix

package postgres

import "syscall"

// readable reports whether a read would return at once: with data, with the end
// of the stream or with an error. It takes nothing from the socket.
func readable(c syscall.RawConn) bool {
	waiting := false
	err := c.Read(func(fd uintptr) bool {
		var b [1]byte
		_, _, err := syscall.Recvfrom(int(fd), b[:], syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
		waiting = err != syscall.EAGAIN && err != syscall.EWOULDBLOCK && err != syscall.EINTR
		return true
	})
	return waiting || err != nil
}
