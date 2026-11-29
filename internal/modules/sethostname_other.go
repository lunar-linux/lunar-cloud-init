//go:build !linux

package modules

import "errors"

func sysSethostname(string) error {
	return errors.New("setting the hostname is only supported on Linux")
}
