package meter

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

// registries are the package registries, each with every host below it. No
// tunnel goes there, because the meter serves packages itself. See packages.
var registries = []string{
	"proxy.golang.org", "sum.golang.org", "index.golang.org",
	"npmjs.org", "npmjs.com", "yarnpkg.com", "pypi.org", "pythonhosted.org",
}

func isRegistry(host string) bool {
	return slices.ContainsFunc(registries, func(r string) bool { return host == r || strings.HasSuffix(host, "."+r) })
}

// ParseEgress reads .worklode/egress.txt: one host per line, with blank lines
// and comments that start with #. A host stands for itself only, not for the
// hosts below it.
func ParseEgress(text string) ([]string, error) {
	var hosts []string
	for i, line := range strings.Split(text, "\n") {
		line, _, _ = strings.Cut(line, "#")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		host, err := hostName(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		hosts = append(hosts, host)
	}
	return hosts, nil
}

// hostName returns the one way in which the meter writes a host. It takes
// names only: an address says nothing about whose it is, and there are many
// ways to write one.
func hostName(s string) (string, error) {
	host := strings.TrimSuffix(strings.ToLower(s), ".")
	bad := fmt.Errorf("%q is not a host name", clip(s))
	if host == "" || len(host) > 253 {
		return "", bad
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			return "", bad
		}
	}
	// 127.1, 2130706433 and 0x7f.1 are addresses too, to some programs.
	if last := labels[len(labels)-1]; last[0] >= '0' && last[0] <= '9' {
		return "", bad
	}
	return host, nil
}

// allowedHosts is where an agent's tunnels may go.
func (m *Meter) allowedHosts(agentID int64) (map[string]bool, error) {
	var list []string
	if m.cfg.Hosts != nil {
		var err error
		if list, err = m.cfg.Hosts(agentID); err != nil {
			return nil, fmt.Errorf("the hosts that the agent may reach: %w", err)
		}
	}
	hosts := map[string]bool{}
	for _, h := range list {
		host, err := hostName(h)
		if err != nil {
			return nil, fmt.Errorf("the hosts that the agent may reach: %w", err)
		}
		hosts[host] = true
	}
	return hosts, nil
}

// isProvider reports whether host belongs to the model provider. A tunnel
// there would go around the meter, so no list can allow it.
func (m *Meter) isProvider(host string) bool {
	own, err := hostName(m.provider.Hostname())
	if err != nil {
		return false // an address, which no tunnel can go to
	}
	labels := strings.Split(own, ".")
	domain := strings.Join(labels[max(0, len(labels)-2):], ".")
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// unrecognizedName is how TLS says that a server does not know the name it was
// asked for. The agent's program shows it, which is better than a tunnel that
// ends without a word.
const unrecognizedName = "\x15\x03\x01\x00\x02\x02\x70"

// connect is a tunnel to an allowed host. The TLS hello in it has to name the
// same host: one address of a content delivery network serves many sites, and
// the name in the hello picks one of them.
//
// Two ways to such a neighbour stay open, because the meter cannot see them.
// The Host header travels inside TLS, and some networks do not compare it with
// the hello. And the far end can ask for a second hello, which the meter does
// not read.
func (m *Meter) connect(w http.ResponseWriter, r *http.Request, a *account) {
	no := func(status int, reason, why string) {
		m.cfg.Metrics.refused(reason)
		m.log.Warn("the meter refused a tunnel", "agent", a.agent, "host", clip(r.Host), "why", why)
		http.Error(w, why, status)
	}
	name, port, err := net.SplitHostPort(r.Host)
	if err != nil || port != "443" {
		no(http.StatusForbidden, refusedHost, "The sandbox may use port 443 only.")
		return
	}
	host, err := hostName(name)
	if err != nil {
		no(http.StatusForbidden, refusedHost, "The sandbox may reach hosts by name only.")
		return
	}
	if isRegistry(host) {
		no(http.StatusForbidden, refusedPackage, "The sandbox may not reach "+host+". It gets the packages in the lock files from the meter, as GOPROXY and the settings of npm, pnpm, pip and uv say. "+newDependency+".")
		return
	}
	a.mu.Lock()
	allowed := a.hosts[host]
	a.mu.Unlock()
	if !allowed || m.isProvider(host) {
		no(http.StatusForbidden, refusedHost, "The sandbox may not reach "+host+". A project allows a host with a line in .worklode/egress.txt.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	out, err := m.dialHost(ctx, host)
	if err != nil {
		no(http.StatusBadGateway, refusedUnreachable, "The host cannot be reached: "+m.clean(err).Error())
		return
	}
	defer out.Close()
	in, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		no(http.StatusInternalServerError, refusedOther, "The connection cannot become a tunnel.")
		return
	}
	defer in.Close()
	if !a.addTunnel(in) {
		return
	}
	defer a.dropTunnel(in)
	_ = in.SetDeadline(time.Now().Add(m.helloWait))
	if _, err := io.WriteString(in, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	hello, err := checkHello(buffered.Reader, host)
	if err != nil {
		if errors.As(err, new(refused)) {
			m.cfg.Metrics.refused(refusedHello)
			m.log.Warn("the meter refused a tunnel", "agent", a.agent, "host", host, "why", err)
			_, _ = io.WriteString(in, unrecognizedName)
		}
		return
	}
	m.relay(in, io.MultiReader(bytes.NewReader(hello), buffered.Reader), out)
}

// checkHello reads the hello of a tunnel to host, and returns its bytes for the
// far end. When it returns an error, the far end must not get anything.
func checkHello(from io.Reader, host string) ([]byte, error) {
	raw, name, err := readHello(from)
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return nil, refuse("a tunnel in which no whole TLS hello comes in time")
	}
	if err != nil {
		return nil, err
	}
	if named, err := hostName(name); err != nil || named != host {
		return nil, refuse("a TLS hello for %q in a tunnel to %s", clip(name), host)
	}
	return raw, nil
}

// relay copies both ways until both sides are done, or nothing has moved for a
// while. from holds what the agent sent ahead of the answer.
func (m *Meter) relay(in net.Conn, from io.Reader, out net.Conn) {
	// Any byte in either direction keeps both alive.
	touch := func() {
		until := time.Now().Add(m.tunnelIdle)
		_ = in.SetDeadline(until)
		_ = out.SetDeadline(until)
	}
	pump := func(to net.Conn, from io.Reader) {
		buf := make([]byte, 32<<10)
		for {
			n, err := from.Read(buf)
			if n > 0 {
				touch()
				if _, werr := to.Write(buf[:n]); werr != nil {
					in.Close()
					out.Close()
					return
				}
			}
			if err != nil {
				if half, ok := to.(interface{ CloseWrite() error }); ok && err == io.EOF {
					_ = half.CloseWrite()
				} else {
					in.Close()
					out.Close()
				}
				return
			}
		}
	}
	touch()
	done := make(chan struct{})
	go func() { pump(out, from); close(done) }()
	pump(in, out)
	<-done
}

// dialHost connects to port 443 of a host. It looks the name up once and dials
// the address it checked, so a second lookup cannot lead anywhere else.
func (m *Meter) dialHost(ctx context.Context, host string) (net.Conn, error) {
	addrs, lookupErr := m.resolve(ctx, host)
	for _, addr := range addrs {
		if err := publicAddr(addr); err != nil {
			return nil, err
		}
	}
	target := net.JoinHostPort(host, "443")
	proxy, err := m.cfg.Proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: target}, Header: http.Header{}})
	if err != nil {
		return nil, err
	}
	if proxy != nil {
		// The proxy looks the name up itself, and a runner behind one often
		// cannot. The check above is then all that the meter can do.
		return m.dialThrough(ctx, proxy, target)
	}
	if lookupErr != nil {
		return nil, lookupErr
	}
	err = errors.New("the host has no address")
	for _, addr := range addrs {
		var conn net.Conn
		conn, err = m.dial(ctx, "tcp", net.JoinHostPort(addr.Unmap().String(), "443"))
		if err == nil {
			return conn, nil
		}
	}
	return nil, err
}

// dialThrough asks the runner's own proxy for a tunnel to target.
func (m *Meter) dialThrough(ctx context.Context, proxy *url.URL, target string) (net.Conn, error) {
	port := proxy.Port()
	switch {
	case proxy.Scheme != "http" && proxy.Scheme != "https":
		return nil, fmt.Errorf("the runner's proxy speaks %s, which the meter does not", proxy.Scheme)
	case port == "" && proxy.Scheme == "https":
		port = "443"
	case port == "":
		port = "80"
	}
	conn, err := m.dial(ctx, "tcp", net.JoinHostPort(proxy.Hostname(), port))
	if err != nil {
		return nil, fmt.Errorf("the runner's proxy: %w", err)
	}
	if proxy.Scheme == "https" {
		secure := tls.Client(conn, &tls.Config{ServerName: proxy.Hostname()})
		if err := secure.HandshakeContext(ctx); err != nil {
			conn.Close()
			return nil, fmt.Errorf("the runner's proxy: %w", err)
		}
		conn = secure
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: target}, Host: target, Header: http.Header{}}
	if u := proxy.User; u != nil {
		password, _ := u.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(u.Username()+":"+password)))
	}
	br := bufio.NewReader(conn)
	var resp *http.Response
	if err = req.Write(conn); err == nil {
		resp, err = http.ReadResponse(br, req)
	}
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("the runner's proxy: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		conn.Close()
		return nil, fmt.Errorf("the runner's proxy answered %d", resp.StatusCode)
	}
	return &readAhead{Conn: conn, r: br}, nil
}

// readAhead is a connection of which some bytes were read already.
type readAhead struct {
	net.Conn
	r *bufio.Reader
}

func (c *readAhead) Read(p []byte) (int, error) { return c.r.Read(p) }

func (c *readAhead) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Conn.Close()
}

// reserved are address ranges that lead to no host on the public internet, or
// wrap another address that would have to be checked too. netip knows the
// private, loopback, link-local and multicast ones.
var reserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // shared by carriers and clouds
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::ffff:0:0:0/96"),
	netip.MustParsePrefix("64:ff9b::/96"), // IPv4 inside IPv6
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), // IPv4 inside IPv6
	netip.MustParsePrefix("fec0::/10"),
}

// publicAddr refuses an address that is not on the public internet, and the
// runner's own.
func publicAddr(addr netip.Addr) error {
	addr = addr.Unmap()
	no := fmt.Errorf("the address %s is not on the public internet", addr)
	if !addr.IsValid() || addr.Zone() != "" || !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return no
	}
	for _, p := range reserved {
		if p.Contains(addr) {
			return no
		}
	}
	own, err := net.InterfaceAddrs()
	if err != nil {
		return err
	}
	for _, o := range own {
		if n, ok := o.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok && ip.Unmap() == addr {
				return fmt.Errorf("the address %s is the runner's own", addr)
			}
		}
	}
	return nil
}

func (p PlainServer) check() error {
	if p == (PlainServer{}) {
		return nil
	}
	if _, _, err := net.SplitHostPort(p.Addr); err != nil {
		return fmt.Errorf("the address of the Worklode server without TLS: %w", err)
	}
	name, _, err := net.SplitHostPort(p.Host)
	if err != nil {
		return fmt.Errorf("the name of the Worklode server without TLS: %w", err)
	}
	host, err := hostName(name)
	if err != nil || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("the name of the Worklode server without TLS is %q, which programs do not send through a proxy", name)
	}
	return nil
}

// plain passes on a plain HTTP request to the one server that is allowed to
// have no TLS.
func (m *Meter) plain(w http.ResponseWriter, r *http.Request, a *account) {
	p := m.cfg.Plain
	if p.Host == "" || r.URL.Scheme != "http" || !strings.EqualFold(r.URL.Host, p.Host) {
		m.cfg.Metrics.refused(refusedHost)
		m.log.Warn("the meter refused plain HTTP", "agent", a.agent, "host", clip(r.URL.Host))
		http.Error(w, "The sandbox may use https only.", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(a.ctx, cancel)()
	proxy := httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host = "http", p.Addr
			pr.Out.Host = pr.In.URL.Host
			pr.Out.Header.Del("Proxy-Authorization")
		},
		Transport:     m.plainTransport,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, "The Worklode server cannot be reached: "+err.Error(), http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r.WithContext(ctx))
}
