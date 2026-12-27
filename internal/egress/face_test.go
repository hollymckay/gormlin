package egress

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jeffpierce/gormlin/internal/seam"
)

// fakeResolver answers A and AAAA queries from table over an in-memory pipe,
// so a test resolves names without reaching DNS. An unlisted name does not exist.
func fakeResolver(table map[string][]string) *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go serveFakeDNS(server, table)
		return client, nil
	}}
}

// serveFakeDNS speaks DNS over TCP framing, which the Go resolver uses on a
// connection that is not a net.PacketConn.
func serveFakeDNS(conn net.Conn, table map[string][]string) {
	defer conn.Close()
	for {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second)) // bounds every read and write below
		var size [2]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		query := make([]byte, binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(conn, query); err != nil {
			return
		}
		var labels []string
		i := 12
		for i < len(query) && query[i] != 0 {
			n := int(query[i])
			if i+1+n > len(query) {
				return
			}
			labels = append(labels, string(query[i+1:i+1+n]))
			i += 1 + n
		}
		if i+5 > len(query) {
			return
		}
		queryType := binary.BigEndian.Uint16(query[i+1:])
		addresses, known := table[strings.ToLower(strings.Join(labels, "."))]
		var answers []byte
		count := 0
		for _, text := range addresses {
			ip := net.ParseIP(text)
			data, recordType := ip.To4(), uint16(1)
			if data == nil {
				data, recordType = ip.To16(), 28
			}
			if queryType != recordType {
				continue
			}
			answers = append(answers, 0xC0, 0x0C, 0, byte(recordType), 0, 1, 0, 0, 0, 60, 0, byte(len(data)))
			answers = append(answers, data...)
			count++
		}
		flags := byte(0x80) // no error
		if !known {
			flags = 0x83 // name error
		}
		reply := []byte{0, 0, query[0], query[1], 0x81, flags, 0, 1, 0, byte(count), 0, 0, 0, 0}
		reply = append(reply, query[12:i+5]...)
		reply = append(reply, answers...)
		binary.BigEndian.PutUint16(reply, uint16(len(reply)-2))
		if _, err := conn.Write(reply); err != nil {
			return
		}
	}
}

// A browser MCP face caller reaches only public
// http and https destinations and about:blank, and no agent egress row,
// allowlist entry or Full tier can widen that.
func TestFaceNavigationPolicy(t *testing.T) {
	guard := func(rows ...seam.AgentEgress) *Guard {
		return &Guard{Security: func() seam.SecurityConfig { return seam.SecurityConfig{Egress: rows} }}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	defer RegisterListener(ln.Addr())()

	const scheme = "is not an allowed scheme"
	g := guard(
		seam.AgentEgress{Agent: "full", Mode: seam.EgressDefault},
		seam.AgentEgress{Agent: "listed", Mode: seam.EgressAllowlist, Allow: []string{"10.0.0.5"}},
	)
	g.FullAccess = func(context.Context) bool { return true }
	g.Resolver = fakeResolver(map[string][]string{
		"public.test":    {"93.184.216.34"},
		"six.test":       {"2606:2800:220:1::1"},
		"private.test":   {"10.1.2.3"},
		"mixed.test":     {"93.184.216.34", "127.0.0.1"},
		"mixed-six.test": {"93.184.216.34", "::1"},
		"localhost":      {"127.0.0.1"},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// rule "" admits; unchecked wants an error that is not a *Denied.
	cases := []struct {
		name, url, rule string
		unchecked       bool
	}{
		{name: "http name", url: "http://public.test/path?q=1#f"},
		{name: "https name", url: "https://public.test:8443/"},
		{name: "https top port", url: "https://public.test:65535/"},
		{name: "https upper scheme", url: "HTTPS://public.test/"},
		{name: "https v6 name", url: "https://six.test/"},
		{name: "http public literal", url: "http://93.184.216.34/"},
		{name: "https public v6 literal", url: "https://[2606:2800:220:1::1]/"},
		{name: "about blank", url: "about:blank"},
		{name: "about blank trimmed upper scheme", url: "  ABOUT:blank\n"},

		{name: "about blank query", url: "about:blank?x", rule: scheme},
		{name: "about blank empty query", url: "about:blank?", rule: scheme},
		{name: "about blank fragment", url: "about:blank#x", rule: scheme},
		{name: "about blank host", url: "about://blank", rule: scheme},
		{name: "about other", url: "about:config", rule: scheme},
		{name: "data", url: "data:text/html,x", rule: scheme},
		{name: "file", url: "file:///etc/passwd", rule: scheme},
		{name: "ws", url: "ws://public.test/", rule: scheme},
		{name: "wss", url: "wss://public.test/", rule: scheme},
		{name: "ftp", url: "ftp://public.test/", rule: scheme},
		{name: "javascript", url: "javascript:alert(1)", rule: scheme},
		{name: "chrome", url: "chrome://settings", rule: scheme},
		{name: "view-source", url: "view-source:https://public.test/", rule: scheme},
		{name: "blob", url: "blob:https://public.test/id", rule: scheme},
		{name: "empty", url: "", rule: scheme},
		{name: "blank", url: "   ", rule: scheme},
		{name: "relative path", url: "/path", rule: scheme},
		{name: "relative name", url: "public.test/path", rule: scheme},
		{name: "scheme relative", url: "//public.test/", rule: scheme},
		{name: "malformed escape", url: "http://public.test/%zz", rule: "is not a valid URL"},
		{name: "malformed control", url: "http://public.test/\x00", rule: "is not a valid URL"},
		{name: "malformed port", url: "http://public.test:port/", rule: "is not a valid URL"},
		{name: "malformed userinfo", url: "http://public.test\\@127.0.0.1/", rule: "is not a valid URL"},
		{name: "hostless", url: "http:///path", rule: "has no host"},
		{name: "hostless opaque", url: "https:public.test", rule: "has no host"},
		{name: "hostless port", url: "http://:80/", rule: "has no host"},
		{name: "port above range", url: "https://public.test:65536/", rule: "has a port outside 1-65535"},
		{name: "port above range literal", url: "http://93.184.216.34:70000/", rule: "has a port outside 1-65535"},
		{name: "port overflow", url: "https://public.test:99999999999999999999/", rule: "has a port outside 1-65535"},
		{name: "port zero", url: "https://public.test:0/", rule: "has a port outside 1-65535"},
		{name: "port before resolution", url: "https://missing.test:65536/", rule: "has a port outside 1-65535"},

		{name: "loopback v4", url: "http://127.0.0.1/", rule: "is loopback"},
		{name: "loopback v4 high", url: "http://127.8.8.8:8080/", rule: "is loopback"},
		{name: "loopback v6", url: "http://[::1]/", rule: "is loopback"},
		{name: "loopback v4-mapped v6", url: "http://[::ffff:127.0.0.1]/", rule: "is loopback"},
		{name: "loopback behind userinfo", url: "http://public.test@127.0.0.1/", rule: "is loopback"},
		{name: "localhost", url: "http://localhost/", rule: "is loopback"},
		{name: "unspecified v4", url: "http://0.0.0.0/", rule: "is loopback"},
		{name: "unspecified v6", url: "http://[::]/", rule: "is loopback"},
		{name: "private 10", url: "http://10.0.0.5/", rule: "is private"},
		{name: "private 172", url: "https://172.16.0.1/", rule: "is private"},
		{name: "private 192", url: "https://192.168.0.4/", rule: "is private"},
		{name: "private v6", url: "http://[fd12::1]/", rule: "is private"},
		{name: "cgnat", url: "http://100.64.0.1/", rule: "is private"},
		{name: "metadata", url: "http://169.254.169.254/latest", rule: "is a cloud metadata address"},
		{name: "metadata in cgnat", url: "http://100.100.100.200/", rule: "is a cloud metadata address"},
		{name: "link-local v4", url: "http://169.254.1.1/", rule: "is link-local"},
		{name: "link-local v6", url: "http://[fe80::1]/", rule: "is link-local"},
		{name: "own listener", url: "http://" + ln.Addr().String() + "/", rule: "is a Gormlin listener"},
		{name: "name to private", url: "https://private.test/", rule: "is private"},
		{name: "name to public and loopback", url: "https://mixed.test/", rule: "is loopback"},
		{name: "name to public and v6 loopback", url: "https://mixed-six.test/", rule: "is loopback"},

		{name: "unresolvable", url: "https://missing.test/", unchecked: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := g.CheckFaceNavigation(ctx, c.url)
			var denied *Denied
			switch {
			case c.unchecked:
				if err == nil || errors.As(err, &denied) {
					t.Fatalf("%q: got %v, want an error that is not a denial", c.url, err)
				}
			case c.rule == "":
				if err != nil {
					t.Fatalf("%q: got %v, want admitted", c.url, err)
				}
			case !errors.As(err, &denied) || !strings.Contains(denied.Rule, c.rule):
				t.Fatalf("%q: got %v, want a denial whose rule contains %q", c.url, err, c.rule)
			case denied.Mode != seam.EgressDenyPrivate:
				t.Fatalf("%q: denial names policy %q, want %q", c.url, denied.Mode, seam.EgressDenyPrivate)
			}
		})
	}

	// Each row's agent policy admits the URL, so only the face's own fixed
	// policy can be what refuses it.
	for _, c := range []struct{ name, agent, url, rule string }{
		{"full tier under default mode", "full", "http://169.254.169.254/latest", "is a cloud metadata address"},
		{"allowlisted private literal", "listed", "http://10.0.0.5/", "is private"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := g.CheckURL(ctx, c.agent, c.url); err != nil {
				t.Fatalf("agent %s must be admitted to %s by its own policy: %v", c.agent, c.url, err)
			}
			var denied *Denied
			if err := g.CheckFaceNavigation(ctx, c.url); !errors.As(err, &denied) || !strings.Contains(denied.Rule, c.rule) {
				t.Fatalf("face navigation to %s: got %v, want a denial whose rule contains %q", c.url, err, c.rule)
			}
		})
	}
}
