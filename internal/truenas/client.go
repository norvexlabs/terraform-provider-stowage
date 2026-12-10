// Package truenas is what OpenTofu's TrueNAS provider (truenas/truenas) cannot do about a VM: stop
// it before its devices are deleted, as TrueNAS refuses to delete a running VM's device and that
// provider's truenas_vm_power leaves the VM running when it is destroyed. It speaks TrueNAS's
// JSON-RPC 2.0 API over a WebSocket (/api/current), reading the environment that provider reads.
package truenas

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// The environment the client reads: the API's address — TRUENAS_ENDPOINT, the WebSocket URL the
// truenas/truenas provider reads, or TRUENAS_URL, the host's HTTPS root — its key, and how the
// host's certificate (a TrueNAS host's own, often self-signed) is checked: against the CA in the
// PEM file TRUENAS_CA_CERT, or not at all (TRUENAS_INSECURE_SKIP_VERIFY).
const (
	EndpointVar = "TRUENAS_ENDPOINT"
	URLVar      = "TRUENAS_URL"
	KeyVar      = "TRUENAS_API_KEY"
	InsecureVar = "TRUENAS_INSECURE_SKIP_VERIFY"
	CACertVar   = "TRUENAS_CA_CERT"
)

// poll is how often a job's state is read.
var poll = time.Second

// Client is a logged-in connection to a TrueNAS host's API.
type Client struct {
	conn *websocket.Conn
	base *url.URL
	key  string
	http *http.Client
	id   int64
}

// Insecure reports whether v, TRUENAS_INSECURE_SKIP_VERIFY's value, turns the certificate check
// off: 1, true or yes, as the provider reads it.
func Insecure(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// FromEnv dials the host getenv names (EndpointVar or URLVar, KeyVar, InsecureVar or CACertVar).
func FromEnv(ctx context.Context, getenv func(string) string) (*Client, error) {
	base, err := BaseFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	if getenv(KeyVar) == "" {
		return nil, fmt.Errorf("%s is not set", KeyVar)
	}
	tc, err := TLSFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	return Dial(ctx, base.String(), getenv(KeyVar), tc)
}

// BaseFromEnv is the API's HTTPS root from EndpointVar or URLVar: either, or both naming the same
// host and port.
func BaseFromEnv(getenv func(string) string) (*url.URL, error) {
	ep, root := getenv(EndpointVar), getenv(URLVar)
	var fromEP, fromURL *url.URL
	var err error
	if ep != "" {
		if fromEP, err = ParseEndpoint(ep); err != nil {
			return nil, err
		}
	}
	if root != "" {
		if fromURL, err = ParseURL(root); err != nil {
			return nil, err
		}
	}
	switch {
	case fromEP == nil && fromURL == nil:
		return nil, fmt.Errorf("%s (wss://<host>[:<port>]/api/current) or %s (https://<host>[:<port>]) is not set", EndpointVar, URLVar)
	case fromEP == nil:
		return fromURL, nil
	case fromURL != nil && hostPort(fromEP) != hostPort(fromURL):
		return nil, fmt.Errorf("%s names %s and %s %s: set one, or both to the same host", EndpointVar, fromEP.Host, URLVar, fromURL.Host)
	}
	return fromEP, nil
}

// hostPort is u's host, lower-cased, and its port, the scheme's default when none is given (443
// for https and wss, 80 for http and ws): the same host however each variable writes it.
func hostPort(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "wss": "443", "http": "80", "ws": "80"}[u.Scheme]
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// ParseEndpoint reads EndpointVar's WebSocket URL — wss://<host>[:<port>]/api/current, or the
// legacy /websocket path, rewritten to /api/current as the truenas/truenas provider does — as the
// API's HTTPS root (the client dials /api/current). wss only: the API key travels in every login,
// and TrueNAS revokes a key used over plain HTTP.
func ParseEndpoint(ep string) (*url.URL, error) {
	u, err := url.Parse(ep)
	if err != nil || u.Scheme != "wss" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "/api/current" && u.Path != "/websocket") {
		return nil, fmt.Errorf("%s %q: wss://<host>[:<port>]/api/current, nothing more", EndpointVar, redact(ep))
	}
	return &url.URL{Scheme: "https", Host: u.Host}, nil
}

// TLSFromEnv is how the host's certificate is checked: against the system's CAs, the CA in
// CACertVar's PEM file alone, or not at all (InsecureVar); both set is refused.
func TLSFromEnv(getenv func(string) string) (*tls.Config, error) {
	insecure, ca := Insecure(getenv(InsecureVar)), getenv(CACertVar)
	switch {
	case insecure && ca != "":
		return nil, fmt.Errorf("%s and %s: set one (the CA checks the host's certificate, the other checks none)", CACertVar, InsecureVar)
	case insecure:
		return &tls.Config{InsecureSkipVerify: true}, nil //nolint:gosec // the operator's choice, as the provider's
	case ca == "":
		return &tls.Config{}, nil
	}
	pem, err := os.ReadFile(ca)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", CACertVar, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s %s: no PEM certificate in it", CACertVar, ca)
	}
	return &tls.Config{RootCAs: pool}, nil
}

// ParseURL checks the API's address, base: HTTPS only, as the API key travels in every login (and
// TrueNAS revokes a key used over plain HTTP).
func ParseURL(base string) (*url.URL, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%s %q: https://<host>[:<port>], nothing more", URLVar, redact(base))
	}
	return u, nil
}

// redact is a URL without the password it may carry.
func redact(s string) string {
	if u, err := url.Parse(s); err == nil && u.User != nil {
		return u.Redacted()
	}
	return s
}

// Dial connects to the API at base (https://host[:port]), checking its certificate as tc says, and
// logs in with the API key.
func Dial(ctx context.Context, base, key string, tc *tls.Config) (*Client, error) {
	u, err := ParseURL(base)
	if err != nil {
		return nil, err
	}
	hc := &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		TLSClientConfig: tc,
	}}
	c := &Client{base: u, key: key, http: hc}
	if err := c.connect(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// connect opens the API's WebSocket and logs in, replacing the connection there was.
func (c *Client) connect(ctx context.Context) error {
	if c.conn != nil {
		c.conn.CloseNow() // a connection left idle may be half dead: no close handshake
		c.conn = nil
	}
	ws := *c.base
	ws.Scheme, ws.Path = "wss", "/api/current"
	conn, _, err := websocket.Dial(ctx, ws.String(), &websocket.DialOptions{HTTPClient: c.http})
	if err != nil {
		return fmt.Errorf("TrueNAS API at %s: %w", c.base.Host, err)
	}
	conn.SetReadLimit(64 << 20)
	c.conn = conn
	var ok bool
	if err := c.Call(ctx, "auth.login_with_api_key", &ok, c.key); err != nil {
		c.Close()
		return err
	}
	if !ok {
		c.Close()
		return errors.New("TrueNAS refused the API key")
	}
	return nil
}

// Close ends the connection (the client's one: its WebSocket takes the HTTP connection it opens).
func (c *Client) Close() error {
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close(websocket.StatusNormalClosure, "")
	c.conn = nil
	return err
}

// Error is an error the API answered.
type Error struct {
	Method  string
	Code    int
	Message string
	Reason  string
	Errname string // the errno's name a call error carries (ENOENT, …)
}

func (e *Error) Error() string {
	if e.Reason != "" && e.Reason != e.Message {
		return fmt.Sprintf("TrueNAS %s: %s (%s)", e.Method, e.Message, strings.TrimSpace(e.Reason))
	}
	return fmt.Sprintf("TrueNAS %s: %s", e.Method, e.Message)
}

// Call calls method with params and decodes its result into out (nil discards it). Messages that
// answer no call of this client (the API's notifications) are skipped.
func (c *Client) Call(ctx context.Context, method string, out any, params ...any) error {
	c.id++
	id := c.id
	if params == nil {
		params = []any{}
	}
	req, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return err
	}
	if err := c.conn.Write(ctx, websocket.MessageText, req); err != nil {
		return fmt.Errorf("TrueNAS %s: %w", method, err)
	}
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			return fmt.Errorf("TrueNAS %s: %w", method, err)
		}
		var resp struct {
			ID     *int64          `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
				Data    struct {
					Reason  string `json:"reason"`
					Errname string `json:"errname"`
				} `json:"data"`
			} `json:"error"`
		}
		if err := json.Unmarshal(data, &resp); err != nil {
			return fmt.Errorf("TrueNAS %s: %w", method, err)
		}
		if resp.ID == nil || *resp.ID != id {
			continue
		}
		if resp.Error != nil {
			return &Error{Method: method, Code: resp.Error.Code, Message: resp.Error.Message, Reason: resp.Error.Data.Reason, Errname: resp.Error.Data.Errname}
		}
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("TrueNAS %s: %w", method, err)
		}
		return nil
	}
}

// Job calls a method that runs as a job, and waits for the job to end.
func (c *Client) Job(ctx context.Context, method string, params ...any) error {
	var id int64
	if err := c.Call(ctx, method, &id, params...); err != nil {
		return err
	}
	return c.Wait(ctx, id, method)
}

// Wait waits for job id to succeed; a job that fails, is aborted or vanishes, or a wait ctx cuts
// off, is an error naming what and the job.
func (c *Client) Wait(ctx context.Context, id int64, what string) error {
	j, done, err := c.follow(ctx, id, nil, time.Time{}, ended)
	switch {
	case err != nil && (ctx.Err() == nil || !errors.Is(err, ctx.Err())):
		return err
	case err != nil || !done && j != nil:
		return fmt.Errorf("%s: the wait for job %d was cut off: %w", what, id, ctx.Err())
	case j == nil:
		return fmt.Errorf("%s: job %d vanished", what, id)
	case j.State == "SUCCESS":
		return nil
	}
	return jobErr(what, id, j)
}

// jobErr is the error of job id, what, ended in j's state, in TrueNAS's words.
func jobErr(what string, id int64, j *jobRow) error {
	return fmt.Errorf("%s: job %d %s: %s", what, id, j.State, strings.TrimSpace(j.Error))
}

// jobRow is a job as core.get_jobs gives it: the fields jobFields selects.
type jobRow struct {
	ID        int64             `json:"id"`
	Method    string            `json:"method"`
	State     string            `json:"state"`
	Arguments []json.RawMessage `json:"arguments"`
	Error     string            `json:"error"`
}

// jobFields is what every read of TrueNAS's jobs selects: jobRow's fields.
var jobFields = []string{"id", "method", "state", "arguments", "error"}

// jobs reads the jobs filter matches (core.get_jobs), in any state unless filter says.
func (c *Client) jobs(ctx context.Context, filter [][]any) ([]jobRow, error) {
	var out []jobRow
	if err := c.Call(ctx, "core.get_jobs", &out, filter, map[string]any{"select": jobFields}); err != nil {
		return nil, err
	}
	return out, nil
}

// job reads job id: nil when TrueNAS has no such job.
func (c *Client) job(ctx context.Context, id int64) (*jobRow, error) {
	js, err := c.jobs(ctx, [][]any{{"id", "=", id}})
	if err != nil || len(js) == 0 {
		return nil, err
	}
	return &js[0], nil
}

// ended says whether a job in state has ended: SUCCESS, FAILED or ABORTED.
func ended(state string) bool { return state == "SUCCESS" || state == "FAILED" || state == "ABORTED" }

// cutBy says whether err, a call's, is ctx's ending: ctx is done and TrueNAS gave no answer, nor
// one that does not decode (an *Error, a JSON error). A cancelled read may name the connection it
// closed rather than the cancellation, so any other error once ctx is done is taken as it.
func cutBy(ctx context.Context, err error) bool {
	var answered *Error
	var syntax *json.SyntaxError
	var typ *json.UnmarshalTypeError
	return ctx.Err() != nil && !errors.As(err, &answered) && !errors.As(err, &syntax) && !errors.As(err, &typ)
}

// follow reads job id every poll until done(its state), giving the row then read and true; until
// the job is gone, giving nil; or until ctx is done or end (unless zero) passes, giving the last
// row read and false. A read that fails is err, but one cut off (cutBy) is ctx's ending, as
// between reads: the last row read and false, or, with none read yet, nil, false and ctx.Err(),
// so a cut-off reads the same wherever it lands. j, unless nil, is the job's row the caller just
// read: taken as the first read.
func (c *Client) follow(ctx context.Context, id int64, j *jobRow, end time.Time, done func(string) bool) (*jobRow, bool, error) {
	last := j
	for {
		if j == nil {
			var err error
			if j, err = c.job(ctx, id); err != nil {
				switch {
				case !cutBy(ctx, err):
					return nil, false, err
				case last == nil:
					return nil, false, ctx.Err()
				}
				return last, false, nil
			}
			if j == nil {
				return nil, false, nil
			}
			last = j
		}
		if done(j.State) {
			return j, true, nil
		}
		if !end.IsZero() && time.Now().After(end) {
			return j, false, nil
		}
		select {
		case <-ctx.Done():
			return j, false, nil
		case <-time.After(poll):
		}
		j = nil
	}
}

// state is the VM's state (RUNNING, STOPPED, …), or "" when there is no such VM.
func (c *Client) state(ctx context.Context, id int64) (string, error) {
	var vms []struct {
		Status struct {
			State string `json:"state"`
		} `json:"status"`
	}
	if err := c.Call(ctx, "vm.query", &vms, [][]any{{"id", "=", id}}); err != nil {
		return "", err
	}
	if len(vms) == 0 {
		return "", nil
	}
	return vms[0].Status.State, nil
}

// Stop powers the VM off in any state but STOPPED, as TrueNAS refuses to delete a running VM's
// device: a RUNNING VM by vm.stop (a clean shutdown, forced after the VM's timeout), any other
// (SUSPENDED, …) by vm.poweroff, as vm.stop shuts down only a RUNNING VM. It then checks the VM is
// STOPPED or gone, failing naming the state it is in otherwise, whether the call failed or not (a VM
// that stopped or went meanwhile fails the call, and is no failure). A VM stopped or gone is left
// as it is.
func (c *Client) Stop(ctx context.Context, id int64) error {
	s, err := c.state(ctx, id)
	if err != nil || s == "" || s == "STOPPED" {
		return err
	}
	method := "vm.poweroff"
	if s == "RUNNING" {
		method = "vm.stop"
		err = c.Job(ctx, method, id, map[string]any{"force_after_timeout": true})
	} else {
		err = c.Call(ctx, method, nil, id)
	}
	switch s, serr := c.state(ctx, id); {
	case serr != nil && err != nil:
		return err
	case serr != nil:
		return serr
	case s == "" || s == "STOPPED":
		return nil // stopped or gone, by this call or meanwhile (a VM that stops itself fails the call)
	case err != nil:
		return &NotStoppedError{fmt.Errorf("VM %d is %s after %s failed (%w): its devices cannot be deleted yet; stop it on TrueNAS, then run the apply or destroy again", id, s, method, err)}
	}
	return &NotStoppedError{fmt.Errorf("VM %d is %s after %s, not STOPPED: its devices cannot be deleted yet; stop it on TrueNAS, then run the apply or destroy again", id, s, method)}
}

// NotStoppedError is Stop's error for a VM TrueNAS answered about that is still not STOPPED after
// the call: its message names the state, the call and the way out.
type NotStoppedError struct{ err error }

func (e *NotStoppedError) Error() string { return e.err.Error() }
func (e *NotStoppedError) Unwrap() error { return e.err }
