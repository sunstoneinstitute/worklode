package meter

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// recorder keeps what is written to it, and then ends the connection.
type recorder struct {
	net.Conn
	wrote []byte
}

func (r *recorder) Write(p []byte) (int, error) {
	r.wrote = append(r.wrote, p...)
	return 0, errors.New("enough")
}

func (*recorder) SetWriteDeadline(time.Time) error { return nil }
func (*recorder) Close() error                     { return nil }

// tlsHello is what a real client says first when it wants to speak to a host.
// Without a name it says none.
func tlsHello(name string, change func(*tls.Config)) string {
	cfg := &tls.Config{ServerName: name, InsecureSkipVerify: name == ""}
	if change != nil {
		change(cfg)
	}
	r := &recorder{}
	_ = tls.Client(r, cfg).Handshake()
	return string(r.wrote)
}

// inRecords cuts the hello into TLS records of size bytes.
func inRecords(hello string, size int) string {
	var b strings.Builder
	for msg := hello[5:]; msg != ""; {
		part := msg[:min(size, len(msg))]
		msg = msg[len(part):]
		b.WriteString("\x16\x03\x01")
		b.Write(binary.BigEndian.AppendUint16(nil, uint16(len(part))))
		b.WriteString(part)
	}
	return b.String()
}

// encrypted hides the server's name and shows public instead.
func encrypted(t *testing.T, public string) func(*tls.Config) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var c []byte
	c = append(c, 7, 0x00, 0x20, 0, 32) // number, KEM, key
	c = append(c, key.PublicKey().Bytes()...)
	c = append(c, 0, 4, 0, 1, 0, 1, 32, byte(len(public))) // ciphers, longest name
	c = append(c, public...)
	c = append(c, 0, 0)
	list := append([]byte{0xfe, 0x0d, 0, byte(len(c))}, c...)
	list = append([]byte{0, byte(len(list))}, list...)
	return func(cfg *tls.Config) {
		cfg.MinVersion = tls.VersionTLS13
		cfg.EncryptedClientHelloConfigList = list
	}
}

// TestTunnelChecksTheHello opens a tunnel to an allowed host and then asks for
// another one inside it. The far end is where many sites live, so the name in
// the hello decides which one answers.
func TestTunnelChecksTheHello(t *testing.T) {
	n := newNetwork(t)
	b := newBed(t, hostsFor(map[int64][]string{1: {"git.example.com"}}), func(m *Meter) {
		n.use(m)
		m.helloWait = 300 * time.Millisecond
	})
	b.open(1, 0)
	good := tlsHello("git.example.com", nil)
	for name, hello := range map[string]string{
		"the host":               good,
		"in capitals":            strings.Replace(good, "git.example.com", "GIT.Example.COM", 1),
		"in small records":       inRecords(good, 7),
		"with more behind it":    good + "\x14\x03\x03\x00\x01\x01",
		"a large, honest record": tlsHello("git.example.com", func(c *tls.Config) { c.NextProtos = strings.Split(strings.Repeat("some-protocol ", 500), " ")[:500] }),
	} {
		conn, r, resp := b.tunnel(1, "git.example.com:443", "")
		if resp.StatusCode != 200 {
			t.Fatalf("%s: got %d", name, resp.StatusCode)
		}
		io.WriteString(conn, hello)
		conn.CloseWrite()
		if got, err := io.ReadAll(r); err != nil || string(got) != "you said "+hello {
			t.Errorf("%s: %v, and the far end got other bytes than the agent sent: %.40q", name, err, got)
		}
	}
	n.mu.Lock()
	n.heard = nil
	n.mu.Unlock()
	for name, hello := range map[string]string{
		"another host":               tlsHello("drop.evil.example", nil),
		"another host, cut up":       inRecords(tlsHello("drop.evil.example", nil), 1),
		"a host below":               tlsHello("x.git.example.com", nil),
		"no name":                    tlsHello("", nil),
		"an address":                 tlsHello("127.0.0.1", func(c *tls.Config) { c.InsecureSkipVerify = true }),
		"encrypted, with other name": tlsHello("git.example.com", encrypted(t, "public.example.com")),
		"encrypted, same name":       tlsHello("hidden.example.com", encrypted(t, "git.example.com")),
		"HTTP":                       "GET / HTTP/1.1\r\nHost: drop.evil.example\r\n\r\n",
		"SSH":                        "SSH-2.0-OpenSSH_9.9\r\n",
		"half a hello":               good[:len(good)/2],
		"nothing":                    "",
		"an endless hello":           "\x16\x03\x01\x40\x00\x01\xff\xff\xff" + strings.Repeat("x", 100<<10),
	} {
		conn, r, resp := b.tunnel(1, "git.example.com:443", "")
		if resp.StatusCode != 200 {
			t.Fatalf("%s: got %d", name, resp.StatusCode)
		}
		io.WriteString(conn, hello) // and leaves the connection open
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		got, err := io.ReadAll(r)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("%s: the tunnel stays open", name)
		}
		if len(got) > 0 && string(got) != unrecognizedName {
			t.Errorf("%s: the agent got %q", name, got)
		}
		n.mu.Lock()
		if len(n.heard) > 0 {
			t.Errorf("%s: the far end heard %.60q", name, n.heard)
		}
		n.heard = nil
		n.mu.Unlock()
	}
}

// drip sends what it is given byte by byte.
type drip struct {
	net.Conn
	pause time.Duration
}

func (d drip) Write(p []byte) (int, error) {
	for i := range p {
		time.Sleep(d.pause)
		if _, err := d.Conn.Write(p[i : i+1]); err != nil {
			return i, err
		}
	}
	return len(p), nil
}

// TestTLSThroughATunnel speaks real TLS to a real server, from a slow client.
func TestTLSThroughATunnel(t *testing.T) {
	var asked []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.TLS.ServerName)
		io.WriteString(w, "from "+r.TLS.ServerName)
	}))
	defer server.Close()
	n := newNetwork(t)
	n.echo = server.Listener
	b := newBed(t, hostsFor(map[int64][]string{1: {"git.example.com"}}), n.use)
	b.open(1, 0)
	get := func(name string) answer {
		roots := x509.NewCertPool()
		roots.AddCert(server.Certificate())
		tr := &http.Transport{
			Proxy: func(*http.Request) (*url.URL, error) { return url.Parse("http://meter") },
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				c, err := (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(b.m.SocketDir(1), SocketName))
				return drip{Conn: c}, err
			},
			TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: name},
		}
		defer tr.CloseIdleConnections()
		req, _ := http.NewRequest("GET", "https://git.example.com/", nil)
		return do(&http.Client{Transport: tr}, req)
	}
	if a := get("git.example.com"); a.err != nil || a.body != "from git.example.com" {
		t.Errorf("got %+v", a)
	}
	if a := get("other.example.com"); a.err == nil || !strings.Contains(a.err.Error(), "unrecognized name") {
		t.Errorf("got %+v", a)
	}
	if len(asked) != 1 {
		t.Errorf("the server was asked for %q", asked)
	}
	if logs := b.logs.String(); !strings.Contains(logs, `a TLS hello for \"other.example.com\" in a tunnel to git.example.com`) {
		t.Errorf("the log has %s", logs)
	}
}

// TestHelloHasALimitInTime sends a good hello too slowly. Every byte is on
// time, and all of them are not.
func TestHelloHasALimitInTime(t *testing.T) {
	n := newNetwork(t)
	b := newBed(t, hostsFor(map[int64][]string{1: {"git.example.com"}}), func(m *Meter) {
		n.use(m)
		m.helloWait = 200 * time.Millisecond
	})
	b.open(1, 0)
	conn, r, _ := b.tunnel(1, "git.example.com:443", "")
	go func() { _, _ = io.WriteString(drip{conn, 5 * time.Millisecond}, tlsHello("git.example.com", nil)) }()
	start := time.Now()
	_, _ = io.ReadAll(r)
	n.mu.Lock()
	defer n.mu.Unlock()
	if d := time.Since(start); d > 3*time.Second || len(n.heard) > 0 {
		t.Errorf("the tunnel ended after %v, and the far end heard %d bytes", d, len(n.heard))
	}
}

// TestOddHellos builds hellos by hand that a normal client does not send.
func TestOddHellos(t *testing.T) {
	list := func(size int, s string) string {
		return string(binary.BigEndian.AppendUint32(nil, uint32(len(s)))[4-size:]) + s
	}
	ext := func(kind byte, data string) string { return "\x00" + string(kind) + list(2, data) }
	name := func(s string) string { return "\x00" + list(2, s) }
	sni := func(names ...string) string { return ext(0, list(2, strings.Join(names, ""))) }
	start := "\x03\x03" + strings.Repeat("r", 32) + list(1, "session") + list(2, "\x13\x01") + list(1, "\x00")
	wrap := func(body string) string { return "\x16\x03\x01" + list(2, "\x01"+list(3, body)) }
	hello := func(extensions ...string) string { return wrap(start + list(2, strings.Join(extensions, ""))) }

	raw, got, err := readHello(strings.NewReader(hello(ext(10, "x"), sni(name("a.example")), ext(11, "")) + "rest"))
	if err != nil || got != "a.example" || string(raw) != hello(ext(10, "x"), sni(name("a.example")), ext(11, "")) {
		t.Fatalf("read %q of %q, %v", got, raw, err)
	}
	for what, in := range map[string]string{
		"two names":                     hello(sni(name("a.example"), name("b.example"))),
		"two lists of names":            hello(sni(name("a.example")), sni(name("b.example"))),
		"a name of another type":        hello(sni("\x01" + list(2, "a.example"))),
		"an empty name":                 hello(sni(name(""))),
		"an empty list":                 hello(sni()),
		"an empty extension":            hello(ext(0, "")),
		"bytes behind the list":         hello(ext(0, list(2, name("a.example"))+"x")),
		"a list that is too long":       hello(ext(0, "\x00\x40"+name("a.example"))),
		"an extension that is cut off":  hello(sni(name("a.example")), "\x00\x0a\x00\x09x"),
		"half an extension":             hello(sni(name("a.example")), "\x00"),
		"bytes behind the extensions":   wrap(start + list(2, sni(name("a.example"))) + "x"),
		"no extensions":                 wrap(start),
		"nothing at all":                wrap(""),
		"a session that is too long":    wrap("\x03\x03" + strings.Repeat("r", 32) + "\xffx"),
		"a second hello in the record":  "\x16\x03\x01" + list(2, hello(sni(name("a.example")))[5:]+hello(sni(name("b.example")))[5:]),
		"another message":               "\x16\x03\x01" + list(2, "\x02"+list(3, start+list(2, sni(name("a.example"))))),
		"an empty record":               "\x16\x03\x01\x00\x00" + hello(sni(name("a.example"))),
		"an alert first":                unrecognizedName + hello(sni(name("a.example"))),
		"the format of SSL 2":           "\x80\x2e\x01\x03\x01\x00\x15\x00\x00\x00\x10",
		"a length beyond the limit":     "\x16\x03\x01\x00\x04\x01\xff\xff\xff",
		"headers beyond the limit":      inRecords(hello(ext(10, strings.Repeat("x", maxHello/4)), sni(name("a.example"))), 1),
		"a record of more than a hello": "\x16\x03\x01\xff\xff" + strings.Repeat("\x01", 1<<16),
	} {
		if _, name, err := readHello(strings.NewReader(in)); !errors.As(err, new(refused)) || name != "" {
			t.Errorf("%s: %q, %v", what, name, err)
		}
	}
}

// input is a connection on which everything has arrived already.
type input struct {
	recorder
	r io.Reader
}

func (c *input) Read(p []byte) (int, error)    { return c.r.Read(p) }
func (*input) SetReadDeadline(time.Time) error { return nil }
func (*input) RemoteAddr() net.Addr            { return nil }
func (*input) SetDeadline(time.Time) error     { return nil }

// FuzzReadHello holds the meter's reader against a real server's. Where both
// take a hello, they must find the same name.
func FuzzReadHello(f *testing.F) {
	good := tlsHello("git.example.com", nil)
	for _, s := range []string{good, inRecords(good, 9), tlsHello("", nil), good + good, tlsHello("a.example", func(c *tls.Config) { c.MaxVersion = tls.VersionTLS12 })} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		raw, name, err := readHello(bytes.NewReader(in))
		if err != nil {
			return
		}
		if !bytes.HasPrefix(in, raw) {
			t.Fatal("the bytes changed")
		}
		_ = tls.Server(&input{r: bytes.NewReader(raw)}, &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			if h.ServerName != name {
				t.Fatalf("the meter reads %q, and a server %q", name, h.ServerName)
			}
			return nil, errors.New("enough")
		}}).Handshake()
	})
}
