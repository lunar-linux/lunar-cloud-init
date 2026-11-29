//go:build linux

package modules

import "syscall"

func sysSethostname(name string) error {
	return syscall.Sethostname([]byte(name))
}
