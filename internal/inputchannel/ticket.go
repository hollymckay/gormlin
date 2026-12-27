package inputchannel

import (
	"encoding/base64"
	"path/filepath"
)

type ticket struct {
	pin, token [32]byte
	path       string
}

func (t ticket) encode() string {
	buf := append([]byte{1}, t.pin[:]...)
	buf = append(buf, t.token[:]...)
	return base64.RawURLEncoding.EncodeToString(append(buf, t.path...))
}

func decode(s string) (ticket, string) {
	var t ticket
	if len(s) > maxTicket {
		return t, pathText
	}
	buf, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || len(buf) < 66 || buf[0] != 1 || base64.RawURLEncoding.EncodeToString(buf) != s {
		return t, badTicket
	}
	t.path = string(buf[65:])
	if !filepath.IsAbs(t.path) {
		return t, badTicket
	}
	copy(t.pin[:], buf[1:33])
	copy(t.token[:], buf[33:65])
	return t, ""
}
