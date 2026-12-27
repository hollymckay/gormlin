// Gormlin-native; nothing ported.
//
// browser_takeover_input.go turns a message and a viewer claim, from any
// transport, into native input on the parked tab's windowless browser. Nothing
// here logs and every answer is fixed, because a message can carry typed text.
package main

// browser_takeover_input_parse.go covers operator input decoding.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/browser/cef"
	browsertools "github.com/jeffpierce/gormlin/internal/tools/browser"
)

type takeoverInputUnit func(context.Context, takeoverNative) error

// takeoverStrokes are the named keys and their Windows virtual-key codes.
var takeoverStrokes = map[string]int32{
	"Backspace": 0x08, "Tab": 0x09, "Escape": 0x1B, "PageUp": 0x21, "PageDown": 0x22, "End": 0x23, "Home": 0x24,
	"ArrowLeft": 0x25, "ArrowUp": 0x26, "ArrowRight": 0x27, "ArrowDown": 0x28, "Delete": 0x2E,
}

// parseTakeoverInput accepts one flat JSON object with exactly its kind's fields.
func parseTakeoverInput(message []byte) ([]takeoverInputUnit, error) {
	if len(message) > takeoverInputMaxBytes || !utf8.Valid(message) || !takeoverSurrogatesPaired(message) {
		return nil, errTakeoverInputMalformed
	}
	fields, ok := takeoverInputFields(message)
	if !ok {
		return nil, errTakeoverInputMalformed
	}
	number := func(name string, low, high int64) float64 {
		literal, isNumber := fields[name].(json.Number)
		n, err := strconv.ParseInt(string(literal), 10, 64)
		ok = ok && isNumber && err == nil && n >= low && n <= high
		return float64(n)
	}
	x := func() float64 { return number("x", 0, takeoverInputViewWidth-1) }
	y := func() float64 { return number("y", 0, takeoverInputViewHeight-1) }
	units, want := []takeoverInputUnit(nil), 0
	switch fields["kind"] {
	case "move":
		px, py := x(), y()
		want = 3
		units = append(units, func(ctx context.Context, p takeoverNative) error { return p.MouseMove(ctx, px, py) })
	case "click":
		px, py := x(), y()
		want = 3
		units = append(units, func(ctx context.Context, p takeoverNative) error { return p.MouseClick(ctx, px, py) })
	case "wheel":
		px, py := x(), y()
		dx := number("dx", -takeoverInputMaxWheel, takeoverInputMaxWheel)
		dy := number("dy", -takeoverInputMaxWheel, takeoverInputMaxWheel)
		want = 5
		units = append(units, func(ctx context.Context, p takeoverNative) error { return p.MouseWheel(ctx, px, py, dx, dy) })
	case "key":
		name, _ := fields["key"].(string)
		code, named := takeoverStrokes[name]
		want = 2
		switch {
		case name == "Enter":
			units = append(units, func(ctx context.Context, p takeoverNative) error {
				return p.Key(ctx, browsertools.KeyEvent{IsEnter: true})
			})
		case named:
			units = append(units, func(ctx context.Context, p takeoverNative) error {
				return p.Keys(ctx, []cef.KeyInput{
					{EventType: cef.KeyRawKeyDown, WindowsKeyCode: code},
					{EventType: cef.KeyUp, WindowsKeyCode: code},
				})
			})
		}
	case "text":
		text, _ := fields["text"].(string)
		want = 2
		if len(text) <= takeoverInputMaxText && len(utf16.Encode([]rune(text))) <= takeoverInputMaxText {
			for _, r := range text {
				units = append(units, func(ctx context.Context, p takeoverNative) error {
					return p.Key(ctx, browsertools.KeyEvent{Character: r})
				})
			}
		}
	}
	if !ok || len(units) == 0 || len(fields) != want {
		return nil, errTakeoverInputMalformed
	}
	return units, nil
}

// takeoverInputFields reads one object of string and number values, refusing a
// repeated name, a nested value and anything after the object.
func takeoverInputFields(message []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(message))
	dec.UseNumber()
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return nil, false
	}
	fields := map[string]any{}
	for dec.More() {
		token, err := dec.Token()
		name, isName := token.(string)
		if _, repeated := fields[name]; err != nil || !isName || repeated {
			return nil, false
		}
		value, err := dec.Token()
		if err != nil {
			return nil, false
		}
		switch value.(type) {
		case string, json.Number:
			fields[name] = value
		default:
			return nil, false
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	_, err := dec.Token()
	return fields, err == io.EOF
}

// takeoverSurrogatesPaired refuses a \u escape that encoding/json would replace.
func takeoverSurrogatesPaired(message []byte) bool {
	escape := func(i int) rune {
		if i+6 > len(message) || message[i] != '\\' || message[i+1] != 'u' {
			return -1
		}
		n, err := strconv.ParseUint(string(message[i+2:i+6]), 16, 16)
		if err != nil {
			return -1
		}
		return rune(n)
	}
	for i := 0; i < len(message); i++ {
		if message[i] != '\\' {
			continue
		}
		r := escape(i)
		if !utf16.IsSurrogate(r) {
			i++ // the escaped byte, so \\u is not read as an escape
			continue
		}
		if utf16.DecodeRune(r, escape(i+6)) == utf8.RuneError {
			return false
		}
		i += 11
	}
	return true
}
