package localapi

import (
	"errors"
	"strings"
)

// ErrSealed is returned by everything that needs the store while it is
// sealed. It lives here, rather than with the daemon, so that a process on
// the far side of a socket can recognise it in what came back.
var ErrSealed = errors.New("ladulas: the store is sealed; run `ladulas unlock`")

// IsSealed reports whether err says the store is sealed, whether it is
// ErrSealed itself or its words carried back over a socket.
func IsSealed(err error) bool {
	if err == nil {
		return false
	}

	return errors.Is(err, ErrSealed) || strings.Contains(err.Error(), "the store is sealed")
}
