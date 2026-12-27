//go:build linux

package main

// browser_mcp_passkey_cbor_test.go covers registration data decoding.

import "errors"

// cborValue decodes one CBOR item of the kinds WebAuthn attestation and COSE keys use; maps key by int64 or string.
func cborValue(b []byte) (any, []byte, error) {
	if len(b) == 0 {
		return nil, nil, errors.New("cbor: short")
	}
	major, info, b := b[0]>>5, b[0]&0x1f, b[1:]
	var n uint64
	switch {
	case info < 24:
		n = uint64(info)
	case info >= 24 && info <= 27:
		size := 1 << (info - 24)
		if len(b) < size {
			return nil, nil, errors.New("cbor: short length")
		}
		for _, c := range b[:size] {
			n = n<<8 | uint64(c)
		}
		b = b[size:]
	default:
		return nil, nil, errors.New("cbor: indefinite length")
	}
	switch major {
	case 0:
		return int64(n), b, nil
	case 1:
		return -1 - int64(n), b, nil
	case 2, 3:
		if uint64(len(b)) < n {
			return nil, nil, errors.New("cbor: short string")
		}
		if major == 3 {
			return string(b[:n]), b[n:], nil
		}
		return append([]byte(nil), b[:n]...), b[n:], nil
	case 4:
		var out []any
		for i := uint64(0); i < n; i++ {
			var v any
			var err error
			if v, b, err = cborValue(b); err != nil {
				return nil, nil, err
			}
			out = append(out, v)
		}
		return out, b, nil
	case 5:
		out := map[any]any{}
		for i := uint64(0); i < n; i++ {
			var k, v any
			var err error
			if k, b, err = cborValue(b); err != nil {
				return nil, nil, err
			}
			if v, b, err = cborValue(b); err != nil {
				return nil, nil, err
			}
			out[k] = v
		}
		return out, b, nil
	case 7:
		return n, b, nil
	}
	return nil, nil, errors.New("cbor: unsupported kind")
}
