//go:build windows

package transport

import "golang.org/x/crypto/ssh"

func watchWindowSize(fd int, sess *ssh.Session) func() {
	return func() {}
}
