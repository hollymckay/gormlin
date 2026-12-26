//go:build linux

package main

import (
	"debug/elf"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"

	cef "github.com/jeffpierce/gormlin/internal/browser/cef"
)

const (
	cefTLSRetryEnv = "_GORMLIN_CEF_TLS_RETRY"
	cefTLSTunable  = "glibc.rtld.optional_static_tls"
)

type cefTLSPrior struct {
	Value   string
	Present bool
}

// Retry only the exact static TLS failure, before config/homes/window boot.
// Reserving CEF's ELF TLS at process startup keeps its real module pathname
// intact: Chromium locates early ICU data relative to that module.
func bootstrapCEF(releaseDir string) (int, error) {
	retried, cleanupErr := finishCEFTLSRetry()
	if cleanupErr != nil {
		return -1000, fmt.Errorf("cef gate: TLS loader handoff: %w", cleanupErr)
	}
	rc, err := cef.Bootstrap(releaseDir)
	var failure *cef.BootstrapError
	if retried || !errors.As(err, &failure) || failure.Result != -1000 ||
		!strings.Contains(failure.Loader, "cannot allocate memory in static TLS block") {
		return rc, err
	}
	if retryErr := execWithCEFTLS(cefLibraryPath(releaseDir)); retryErr != nil {
		return rc, fmt.Errorf("%w; TLS loader retry: %v", err, retryErr)
	}
	return rc, err // syscall.Exec returns only on failure.
}

func execWithCEFTLS(library string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	reserve, err := cefTLSReserve(library)
	if err != nil {
		return err
	}
	prior := cefTLSPrior{}
	prior.Value, prior.Present = os.LookupEnv("GLIBC_TUNABLES")
	parts := []string{}
	for _, part := range strings.Split(prior.Value, ":") {
		if !strings.HasPrefix(part, cefTLSTunable+"=") {
			parts = append(parts, part)
			continue
		}
		value, err := strconv.ParseUint(strings.TrimPrefix(part, cefTLSTunable+"="), 0, 64)
		if err != nil {
			return fmt.Errorf("existing %s is invalid: %w", cefTLSTunable, err)
		}
		if value > reserve {
			reserve = value
		}
	}
	parts = append(parts, cefTLSTunable+"="+strconv.FormatUint(reserve, 10))
	raw, err := json.Marshal(prior)
	if err != nil {
		return err
	}
	environment := make([]string, 0, len(os.Environ())+2)
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "GLIBC_TUNABLES=") && !strings.HasPrefix(value, cefTLSRetryEnv+"=") {
			environment = append(environment, value)
		}
	}
	environment = append(environment, "GLIBC_TUNABLES="+strings.Join(parts, ":"),
		cefTLSRetryEnv+"="+base64.RawStdEncoding.EncodeToString(raw))
	fmt.Fprintf(os.Stderr, "gormlin: stage=cef-loader action=reexec cause=static_tls library=%q reserve_bytes=%d\n", library, reserve)
	return syscall.Exec(executable, os.Args, environment)
}

// glibc's normal optional surplus is 512 bytes. Add the selected ELF's full
// TLS memory size and worst-case alignment, rounded to the OS page size.
// Do not guess from file size or replace a larger caller-selected reserve.
func cefTLSReserve(library string) (uint64, error) {
	file, err := elf.Open(library)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	reserve := uint64(512)
	found := false
	for _, program := range file.Progs {
		if program.Type != elf.PT_TLS {
			continue
		}
		found = true
		alignment := program.Align
		if alignment == 0 {
			alignment = 1
		}
		if program.Memsz > ^uint64(0)-reserve || alignment-1 > ^uint64(0)-reserve-program.Memsz {
			return 0, fmt.Errorf("CEF TLS size overflows")
		}
		reserve += program.Memsz + alignment - 1
	}
	if !found {
		return 0, fmt.Errorf("selected CEF ELF has no TLS segment; cannot size retry")
	}
	page := uint64(os.Getpagesize())
	if reserve > ^uint64(0)-(page-1) {
		return 0, fmt.Errorf("CEF TLS page rounding overflows")
	}
	return (reserve + page - 1) / page * page, nil
}

// The loader consumed the retry setting before Go began. Restore the caller's
// environment before CEF starts children or ordinary application work begins.
func finishCEFTLSRetry() (bool, error) {
	marker, present := os.LookupEnv(cefTLSRetryEnv)
	if !present {
		return false, nil
	}
	if err := os.Unsetenv(cefTLSRetryEnv); err != nil {
		return true, err
	}
	raw, err := base64.RawStdEncoding.DecodeString(marker)
	if err != nil {
		return true, fmt.Errorf("invalid TLS retry marker")
	}
	var prior cefTLSPrior
	if err := json.Unmarshal(raw, &prior); err != nil {
		return true, fmt.Errorf("invalid TLS retry state")
	}
	if prior.Present {
		err = os.Setenv("GLIBC_TUNABLES", prior.Value)
	} else {
		err = os.Unsetenv("GLIBC_TUNABLES")
	}
	if err == nil {
		fmt.Fprintln(os.Stderr, "gormlin: stage=cef-loader action=tls_reserve_ready")
	}
	return true, err
}
