package main

// boot_identity_setup.go covers startup profile selection.

import (
	"context"
	"errors"
	"io"
	"log/slog"
)

func boot(flags cliFlags, stdout, stderr io.Writer, gate Gate, gateErr error) int {
	return bootWithProfile(flags, stdout, stderr, gate, gateErr, selectBootProfile)
}

func selectBootProfile(ctx context.Context, flags cliFlags, early *slog.Logger) (cliFlags, bootProfile, string, error) {
	// Resolve the clicked notification's profile before any profile writes.
	var activationErr error
	flags, activationErr = notificationProfileFlags(flags, early)
	if activationErr != nil {
		return flags, bootProfile{}, linkProfileStage(activationErr), activationErr
	}
	// Resolve the effective bootstrap identity before opening writable state.
	if flags.dumpTranscript && flags.adoptProfileFrom != "" {
		return flags, bootProfile{}, "profile-adoption", errors.New("--dump-transcript cannot adopt a profile; run adoption separately")
	}
	profile, err := prepareBootProfile(ctx, flags, early)
	if err != nil {
		return flags, bootProfile{}, "profile-adoption", err
	}
	return flags, profile, "", nil
}
