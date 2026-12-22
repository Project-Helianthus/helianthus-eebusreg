//go:build !linux

package driver

import (
	"errors"
	"net"
)

func platformPeerUser() peerUserResolver { return nil }

func listenOperatorSocket(string) (net.Listener, error) {
	return nil, errors.New("eeBUS operator AF_UNIX filesystem proof is unsupported")
}
