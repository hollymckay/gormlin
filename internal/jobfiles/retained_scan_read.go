package jobfiles

import (
	"errors"
	"io"
	"os"

	"github.com/jeffpierce/gormlin/internal/filestore"
)

// readWholeEnvelope continues a whole-envelope read after prefix, which was already read from the open file, into one
// right-sized buffer, and returns the whole file. The handle's size is a hint, not authority: a file can grow while it
// is read, so the buffer grows too, and the read limit (one byte past the file bound) bounds both, so CheckFileRead can
// still tell a file at the bound from one over it. One byte of slack lets a file that has not grown since the handle
// was asked end on a short read, so the bytes read are copied into the buffer once and never again.
func readWholeEnvelope(file *os.File, prefix []byte) ([]byte, error) {
	limit, n := filestore.ReadLimit(), int64(len(prefix))
	size := n + headerRead // what a file whose handle reports no size is sized for first
	if info, err := file.Stat(); err == nil {
		size = info.Size() + 1 // one byte of slack: a file that has not grown ends on a short read
	}
	data := make([]byte, max(min(size, limit), n))
	copy(data, prefix)
	for n < limit {
		read, err := io.ReadFull(file, data[n:])
		n += int64(read)
		switch {
		case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
			return data[:n], nil
		case err != nil:
			return nil, err
		}
		// The file is longer than its size said: grow for the rest, still bounded by the read limit.
		data = append(data[:n:n], make([]byte, min(max(n, headerRead), limit-n))...)
	}
	return data[:n], nil
}
