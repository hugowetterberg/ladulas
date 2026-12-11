//go:build !linux

package child

import "os"

// takeStdio is the channel on standard input and output as they are. Only
// Linux moves them aside so that a stray write cannot reach the pipe.
func takeStdio() (*os.File, *os.File, error) {
	return os.Stdin, os.Stdout, nil
}
