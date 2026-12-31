package meter

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const publicIP = "93.184.216.34"

// network stands in for the names and hosts of the internet.
type network struct {
	mu     sync.Mutex
	names  map[string][]string // the answers to a lookup
	dialed []string
	lookup int
	echo   net.Listener // where every connection ends up
	heard  []byte       // what came in there, on all connections
}

func newNetwork(t *testing.T) *network {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	n := &network{echo: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { // answers when the other side is done
				defer c.Close()
				var all []byte
				buf := make([]byte, 4096)
				for {
					got, err := c.Read(buf)
					all = append(all, buf[:got]...)
					n.mu.Lock()
					n.heard = append(n.heard, buf[:got]...)
					n.mu.Unlock()
					if err != nil {
						break
					}
				}
				fmt.Fprintf(c, "you said %s", all)
			}()
		}
	}()
	n.names = map[string][]string{
		"git.example.com": {publicIP}, "proxy.golang.org": {publicIP}, "other.example.com": {publicIP},
		"private.example.com": {"10.0.0.5"}, "mixed.example.com": {publicIP, "127.0.0.1"},
		"api.provider.example": {publicIP}, "provider.example": {publicIP},
	}
	return n
}

func (n *network) use(m *Meter) {
	m.resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.lookup++
		var addrs []netip.Addr
		for _, s := range n.names[host] {
			addrs = append(addrs, netip.MustParseAddr(s))
		}
		if addrs == nil {
			return nil, errors.New("no such host")
		}
		return addrs, nil
	}
	real := m.dial
	m.dial = func(ctx context.Context, kind, addr string) (net.Conn, error) {
		n.mu.Lock()
		n.dialed = append(n.dialed, addr)
		n.mu.Unlock()
		if strings.HasPrefix(addr, publicIP) {
			addr = n.echo.Addr().String()
		}
		return real(ctx, kind, addr)
	}
}

func hostsFor(hosts map[int64][]string) func(*Config) {
	return func(c *Config) {
		c.Hosts = func(agent int64) ([]string, error) { return hosts[agent], nil }
	}
}

// tunnel sends CONNECT to an agent's socket, with early as the first bytes
// behind it.
func (b *bed) tunnel(agent int64, target, early string) (*net.UnixConn, *bufio.Reader, *http.Response) {
	b.t.Helper()
	conn, err := net.Dial("unix", filepath.Join(b.m.SocketDir(agent), SocketName))
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n%s", target, target, early)
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, &http.Request{Method: "CONNECT"})
	if err != nil {
		b.t.Fatal(err)
	}
	return conn.(*net.UnixConn), r, resp
}

func TestTunnel(t *testing.T) {
	n := newNetwork(t)
	b := newBed(t, hostsFor(map[int64][]string{1: {"Git.Example.com."}, 2: {"other.example.com"}}), n.use)
	b.open(1, 0)
	b.open(2, 0)
	all := tlsHello("git.example.com", nil) + "and more"
	for _, early := range []int{0, 1, 100, len(all) - 3, len(all)} { // bytes sent ahead of the answer
		conn, r, resp := b.tunnel(1, "git.example.com:443", all[:early])
		if resp.StatusCode != 200 {
			t.Fatalf("got %d", resp.StatusCode)
		}
		io.WriteString(conn, all[early:])
		conn.CloseWrite()
		if got, err := io.ReadAll(r); err != nil || string(got) != "you said "+all {
			t.Errorf("%d bytes early: got %q, %v", early, got, err)
		}
	}
	if !slices.Equal(n.dialed, slices.Repeat([]string{publicIP + ":443"}, 5)) {
		t.Errorf("dialed %q", n.dialed)
	}
	for _, c := range []struct {
		agent  int64
		target string
		want   int
	}{{1, "GIT.example.com.:443", 200}, {1, "other.example.com:443", 403}, {2, "other.example.com:443", 200}, {2, "git.example.com:443", 403}, {1, "proxy.golang.org:443", 403}} {
		if _, _, resp := b.tunnel(c.agent, c.target, ""); resp.StatusCode != c.want {
			t.Errorf("agent %d to %s: got %d, want %d", c.agent, c.target, resp.StatusCode, c.want)
		}
	}
}

// TestTunnelRefusals allows every host in the list and still refuses them,
// because of the port, the address or whose host it is.
func TestTunnelRefusals(t *testing.T) {
	n := newNetwork(t)
	b := newBed(t, func(c *Config) {
		hostsFor(map[int64][]string{1: {"git.example.com", "private.example.com", "mixed.example.com", "nowhere.example.com", "api.provider.example", "www.provider.example", "provider.example"}})(c)
		c.ProviderURL = "https://api.provider.example"
	}, n.use)
	b.open(1, 0)
	for _, target := range []string{
		"git.example.com:80", "git.example.com:22", "git.example.com:0443", "git.example.com:https", "git.example.com",
		"example.com:443", "x.git.example.com:443", "git.example.com.evil.example:443", "git.example.com..:443", ":443",
		"127.0.0.1:443", publicIP + ":443", "[::1]:443", "[::ffff:127.0.0.1]:443", "2130706433:443", "0x7f.1:443", "127.1:443", "localhost:443",
		"private.example.com:443", "mixed.example.com:443", "nowhere.example.com:443",
		"api.provider.example:443", "www.provider.example:443", "provider.example:443", "API.PROVIDER.EXAMPLE.:443",
	} {
		if _, _, resp := b.tunnel(1, target, ""); resp.StatusCode < 400 {
			t.Errorf("%s: got %d", target, resp.StatusCode)
		}
	}
	if len(n.dialed) != 0 {
		t.Errorf("dialed %q", n.dialed)
	}
}

// TestRebinding changes a name's address after the meter has checked it.
func TestRebinding(t *testing.T) {
	n := newNetwork(t)
	b := newBed(t, hostsFor(map[int64][]string{1: {"rebind.example.com"}}), func(m *Meter) {
		n.use(m)
		first := m.resolve
		m.resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			defer func() { n.mu.Lock(); n.names[host] = []string{"127.0.0.1"}; n.mu.Unlock() }()
			return first(ctx, host)
		}
	})
	n.names["rebind.example.com"] = []string{publicIP}
	b.open(1, 0)
	if _, _, resp := b.tunnel(1, "rebind.example.com:443", ""); resp.StatusCode != 200 {
		t.Errorf("got %d", resp.StatusCode)
	}
	if n.lookup != 1 || !slices.Equal(n.dialed, []string{publicIP + ":443"}) {
		t.Errorf("%d lookups, dialed %q", n.lookup, n.dialed)
	}
	if _, _, resp := b.tunnel(1, "rebind.example.com:443", ""); resp.StatusCode != 502 || len(n.dialed) != 1 {
		t.Errorf("after the change: got %d, dialed %q", resp.StatusCode, n.dialed)
	}
}

func TestPublicAddr(t *testing.T) {
	for _, s := range []string{publicIP, "2606:2800:220:1:248:1893:25c8:1946", "::ffff:" + publicIP} {
		if err := publicAddr(netip.MustParseAddr(s)); err != nil {
			t.Error(err)
		}
	}
	for _, s := range []string{
		"0.0.0.0", "0.1.2.3", "10.1.2.3", "100.64.0.1", "100.127.255.255", "127.0.0.1", "127.9.9.9", "169.254.169.254", "172.16.0.1", "172.31.9.9",
		"192.168.1.1", "192.0.0.8", "198.18.0.1", "224.0.0.1", "239.1.1.1", "240.0.0.1", "255.255.255.255",
		"::", "::1", "::7f00:1", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "::ffff:0:127.0.0.1", "64:ff9b::7f00:1", "64:ff9b:1::1", "2002:7f00:1::", "2001::1",
		"fc00::1", "fd12::1", "fe80::1", "fe80::1%eth0", "fec0::1", "ff02::1", "2001:db8::1", "100::1",
	} {
		if err := publicAddr(netip.MustParseAddr(s)); err == nil {
			t.Errorf("%s counts as public", s)
		}
	}
	if err := publicAddr(netip.Addr{}); err == nil {
		t.Error("no address counts as public")
	}
}

// TestRunnersProxy puts a proxy between the meter and the internet.
func TestRunnersProxy(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	n := newNetwork(t)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.Host+" "+r.Header.Get("Proxy-Authorization"))
		mu.Unlock()
		if strings.HasPrefix(r.Host, "other") {
			w.WriteHeader(403)
			return
		}
		out, err := net.Dial("tcp", n.echo.Addr().String())
		if err != nil {
			return
		}
		in, buf, _ := http.NewResponseController(w).Hijack()
		// The first bytes of the tunnel come together with the answer.
		io.WriteString(in, "HTTP/1.1 200 OK\r\n\r\nfirst, ")
		go func() { io.Copy(out, buf); out.(*net.TCPConn).CloseWrite() }()
		io.Copy(in, out)
		in.Close()
	}))
	defer proxy.Close()
	via, _ := url.Parse(proxy.URL)
	via.User = url.UserPassword("me", "pass")
	b := newBed(t, func(c *Config) {
		hostsFor(map[int64][]string{1: {"git.example.com", "unresolved.example.com", "private.example.com", "other.example.com"}})(c)
		c.Proxy = func(r *http.Request) (*url.URL, error) {
			if r.URL.Scheme != "https" {
				return nil, nil
			}
			return via, nil
		}
	}, n.use)
	b.open(1, 0)
	conn, r, resp := b.tunnel(1, "git.example.com:443", "")
	if resp.StatusCode != 200 {
		t.Fatalf("got %d", resp.StatusCode)
	}
	hello := tlsHello("git.example.com", nil)
	io.WriteString(conn, hello)
	conn.CloseWrite()
	if got, _ := io.ReadAll(r); string(got) != "first, you said "+hello {
		t.Errorf("got %q", got)
	}
	for target, want := range map[string]int{"unresolved.example.com:443": 200, "private.example.com:443": 502, "other.example.com:443": 502, "evil.example.com:443": 403} {
		if _, _, resp := b.tunnel(1, target, ""); resp.StatusCode != want {
			t.Errorf("%s: got %d, want %d", target, resp.StatusCode, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	password := "Basic " + base64.StdEncoding.EncodeToString([]byte("me:pass"))
	slices.Sort(asked)
	if want := []string{"CONNECT git.example.com:443 " + password, "CONNECT other.example.com:443 " + password, "CONNECT unresolved.example.com:443 " + password}; !slices.Equal(asked, want) {
		t.Errorf("the proxy was asked %q", asked)
	}
}

// TestPlainServer is the one way to speak HTTP without TLS.
func TestPlainServer(t *testing.T) {
	var got *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		if r.URL.Path == "/away" {
			http.Redirect(w, r, "http://169.254.169.254/", 302)
			return
		}
		io.WriteString(w, "worklode")
	}))
	defer server.Close()
	b := newBed(t, func(c *Config) {
		c.Plain = PlainServer{Host: "lode.internal:8080", Addr: strings.TrimPrefix(server.URL, "http://")}
	}, nil)
	key := b.open(1, 0)
	path := filepath.Join(b.m.SocketDir(1), SocketName)
	client := &http.Client{
		Transport: &http.Transport{
			Proxy: func(*http.Request) (*url.URL, error) { return url.Parse("http://agent:" + key + "@meter") },
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", path)
			},
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	get := func(url string) answer {
		req, _ := http.NewRequest("GET", url, nil)
		req.Header.Set("Authorization", "Bearer task-token")
		return do(client, req)
	}
	if a := get("http://lode.internal:8080/api/v1/tasks?x=1"); a.status != 200 || a.body != "worklode" {
		t.Fatalf("got %+v", a)
	}
	if got.Host != "lode.internal:8080" || got.URL.String() != "/api/v1/tasks?x=1" || got.Header.Get("Authorization") != "Bearer task-token" || got.Header.Get("Proxy-Authorization") != "" {
		t.Errorf("the server got %s %s %v", got.Host, got.URL, got.Header)
	}
	if a := get("http://lode.internal:8080/away"); a.status != 302 {
		t.Errorf("the meter followed a redirect: %+v", a)
	}
	got = nil
	for _, url := range []string{"http://lode.internal/", "http://lode.internal:8081/", "http://git.example.com/", "http://proxy.golang.org/", "http://127.0.0.1:8080/", b.fake.srv.URL + "/v1/messages"} {
		if a := get(url); a.status != 403 {
			t.Errorf("%s: got %d", url, a.status)
		}
	}
	if got != nil || b.fake.calls() != 0 {
		t.Error("a refused request went out")
	}
}

func TestTunnelsEndWithTheLaunch(t *testing.T) {
	n := newNetwork(t)
	b := newBed(t, hostsFor(map[int64][]string{1: {"git.example.com"}, 2: {"git.example.com"}}), n.use)
	b.open(1, 0)
	b.open(2, 0)
	hello := tlsHello("git.example.com", nil)
	_, mine, _ := b.tunnel(1, "git.example.com:443", hello)
	_, silent, _ := b.tunnel(1, "git.example.com:443", "") // the meter waits for a hello
	theirs, others, _ := b.tunnel(2, "git.example.com:443", hello)
	b.m.Pause() // a pause is for model calls
	if _, err := b.m.Close(1); err != nil {
		t.Fatal(err)
	}
	for _, r := range []io.Reader{mine, silent} {
		if got, err := io.ReadAll(r); len(got) != 0 || err != nil {
			t.Errorf("the tunnel went on: %q, %v", got, err)
		}
	}
	theirs.CloseWrite()
	if got, _ := io.ReadAll(others); string(got) != "you said "+hello {
		t.Errorf("the other launch's tunnel ended: %q", got)
	}
}

func TestIdleTunnelEnds(t *testing.T) {
	n := newNetwork(t)
	b := newBed(t, hostsFor(map[int64][]string{1: {"git.example.com"}}), func(m *Meter) { n.use(m); m.tunnelIdle = 50 * time.Millisecond })
	b.open(1, 0)
	_, r, _ := b.tunnel(1, "git.example.com:443", tlsHello("git.example.com", nil))
	if _, err := r.ReadByte(); err != io.EOF {
		t.Errorf("an idle tunnel: %v", err)
	}
}

// TestTunnelOnTCPNeedsTheKey checks the proxy password, which stands in for
// the socket.
func TestTunnelOnTCPNeedsTheKey(t *testing.T) {
	n := newNetwork(t)
	b := newBed(t, func(c *Config) {
		hostsFor(map[int64][]string{1: {"git.example.com"}})(c)
		c.Listen = "127.0.0.1:0"
	}, n.use)
	one, two := b.open(1, 0), b.open(2, 0)
	ask := func(network, addr, password string) int {
		conn, err := net.Dial(network, addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		header := ""
		if password != "" {
			header = "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("agent:"+password)) + "\r\n"
		}
		fmt.Fprintf(conn, "CONNECT git.example.com:443 HTTP/1.1\r\nHost: git.example.com:443\r\n%s\r\n", header)
		resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: "CONNECT"})
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode == 407 && resp.Header.Get("Proxy-Authenticate") == "" {
			t.Error("a 407 without Proxy-Authenticate")
		}
		return resp.StatusCode
	}
	tcp, socket := b.m.Addr().String(), filepath.Join(b.m.SocketDir(1), SocketName)
	for _, c := range []struct {
		network, addr, password string
		want                    int
	}{
		{"tcp", tcp, "", 407}, {"tcp", tcp, "wrong", 407}, {"tcp", tcp, one, 200}, {"tcp", tcp, two, 403},
		{"unix", socket, "", 200}, {"unix", socket, one, 200}, {"unix", socket, two, 407},
	} {
		if got := ask(c.network, c.addr, c.password); got != c.want {
			t.Errorf("%s with %.12q: got %d, want %d", c.network, c.password, got, c.want)
		}
	}
	b.m.Close(1)
	if got := ask("tcp", tcp, one); got != 403 {
		t.Errorf("after Close: got %d", got)
	}
}

func TestParseEgress(t *testing.T) {
	got, err := ParseEgress("# ours\n\nExample.com\r\n  files.example.com.  # with a comment\n")
	if err != nil || !slices.Equal(got, []string{"example.com", "files.example.com"}) {
		t.Errorf("got %q, %v", got, err)
	}
	for _, line := range []string{"*.example.com", "https://example.com", "example.com:443", "example.com/path", "10.0.0.1", "::1", "0x7f.0.0.1", "127.1", "a b", "exämple.com", ".", "a..b"} {
		if got, err := ParseEgress("ok.example.com\n" + line); err == nil || !strings.Contains(err.Error(), "line 2") {
			t.Errorf("%q: got %q, %v", line, got, err)
		}
	}
	b := newBed(t, hostsFor(map[int64][]string{1: {"10.0.0.1"}}), nil)
	if _, err := b.m.Open(1, 0); err == nil {
		t.Error("a launch may reach an address")
	}
}

// TestSocketPathTooLong says what to do about a state directory in which no
// agent can start.
func TestSocketPathTooLong(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("long", 30))
	if _, err := listenSocket(dir); err == nil || !strings.Contains(err.Error(), "give the runner a shorter --state-dir") {
		t.Errorf("listenSocket = %v", err)
	}
}
