// Command ceffindscroll makes find in page scroll to its match in CEF 158.0.7.
//
// Chromium 158 put a new argument, scroll_to_match, in front of the last one of
// FindTabHelper::StartFinding. CEF still passed the old list, so the false it
// meant for run_synchronously_for_testing turned the scrolling off: every match
// is counted and marked, and the page stays where it was. That is CEF issue
// #4372, repaired upstream by commit 32b9e355, which no 158 build has.
//
// In the copy of the engine that a build ships, this changes the one call in
// CefBrowserHostBase::Find: scroll_to_match gets the value of findNext, the
// argument before it, instead of false. Chromium scrolls only when findNext is
// true, so that is the same as upstream's constant true. The other arguments
// stay as they were.
//
// It belongs to CEF 158.0.7 alone. With another CEF in tools/cef/pin.json, or
// when the engine does not hold the call exactly once, the build stops. The
// next CEF update takes this command and its three calls (tools/build-cgo.ps1,
// build-linux.sh, build-macos.sh) out, once its build has commit 32b9e355.
//
// usage: go run ./tools/ceffindscroll <windows-x64|linux-x64|macos-arm64> <engine binary>
package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const cefVersion = "158.0.7+g8900448"

// call is the end of CefBrowserHostBase::Find, from the first argument that is
// set to the call of StartFinding (its displacement makes the bytes unique).
type call struct{ published, scrolling string }

var calls = map[string]call{
	"windows-x64": {
		// xor eax,eax; mov [rsp+30h],al; mov [rsp+28h],al; mov [rsp+20h],bpl
		published: "31c0 88442430 88442428 40886c2420 488d542440 4889f9 4189f0 4189d9 e8bab7230b",
		// mov byte ptr [rsp+30h],0; mov [rsp+28h],bpl; mov [rsp+20h],bpl
		scrolling: "c644243000 40886c2428 40886c2420 488d542440 4889f9 4189f0 4189d9 e8bab7230b",
	},
	"linux-x64": {
		// movzx r8d,r12b; lea rbx,[rbp-60h]; mov rsi,rbx; xor r9d,r9d
		published: "0fb6d3 410fb6cf 450fb6c4 488d5da0 4889de 4531c9 e880df2c0c",
		// the same with mov r9d,r8d
		scrolling: "0fb6d3 410fb6cf 450fb6c4 488d5da0 4889de 4589c1 e880df2c0c",
	},
	"macos-arm64": {
		// add x1,sp,8; mov x0,x22; mov x2,x21; mov x3,x20; mov x4,x19; mov w5,0; mov w6,0; bl
		published: "e1230091 e00316aa e20315aa e30314aa e40313aa 05008052 06008052 9dfcff95",
		// the same with mov x5,x19
		scrolling: "e1230091 e00316aa e20315aa e30314aa e40313aa e50313aa 06008052 9dfcff95",
	},
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: go run ./tools/ceffindscroll <windows-x64|linux-x64|macos-arm64> <engine binary>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintf(os.Stderr, "ceffindscroll: %v\n", err)
		os.Exit(1)
	}
}

func run(platform, path string) error {
	raw, err := os.ReadFile("tools/cef/pin.json")
	if err != nil {
		return err
	}
	var pin struct {
		CEFVersion string `json:"cefVersion"`
	}
	if err := json.Unmarshal(raw, &pin); err != nil {
		return err
	}
	if pin.CEFVersion != cefVersion {
		return fmt.Errorf("tools/cef/pin.json names CEF %s, this change is for %s: if that build has commit 32b9e355 (CEF issue #4372), remove tools/ceffindscroll and its three calls",
			pin.CEFVersion, cefVersion)
	}
	c, ok := calls[platform]
	if !ok {
		return fmt.Errorf("no such platform: %s", platform)
	}
	published, scrolling := decode(c.published), decode(c.scrolling)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	old, err := find(f, published)
	if err != nil {
		return err
	}
	done, err := find(f, scrolling)
	if err != nil {
		return err
	}
	if len(old) == 0 && len(done) == 1 { // a runtime staged by an earlier build
		fmt.Printf("ceffindscroll: %s already scrolls to find matches (offset %#x)\n", path, done[0])
		return nil
	}
	if len(old) != 1 || len(done) != 0 {
		return fmt.Errorf("%s holds the call of CEF %s %d times and the changed call %d times, want 1 and 0", path, cefVersion, len(old), len(done))
	}
	if _, err := f.WriteAt(scrolling, old[0]); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Printf("ceffindscroll: changed the find call at offset %#x of %s\n  from %x\n  to   %x\n", old[0], path, published, scrolling)
	return nil
}

func decode(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

// find returns every offset of want. The Linux engine has 1.5 GB, so the file
// is read piece by piece; the pieces overlap by one byte less than want.
func find(f *os.File, want []byte) ([]int64, error) {
	var at []int64
	piece := make([]byte, 16<<20)
	for start := int64(0); ; start += int64(len(piece) - len(want) + 1) {
		n, err := f.ReadAt(piece, start)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		for from := 0; ; {
			i := bytes.Index(piece[from:n], want)
			if i < 0 {
				break
			}
			at = append(at, start+int64(from+i))
			from += i + 1
		}
		if err != nil {
			return at, nil
		}
	}
}
