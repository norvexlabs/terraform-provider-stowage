// Package truenastest is a fake TrueNAS API for tests: the JSON-RPC 2.0 API over a WebSocket at
// /api/current, behind TLS, with the methods the truenas package calls. Every call is recorded; a
// test changes a method's answer with Handle, and the fake's state under Do.
package truenastest

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"
)

// Key is the API key the fake takes.
const Key = "k3y"

// Error is an error a method answers.
type Error struct {
	Code    int            `json:"code"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data,omitempty"`
}

// Handler answers a call of a method, the fake's lock held.
type Handler func(params []json.RawMessage) (any, *Error)

// Server is the fake. Its fields but the embedded server are read and written under Do.
type Server struct {
	*httptest.Server

	mu      sync.Mutex
	methods map[string]Handler
	calls   []string

	// VMs is each VM's state (RUNNING, STOPPED, SUSPENDED, …), as vm.query gives it; a VM not in
	// it is gone. vm.stop stops a RUNNING VM, its job failing for any other; vm.poweroff stops a
	// RUNNING or SUSPENDED one, refusing any other.
	VMs map[int64]string
	// Jobs is each job's state, as core.get_jobs gives it; a job's error is "boom".
	Jobs map[int64]string
	// Polled, when set, runs as a job's state is read.
	Polled func(id int64)
	// Mute is a method whose next call is run and never answered, its connection left open.
	Mute string
	// Notify sends a notification and an answer to no call before each answer.
	Notify bool

	next int64
}

// New starts the fake, closed when the test ends.
func New(t *testing.T) *Server {
	s := &Server{methods: map[string]Handler{}, VMs: map[int64]string{}, Jobs: map[int64]string{}}
	s.methods["auth.login_with_api_key"] = func(p []json.RawMessage) (any, *Error) {
		var k string
		_ = json.Unmarshal(p[0], &k)
		return k == Key, nil
	}
	s.methods["core.get_jobs"] = func(p []json.RawMessage) (any, *Error) {
		if len(p) != 2 || string(p[1]) != `{"select":["id","method","state","arguments","error"]}` {
			return nil, &Error{Code: 22, Message: "bad options"}
		}
		id, ok := byID(p[0])
		if !ok {
			return nil, &Error{Code: 22, Message: "bad filter"}
		}
		if s.Polled != nil {
			s.Polled(id)
		}
		st, ok := s.Jobs[id]
		if !ok {
			return []any{}, nil
		}
		return []map[string]any{{"id": id, "state": st, "error": "boom"}}, nil
	}
	s.methods["vm.query"] = func(p []json.RawMessage) (any, *Error) {
		id, ok := byID(p[0])
		if !ok {
			return nil, &Error{Code: 22, Message: "bad filter"}
		}
		st, ok := s.VMs[id]
		if !ok {
			return []any{}, nil
		}
		return []map[string]any{{"id": id, "status": map[string]any{"state": st}}}, nil
	}
	s.methods["vm.stop"] = func(p []json.RawMessage) (any, *Error) {
		var id int64
		_ = json.Unmarshal(p[0], &id)
		if s.VMs[id] != "RUNNING" {
			return s.Start("FAILED"), nil
		}
		s.VMs[id] = "STOPPED"
		return s.Start("SUCCESS"), nil
	}
	s.methods["vm.poweroff"] = func(p []json.RawMessage) (any, *Error) {
		var id int64
		_ = json.Unmarshal(p[0], &id)
		if st := s.VMs[id]; st != "RUNNING" && st != "SUSPENDED" {
			return nil, &Error{Code: 22, Message: "not active"}
		}
		s.VMs[id] = "STOPPED"
		return nil, nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/current", s.serve)
	s.Server = httptest.NewUnstartedServer(mux)
	s.Config.ErrorLog = log.New(io.Discard, "", 0) // a client refusing the fake's certificate, as tests expect
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

// byID reads a filter [["id", "=", <id>]].
func byID(raw json.RawMessage) (int64, bool) {
	var filter [][]any
	if json.Unmarshal(raw, &filter) != nil || len(filter) != 1 || len(filter[0]) != 3 || filter[0][0] != "id" || filter[0][1] != "=" {
		return 0, false
	}
	id, ok := filter[0][2].(float64)
	return int64(id), ok
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx := r.Context()
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		var req struct {
			ID     int64             `json:"id"`
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(data, &req); err != nil {
			return
		}
		s.mu.Lock()
		var ps []string
		for _, p := range req.Params {
			ps = append(ps, string(p))
		}
		s.calls = append(s.calls, strings.TrimSpace(req.Method+" "+strings.Join(ps, " ")))
		var res any
		var rerr *Error
		if h := s.methods[req.Method]; h == nil {
			rerr = &Error{Code: -32601, Message: "Method does not exist"}
		} else {
			res, rerr = h(req.Params)
		}
		notify, mute := s.Notify, s.Mute == req.Method
		if mute {
			s.Mute = ""
		}
		s.mu.Unlock()
		if mute {
			continue
		}
		if notify {
			_ = c.Write(ctx, websocket.MessageText, []byte(`{"jsonrpc":"2.0","method":"collection_update","params":{}}`))
			_ = c.Write(ctx, websocket.MessageText, []byte(`{"jsonrpc":"2.0","id":-1,"result":"stale"}`))
		}
		out := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if rerr != nil {
			out["error"] = rerr
		} else {
			out["result"] = res
		}
		b, _ := json.Marshal(out)
		if err := c.Write(ctx, websocket.MessageText, b); err != nil {
			return
		}
	}
}

// Do runs f with the fake's lock held: the way to read or change its fields.
func (s *Server) Do(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

// Handle makes h answer method.
func (s *Server) Handle(method string, h Handler) {
	s.Do(func() { s.methods[method] = h })
}

// Start makes a job in state and gives its id; called under Do, or from a Handler.
func (s *Server) Start(state string) int64 {
	s.next++
	s.Jobs[s.next] = state
	return s.next
}

// Calls are the calls made, each its method and its parameters as JSON, space-separated.
func (s *Server) Calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

// Endpoint is the fake's WebSocket URL, as TRUENAS_ENDPOINT gives it.
func (s *Server) Endpoint() string {
	return "wss://" + strings.TrimPrefix(s.URL, "https://") + "/api/current"
}

// CAFile writes the fake's certificate to a PEM file in a test directory, as TRUENAS_CA_CERT
// names it, and gives its path.
func (s *Server) CAFile(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Env is the environment that reaches the fake, checking its certificate: TRUENAS_URL,
// TRUENAS_API_KEY and TRUENAS_CA_CERT.
func (s *Server) Env(t *testing.T) map[string]string {
	return map[string]string{"TRUENAS_URL": s.URL, "TRUENAS_API_KEY": Key, "TRUENAS_CA_CERT": s.CAFile(t)}
}
