// Package clickhouse is a read-only client for the worklode database in
// ClickStack's ClickHouse (WL-REQ-1234, WL-REQ-279), which
// deploy/clickhouse/worklode.sql builds from the agents' telemetry. It speaks
// the HTTP interface with the standard library alone, because Worklode runs a
// handful of aggregate SELECTs and needs no driver.
package clickhouse

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// defaultTimeout bounds one query. The server cannot set max_execution_time
// for itself: a user with readonly=1 may change no setting.
const defaultTimeout = 30 * time.Second

// maxErrorBody caps how much of a failed response reaches an error string.
const maxErrorBody = 512

// ErrUnavailable marks a ClickHouse that did not answer the query: a refused
// connection, a timeout, an HTTP error or a stream that broke off. Callers
// degrade on it (WL-REQ-279, WL-REQ-1234) instead of failing the request.
var ErrUnavailable = errors.New("clickhouse unavailable")

// Client reads from one ClickHouse. A nil *Client is the unconfigured state:
// Configured reports false and Query answers ErrUnavailable.
type Client struct {
	endpoint string
	user     string
	password string
	database string
	http     *http.Client
	reader   string
	metrics  *Metrics
}

// Open parses dsn, the value of LODE_CLICKHOUSE_DSN, and returns a client for
// it. It does not connect. An empty dsn returns a nil client and no error.
//
// The form is http[s]://user:password@host[:port][/database]. The scheme
// clickhouse:// is read as http://. The database defaults to worklode, and the
// port to 8123, or 8443 for https.
func Open(dsn string) (*Client, error) {
	if dsn == "" {
		return nil, nil
	}
	u, err := url.Parse(dsn)
	if err != nil {
		// url.Error quotes the input, which holds the password.
		return nil, errors.New("parse LODE_CLICKHOUSE_DSN: not a valid URL")
	}
	port := "8123"
	switch u.Scheme {
	case "http", "clickhouse":
		u.Scheme = "http"
	case "https":
		port = "8443"
	default:
		return nil, fmt.Errorf("parse LODE_CLICKHOUSE_DSN: scheme %q is not http, https or clickhouse", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, errors.New("parse LODE_CLICKHOUSE_DSN: no host")
	}
	if u.RawQuery != "" {
		return nil, errors.New("parse LODE_CLICKHOUSE_DSN: query parameters are not supported")
	}
	if u.Port() == "" {
		u.Host += ":" + port
	}
	c := &Client{
		database: strings.Trim(u.Path, "/"),
		http:     &http.Client{Timeout: defaultTimeout},
	}
	if c.database == "" {
		c.database = "worklode"
	}
	if u.User != nil {
		c.user = u.User.Username()
		c.password, _ = u.User.Password()
	}
	c.endpoint = (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"}).String()
	return c, nil
}

// Reader returns a client over the same ClickHouse that counts its queries in m
// under reader, a fixed name such as "activity". A nil client stays nil.
func (c *Client) Reader(reader string, m *Metrics) *Client {
	if c == nil {
		return nil
	}
	named := *c
	named.reader, named.metrics = reader, m
	return &named
}

// Configured reports whether there is a ClickHouse to read.
func (c *Client) Configured() bool { return c != nil }

// Params are a query's bound values, one per {name:Type} placeholder. A value
// is a string, an int, an int64, a bool, a time.Time (bound as nanoseconds
// since the epoch, for fromUnixTimestamp64Nano) or a []string.
type Params map[string]any

// Row is one result row, a JSON value per selected column.
type Row []json.RawMessage

// Query runs one SELECT and calls each for every row in order. The query names
// no FORMAT. An error from each stops the read and is returned as it is.
func (c *Client) Query(ctx context.Context, query string, params Params, each func(Row) error) error {
	if c == nil {
		return fmt.Errorf("no ClickHouse is configured: %w", ErrUnavailable)
	}
	start := time.Now()
	err := c.query(ctx, query, params, each)
	outcome := "ok"
	switch {
	case err == nil:
	case ctx.Err() != nil:
		outcome = "canceled"
	case errors.Is(err, ErrUnavailable):
		outcome = "error"
	default:
		outcome = "rejected"
	}
	c.metrics.observe(c.reader, outcome, time.Since(start))
	return err
}

func (c *Client) query(ctx context.Context, query string, params Params, each func(Row) error) error {
	args := url.Values{"database": {c.database}}
	for name, v := range params {
		s, err := bind(v)
		if err != nil {
			return fmt.Errorf("bind %s: %w", name, err)
		}
		args.Set("param_"+name, s)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"?"+args.Encode(),
		strings.NewReader(query+"\nFORMAT JSONCompactEachRow"))
	if err != nil {
		return fmt.Errorf("build ClickHouse request: %w", err)
	}
	// Headers rather than basic auth in the URL, so no error text can carry
	// the password.
	req.Header.Set("X-ClickHouse-User", c.user)
	req.Header.Set("X-ClickHouse-Key", c.password)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the wrapper repeats the URL and every bound value
		}
		return fmt.Errorf("query ClickHouse: %w: %w", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		return fmt.Errorf("query ClickHouse: %w: status %d: %s", ErrUnavailable, resp.StatusCode, bytes.TrimSpace(b))
	}

	// Rows are streamed, so ClickHouse can fail after it has sent a 200. It
	// then writes the exception as text where the next row belongs.
	r := bufio.NewReaderSize(resp.Body, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if t := bytes.TrimSpace(line); len(t) > 0 {
			var row Row
			if t[0] != '[' || json.Unmarshal(t, &row) != nil {
				return fmt.Errorf("query ClickHouse: %w: failed mid-result: %s", ErrUnavailable, t[:min(len(t), maxErrorBody)])
			}
			if err := each(row); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("query ClickHouse: %w: %w", ErrUnavailable, err)
		}
	}
}

// Scan decodes a row into dests, which are *string, *int64, *bool or
// *time.Time. ClickHouse quotes a 64-bit integer or not by a server setting
// the client cannot change, so *int64 takes both. *time.Time takes
// nanoseconds since the epoch, as toUnixTimestamp64Nano returns them.
func (r Row) Scan(dests ...any) error {
	if len(r) != len(dests) {
		return fmt.Errorf("scan ClickHouse row: %d columns, %d destinations", len(r), len(dests))
	}
	for i, d := range dests {
		var err error
		switch d := d.(type) {
		case *string:
			err = json.Unmarshal(r[i], d)
		case *bool:
			// A comparison is a UInt8 in ClickHouse; only a Bool column is a JSON boolean.
			*d, err = strconv.ParseBool(string(r[i]))
		case *int64:
			*d, err = parseInt(r[i])
		case *time.Time:
			var ns int64
			if ns, err = parseInt(r[i]); err == nil {
				*d = time.Unix(0, ns).UTC()
			}
		default:
			err = fmt.Errorf("unsupported destination %T", d)
		}
		if err != nil {
			return fmt.Errorf("scan ClickHouse column %d: %w", i, err)
		}
	}
	return nil
}

func parseInt(raw json.RawMessage) (int64, error) {
	return strconv.ParseInt(strings.Trim(string(raw), `"`), 10, 64)
}

// escaper writes a string the way ClickHouse reads a bound parameter, which is
// TSV-escaped text.
var escaper = strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`)

// quoter escapes a string inside the quotes of an array literal.
var quoter = strings.NewReplacer(`\`, `\\`, `'`, `\'`, "\t", `\t`, "\n", `\n`, "\r", `\r`)

func bind(v any) (string, error) {
	switch v := v.(type) {
	case string:
		return escaper.Replace(v), nil
	case int:
		return strconv.Itoa(v), nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	case bool:
		return strconv.FormatBool(v), nil
	case time.Time:
		return strconv.FormatInt(v.UnixNano(), 10), nil
	case []string:
		quoted := make([]string, len(v))
		for i, s := range v {
			quoted[i] = "'" + quoter.Replace(s) + "'"
		}
		return "[" + strings.Join(quoted, ",") + "]", nil
	default:
		return "", fmt.Errorf("unsupported parameter type %T", v)
	}
}
