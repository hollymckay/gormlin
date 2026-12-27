package inputchannel

import (
	"encoding/binary"
	"io"
)

type reply struct {
	code  byte
	count uint64
}

func respond(w io.Writer, code byte, count int) error {
	var buf [9]byte
	buf[0] = code
	binary.BigEndian.PutUint64(buf[1:], uint64(count))
	_, err := w.Write(buf[:])
	return err
}

func answer(r io.Reader) (reply, error) {
	var buf [9]byte
	_, err := io.ReadFull(r, buf[:])
	return reply{buf[0], binary.BigEndian.Uint64(buf[1:])}, err
}

func header(n int) []byte {
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], uint32(n))
	return buf[:]
}
