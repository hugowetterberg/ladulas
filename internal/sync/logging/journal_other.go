//go:build !linux

package logging

import "errors"

// sendLarge has nothing to hand an entry to off Linux, where there is no
// journald and no memfd; NewJournalHandler finds no socket there, so it is
// never reached.
func (c *journalConn) sendLarge(_ []byte) error {
	return errors.New("journald: an entry too large for a datagram needs a memfd, which is Linux's")
}
