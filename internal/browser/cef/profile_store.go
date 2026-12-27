package cef

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/jeffpierce/gormlin/internal/secretstore"
)

const (
	// EnvMockKeychain is set to "1" (by --browser-mock-keychain) to make the
	// macOS shim append Chromium's use-mock-keychain. Helper processes inherit it.
	EnvMockKeychain = "GORMLIN_BROWSER_MOCK_KEYCHAIN"
	// EnvNetLog carries --net-log=FILE to the shim, which passes Chromium's
	// --log-net-log to the browser process (shim_callhome_switches.c).
	EnvNetLog = "GORMLIN_BROWSER_NET_LOG"
	// envPasswordStore carries the Linux password store the shim passes to
	// Chromium as --password-store.
	envPasswordStore = "GORMLIN_BROWSER_PASSWORD_STORE"
)

// ProfileStore says how the content profile's cookies and saved logins are
// protected. It is reported in the cef.host.start receipt so a reader sees the
// protection without opening code.
type ProfileStore struct {
	// Store is "dpapi" (Windows), "keychain" or "mock-keychain" (macOS), or
	// "gnome-libsecret" or "basic" (Linux).
	Store string
	// Cause explains a weaker store: the explicit flag, or why the Secret
	// Service was unavailable. Empty for the strong stores.
	Cause string
	// KeyItem, KeyHolder and KeyOutcome name, on macOS, the Keychain item
	// Chromium reads, where its password is held and how this boot made the
	// item readable without a prompt (package safestorage).
	KeyItem, KeyHolder, KeyOutcome string
}

// PrepareProfileStore picks the profile store for this platform and exports it
// to the environment the shim reads, before CEF starts any process.
func PrepareProfileStore() (ProfileStore, error) {
	return prepareProfileStore(context.Background())
}

// prepareProfileStore is PrepareProfileStore with the Linux Secret Service
// question bounded by ctx, because the question runs on the locked main thread
// and an activation that never completes would otherwise hold it past Start.
func prepareProfileStore(ctx context.Context) (ProfileStore, error) {
	switch runtime.GOOS {
	case "darwin":
		if os.Getenv(EnvMockKeychain) == "1" {
			return ProfileStore{Store: "mock-keychain", Cause: "explicit --browser-mock-keychain"}, nil
		}
		return ProfileStore{Store: "keychain"}, nil
	case "linux":
		store := ProfileStore{Store: "gnome-libsecret"}
		if err := askSecretService(ctx); err != nil {
			if expired := startExpired(ctx); expired != nil {
				return ProfileStore{}, fmt.Errorf("cef: profile store: Secret Service did not answer: %w", expired)
			}
			store = ProfileStore{Store: "basic", Cause: "Secret Service unavailable: " + err.Error()}
		}
		if err := os.Setenv(envPasswordStore, store.Store); err != nil {
			return ProfileStore{}, fmt.Errorf("cef: export password store: %w", err)
		}
		return store, nil
	}
	return ProfileStore{Store: "dpapi"}, nil
}

// startExpired is ctx.Err(), or context.DeadlineExceeded once ctx's deadline
// has passed, because a dial can fail on that deadline before the context
// publishes its expiry (Go 1.26.11 net/dial.go#partialDeadline, net/fd_unix.go#connect),
// and a missed expiry would select the basic store past the start deadline.
func startExpired(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

const (
	secretsName        = "org.freedesktop.secrets"
	secretsService     = "org.freedesktop.Secret.Service"
	secretsPrompt      = "org.freedesktop.Secret.Prompt"
	secretsCollection  = "org.freedesktop.Secret.Collection"
	secretsLoginPath   = dbus.ObjectPath("/org/freedesktop/secrets/collection/login")
	secretsDefaultPath = dbus.ObjectPath("/org/freedesktop/secrets/aliases/default")
)

// askSecretService asks the session bus's Secret Service the question
// go-keyring's Get asks for a missing item: unlock the login collection, or
// the default alias, then search it; nil means the service answered both.
// * It never autolaunches a bus: dbus-launch leaves a daemon that outlives
// the process and activates a Secret Service that has no session to serve.
// * Every call, the prompt's wait, the connection's dial and its handshake end
// with ctx, on a private connection closed on return, so no wait or goroutine outlives it.
func askSecretService(ctx context.Context) error {
	conn, err := dialSessionBus(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.Auth(nil); err != nil {
		return err
	}
	if err := conn.Hello(); err != nil {
		return err
	}
	service := conn.Object(secretsName, "/org/freedesktop/secrets")
	collection := secretsDefaultPath
	var collections []dbus.ObjectPath
	if service.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0, secretsService, "Collections").Store(&collections) == nil {
		for _, path := range collections {
			if path == secretsLoginPath {
				collection = secretsLoginPath
			}
		}
	}
	if err := startExpired(ctx); err != nil {
		return err
	}
	var unlocked []dbus.ObjectPath
	var prompt dbus.ObjectPath
	if err := service.CallWithContext(ctx, secretsService+".Unlock", 0, []dbus.ObjectPath{collection}).Store(&unlocked, &prompt); err != nil {
		return err
	}
	if prompt != "/" {
		granted, err := completePrompt(ctx, conn, prompt)
		if err != nil {
			return err
		}
		unlocked = append(unlocked, granted...)
	}
	if len(unlocked) != 1 || (collection != secretsDefaultPath && unlocked[0] != collection) {
		return fmt.Errorf("failed to unlock correct collection '%v'", collection)
	}
	search := map[string]string{"username": "profile-probe", "service": secretstore.KeyringService}
	var items []dbus.ObjectPath
	return conn.Object(secretsName, collection).CallWithContext(ctx, secretsCollection+".SearchItems", 0, search).Store(&items)
}

// dialSessionBus opens a private session bus connection whose connect ends
// with ctx, because godbus v5.2.2's Dial (conn.go#Dial) connects with net.Dial
// (transport_tcp.go#newTcpTransport, transport_unix.go#newUnixTransport) before
// WithContext applies, so a stalled connect would hold the locked thread past Start.
// * The address is found as godbus v5.2.2's getSessionBusAddress(false) finds
// it (conn.go, conn_other.go#tryDiscoverDbusSessionBusAddress); it never autolaunches.
// * Only unix path or abstract and tcp entries are dialled, the transports
// godbus v5.2.2 registers on Linux whose connect a context can end.
func dialSessionBus(ctx context.Context) (*dbus.Conn, error) {
	address := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if address == "" || address == "autolaunch:" {
		address = discoveredSessionBusAddress()
	}
	if address == "" {
		return nil, errors.New("dbus: couldn't determine address of session bus")
	}
	err := errors.New("dbus: invalid bus address (no transport)")
	for _, entry := range strings.Split(address, ";") {
		var conn *dbus.Conn
		if conn, err = dialBusEntry(ctx, entry); err == nil {
			return conn, nil
		}
		if expired := startExpired(ctx); expired != nil {
			return nil, expired
		}
	}
	return nil, err
}

// discoveredSessionBusAddress is the bus of the user's runtime directory, or "".
func discoveredSessionBusAddress() string {
	runtimeDir := fmt.Sprintf("/run/user/%d", os.Getuid())
	if _, err := os.Stat(filepath.Join(runtimeDir, "bus")); err == nil {
		return "unix:path=" + dbus.EscapeBusAddressValue(filepath.Join(runtimeDir, "bus"))
	}
	if raw, err := os.ReadFile(filepath.Join(runtimeDir, "dbus-session")); err == nil {
		if address, ok := strings.CutPrefix(string(raw), "DBUS_SESSION_BUS_ADDRESS="); ok {
			return strings.TrimRight(address, "\n\r")
		}
	}
	return ""
}

// dialBusEntry connects one "transport:key=value,..." entry with ctx and wraps
// the socket with dbus.NewConn, the context applied.
// * dbus.NewConn passes no file descriptors, which the Secret Service question
// never sends, and unlike dbus.DialUnix it builds on every GOOS this file does.
func dialBusEntry(ctx context.Context, entry string) (*dbus.Conn, error) {
	transport, keys, ok := strings.Cut(entry, ":")
	if !ok {
		return nil, errors.New("dbus: invalid bus address (no transport)")
	}
	var network, target string
	switch transport {
	case "unix":
		path, abstract := busAddressKey(keys, "path"), busAddressKey(keys, "abstract")
		if (path == "") == (abstract == "") {
			return nil, errors.New("dbus: invalid address (set exactly one of path and abstract)")
		}
		network, target = "unix", path
		if abstract != "" {
			target = "@" + abstract
		}
	case "tcp":
		host, port := busAddressKey(keys, "host"), busAddressKey(keys, "port")
		if host == "" || port == "" {
			return nil, errors.New("dbus: unsupported address (must set host and port)")
		}
		network = map[string]string{"": "tcp", "ipv4": "tcp4", "ipv6": "tcp6"}[busAddressKey(keys, "family")]
		if network == "" {
			return nil, errors.New("dbus: invalid tcp family (must be ipv4 or ipv6)")
		}
		target = net.JoinHostPort(host, port)
	default:
		return nil, fmt.Errorf("dbus: session bus transport %q has no connect a context can end", transport)
	}
	var dialer net.Dialer
	socket, err := dialer.DialContext(ctx, network, target)
	if err != nil {
		return nil, err
	}
	conn, err := dbus.NewConn(socket, dbus.WithContext(ctx))
	if err != nil {
		socket.Close()
	}
	return conn, err
}

// busAddressKey is the unescaped value of key in a bus address entry's keys, or "".
func busAddressKey(keys, key string) string {
	for _, pair := range strings.Split(keys, ",") {
		if raw, ok := strings.CutPrefix(pair, key+"="); ok {
			value, err := dbus.UnescapeBusAddressValue(raw)
			if err != nil {
				return ""
			}
			return value
		}
	}
	return ""
}

// completePrompt runs the Secret Service's unlock prompt and returns the
// collections its Completed signal grants; a dismissed prompt grants none.
func completePrompt(ctx context.Context, conn *dbus.Conn, prompt dbus.ObjectPath) ([]dbus.ObjectPath, error) {
	match := []dbus.MatchOption{dbus.WithMatchObjectPath(prompt), dbus.WithMatchInterface(secretsPrompt), dbus.WithMatchMember("Completed")}
	if err := conn.AddMatchSignalContext(ctx, match...); err != nil {
		return nil, err
	}
	signals := make(chan *dbus.Signal, 8)
	conn.Signal(signals)
	defer conn.RemoveSignal(signals)
	if err := conn.Object(secretsName, prompt).CallWithContext(ctx, secretsPrompt+".Prompt", 0, "").Err; err != nil {
		return nil, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case signal, open := <-signals:
			if !open {
				return nil, dbus.ErrClosed
			}
			if signal.Path != prompt || signal.Name != secretsPrompt+".Completed" || len(signal.Body) != 2 {
				continue
			}
			if dismissed, _ := signal.Body[0].(bool); dismissed {
				return nil, nil
			}
			result, _ := signal.Body[1].(dbus.Variant)
			granted, _ := result.Value().([]dbus.ObjectPath)
			return granted, nil
		}
	}
}
