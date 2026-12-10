package filesync

import (
	"bufio"
	"errors"
	"fmt"
	"io"

	"lukechampine.com/blake3"
)

// Chunk is one content-defined chunk of a file.
type Chunk struct {
	Offset int64
	Length int64
	Hash   []byte
}

// ChunkParams bounds the chunks FastCDC cuts.
type ChunkParams struct {
	Min int
	Avg int
	Max int
}

// DefaultChunkParams cut chunks of about 1 MiB, small enough that a piece
// of one fits a message and large enough that a chunk list stays short.
var DefaultChunkParams = ChunkParams{Min: 256 << 10, Avg: 1 << 20, Max: 4 << 20}

// gear is the table of the gear hash: one fixed pseudo-random 64-bit value
// per byte value. Both sides of a transfer must cut a file the same way
// for unchanged chunks to be found, so the table is derived from a
// constant, with splitmix64.
var gear = func() (t [256]uint64) {
	x := uint64(0x7073796e63_c0ffee)

	for i := range t {
		x += 0x9e3779b97f4a7c15
		z := x
		z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
		z = (z ^ (z >> 27)) * 0x94d049bb133111eb
		t[i] = z ^ (z >> 31)
	}

	return t
}()

// masks returns the two FastCDC masks for an average size: a stricter one
// used before the average is reached and a looser one after it, which
// pulls chunk sizes towards the average (normalised chunking).
func masks(avg int) (strict, loose uint64) {
	bits := 0
	for 1<<(bits+1) <= avg {
		bits++
	}

	spread := func(n int) uint64 {
		// Mask bits spread over the upper part of the hash, where the
		// gear hash has mixed in the most bytes.
		var m uint64

		for i := range n {
			m |= 1 << (63 - 2*uint(i)%48)
		}

		return m
	}

	return spread(bits + 2), spread(bits - 2)
}

// ChunkReader cuts the content of r into chunks with FastCDC, calling fn
// with each chunk's offset and data. The data is only valid during the
// call.
func ChunkReader(r io.Reader, p ChunkParams, fn func(offset int64, data []byte) error) error {
	if p.Min <= 0 || p.Avg < p.Min || p.Max < p.Avg {
		return errors.New("invalid chunk parameters")
	}

	strict, loose := masks(p.Avg)
	br := bufio.NewReaderSize(r, 1<<20)
	buf := make([]byte, 0, p.Max)

	var (
		offset int64
		hash   uint64
	)

	flush := func() error {
		if len(buf) == 0 {
			return nil
		}

		err := fn(offset, buf)
		offset += int64(len(buf))
		buf = buf[:0]
		hash = 0

		return err
	}

	for {
		b, err := br.ReadByte()
		if errors.Is(err, io.EOF) {
			return flush()
		}

		if err != nil {
			return fmt.Errorf("read content: %w", err)
		}

		buf = append(buf, b)
		n := len(buf)

		if n < p.Min {
			// Bytes before the minimum never end a chunk; hashing only
			// starts close enough to it for the window to be full.
			if n >= p.Min-64 {
				hash = (hash << 1) + gear[b]
			}

			continue
		}

		hash = (hash << 1) + gear[b]

		mask := strict
		if n >= p.Avg {
			mask = loose
		}

		if hash&mask == 0 || n >= p.Max {
			err := flush()
			if err != nil {
				return err
			}
		}
	}
}

// ChunkList cuts r into chunks and hashes each, and returns the chunks
// with the hash of the whole content.
func ChunkList(r io.Reader, p ChunkParams) ([]Chunk, []byte, error) {
	whole := blake3.New(hashSize, nil)

	var chunks []Chunk

	err := ChunkReader(r, p, func(offset int64, data []byte) error {
		_, _ = whole.Write(data)

		sum := blake3.Sum256(data)
		chunks = append(chunks, Chunk{
			Offset: offset,
			Length: int64(len(data)),
			Hash:   sum[:],
		})

		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	return chunks, whole.Sum(nil), nil
}
