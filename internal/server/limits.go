package server

import (
	"net"

	"golang.org/x/net/netutil"
)

// maxRequestBody is the most of any request body that is read: a little more
// than the largest thing a page sends, a 4 MiB file encoded as a form field.
// Handlers that expect less hold their own tighter limits.
const maxRequestBody = 16 << 20

// maxConnections bounds how many connections are open at once, so that a client
// cannot use up the process's file descriptors. Browsers, agents and streams
// together stay far below it.
var maxConnections = 1024

func listen(addr string) (net.Listener, error) {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return netutil.LimitListener(listener, maxConnections), nil
}
