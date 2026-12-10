package truenas

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/norvexlabs/terraform-provider-stowage/internal/truenas/truenastest"
)

func init() { poll = time.Millisecond }

func dial(t *testing.T, s *truenastest.Server, key string) (*Client, error) {
	c, err := Dial(context.Background(), s.URL, key, &tls.Config{InsecureSkipVerify: true}) //nolint:gosec // the fake's own certificate
	if err == nil {
		t.Cleanup(func() { c.Close() })
	}
	return c, err
}

func TestDialLogsIn(t *testing.T) {
	t.Parallel()
	s := truenastest.New(t)
	if _, err := dial(t, s, truenastest.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseURL(s.URL + "/"); err != nil { // a trailing / is the root too
		t.Fatal(err)
	}
	if _, err := dial(t, s, "wrong"); err == nil || !strings.Contains(err.Error(), "refused the API key") {
		t.Fatalf("a wrong key: %v", err)
	}
	// Its own certificate, unchecked only when asked.
	if _, err := Dial(context.Background(), s.URL, truenastest.Key, &tls.Config{}); err == nil {
		t.Fatal("an unknown certificate was taken")
	}
	// HTTPS only: the key never travels in clear.
	for _, u := range []string{"http://" + strings.TrimPrefix(s.URL, "https://"), "ftp://h", "https://", "host:443",
		"https://:443", "https://nas/truenas", "https://u:pw@nas", "https://nas/?a=b", "https://nas/#x"} {
		if _, err := Dial(context.Background(), u, "k", &tls.Config{}); err == nil || !strings.Contains(err.Error(), URLVar) || strings.Contains(err.Error(), ":pw@") {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestFromEnv(t *testing.T) {
	t.Parallel()
	s := truenastest.New(t)
	for _, env := range []map[string]string{
		{URLVar: s.URL, KeyVar: truenastest.Key, InsecureVar: "true"},
		{EndpointVar: s.Endpoint(), KeyVar: truenastest.Key, InsecureVar: "true"},
		{EndpointVar: s.Endpoint(), URLVar: s.URL, KeyVar: truenastest.Key, InsecureVar: "true"}, // the same host
		s.Env(t), // the CA's file
	} {
		c, err := FromEnv(context.Background(), func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("%v: %v", env, err)
		}
		c.Close()
	}
	for k, want := range map[string]string{URLVar: URLVar, KeyVar: KeyVar} {
		e := map[string]string{URLVar: s.URL, KeyVar: truenastest.Key, InsecureVar: "true"}
		delete(e, k)
		if _, err := FromEnv(context.Background(), func(k string) string { return e[k] }); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("without %s: %v", k, err)
		}
	}
	// One host, its default port written or not, in either variable: taken.
	for ep, u := range map[string]string{"wss://nas.example.org/api/current": "https://NAS.example.org:443", "wss://nas.example.org:443/websocket": "https://nas.example.org/"} {
		e := map[string]string{EndpointVar: ep, URLVar: u}
		if b, err := BaseFromEnv(func(k string) string { return e[k] }); err != nil || b.Host != strings.TrimPrefix(strings.TrimSuffix(strings.TrimSuffix(ep, "/api/current"), "/websocket"), "wss://") {
			t.Errorf("%s and %s: %v %v", ep, u, b, err)
		}
	}
	for ep, u := range map[string]string{"wss://nas.example.org/api/current": "https://nas.example.org:8443", "wss://nas.example.org:8443/api/current": "https://nas.example.org"} {
		e := map[string]string{EndpointVar: ep, URLVar: u}
		if _, err := BaseFromEnv(func(k string) string { return e[k] }); err == nil || !strings.Contains(err.Error(), "set one, or both to the same host") {
			t.Errorf("%s and %s, another port: %v", ep, u, err)
		}
	}
	// Two hosts: neither is taken.
	e := map[string]string{EndpointVar: "wss://nas.example.org/api/current", URLVar: s.URL, KeyVar: truenastest.Key}
	if _, err := FromEnv(context.Background(), func(k string) string { return e[k] }); err == nil || !strings.Contains(err.Error(), "set one, or both to the same host") {
		t.Errorf("two hosts: %v", err)
	}
}

func TestParseEndpoint(t *testing.T) {
	t.Parallel()
	for ep, want := range map[string]string{
		"wss://nas.example.org/api/current":      "https://nas.example.org",
		"wss://nas.example.org:8443/api/current": "https://nas.example.org:8443",
		"wss://NAS.example.org/websocket":        "https://NAS.example.org",
	} {
		if u, err := ParseEndpoint(ep); err != nil || u.String() != want {
			t.Errorf("%s: %v %v", ep, u, err)
		}
	}
	// wss only (the key never travels in clear), the API's path alone.
	for _, ep := range []string{"ws://nas/api/current", "https://nas/api/current", "wss://nas", "wss://nas/", "wss://nas/api/v25.04",
		"wss://u:pw@nas/api/current", "wss:///api/current", "wss://nas/api/current?a=b", "wss://nas/api/current#x"} {
		if _, err := ParseEndpoint(ep); err == nil || !strings.Contains(err.Error(), EndpointVar) || strings.Contains(err.Error(), ":pw@") {
			t.Errorf("%s: %v", ep, err)
		}
	}
}

func TestTLSFromEnv(t *testing.T) {
	t.Parallel()
	s := truenastest.New(t)
	ca := s.CAFile(t)
	dir := t.TempDir()
	junk := filepath.Join(dir, "junk.pem")
	if err := os.WriteFile(junk, []byte("not a certificate"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, e := range []map[string]string{
		{CACertVar: ca, InsecureVar: "true"},
		{CACertVar: junk},
		{CACertVar: filepath.Join(dir, "gone.pem")},
	} {
		if _, err := TLSFromEnv(func(k string) string { return e[k] }); err == nil || !strings.Contains(err.Error(), CACertVar) {
			t.Errorf("%v: %v", e, err)
		}
	}
	if tc, err := TLSFromEnv(func(string) string { return "" }); err != nil || tc.InsecureSkipVerify || tc.RootCAs != nil {
		t.Errorf("nothing set: %+v %v", tc, err)
	}
	if tc, err := TLSFromEnv(func(k string) string { return map[string]string{CACertVar: ca}[k] }); err != nil || tc.InsecureSkipVerify || tc.RootCAs == nil {
		t.Errorf("the CA's file: %+v %v", tc, err)
	}
}

func TestInsecure(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]bool{"1": true, "true": true, "TRUE": true, "yes": true, "": false, "0": false, "false": false, "no": false} {
		if Insecure(v) != want {
			t.Errorf("Insecure(%q) = %v", v, !want)
		}
	}
}

func TestCallSkipsNotificationsAndReportsErrors(t *testing.T) {
	t.Parallel()
	s := truenastest.New(t)
	s.Do(func() { s.Notify = true })
	s.Handle("x.fail", func([]json.RawMessage) (any, *truenastest.Error) {
		return nil, &truenastest.Error{Code: -32001, Message: "Method call error", Data: map[string]any{"reason": "the pool is gone"}}
	})
	c, err := dial(t, s, truenastest.Key)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Call(context.Background(), "x.fail", nil)
	if err == nil || !strings.Contains(err.Error(), "the pool is gone") || !strings.Contains(err.Error(), "x.fail") {
		t.Fatalf("got %v", err)
	}
	s.Handle("x.ok", func([]json.RawMessage) (any, *truenastest.Error) { return "mine", nil })
	var got string
	if err := c.Call(context.Background(), "x.ok", &got); err != nil || got != "mine" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestJob(t *testing.T) {
	t.Parallel()
	s := truenastest.New(t)
	for method, state := range map[string]string{"ok.job": "SUCCESS", "bad.job": "FAILED", "run.job": "RUNNING"} {
		s.Handle(method, func([]json.RawMessage) (any, *truenastest.Error) { return s.Start(state), nil })
	}
	s.Handle("gone.job", func([]json.RawMessage) (any, *truenastest.Error) { return 999, nil })
	c, err := dial(t, s, truenastest.Key)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := c.Job(ctx, "ok.job"); err != nil {
		t.Fatal(err)
	}
	if err := c.Job(ctx, "bad.job"); err == nil || !strings.Contains(err.Error(), "FAILED: boom") {
		t.Fatalf("a failed job: %v", err)
	}
	if err := c.Job(ctx, "gone.job"); err == nil || !strings.Contains(err.Error(), "vanished") {
		t.Fatalf("a vanished job: %v", err)
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if err := c.Job(cctx, "run.job"); err == nil || !strings.Contains(err.Error(), "was cut off") || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a running job waited out a cancelled context: %v", err)
	}
}

func TestWaitCutOff(t *testing.T) {
	t.Parallel()
	s := truenastest.New(t)
	c, err := dial(t, s, truenastest.Key)
	if err != nil {
		t.Fatal(err)
	}
	// Cut at read n of the job, that read left unanswered (mute) or not (its answer racing the cut).
	for _, cut := range []struct {
		n    int
		mute bool
	}{{1, true}, {2, true}, {2, false}} {
		ctx, cancel := context.WithCancel(context.Background())
		var id int64
		s.Do(func() {
			id = s.Start("RUNNING")
			reads := 0
			s.Polled = func(int64) {
				if reads++; reads == cut.n {
					cancel()
					if cut.mute {
						s.Mute = "core.get_jobs"
					}
				}
			}
		})
		err := c.Wait(ctx, id, "vm.stop")
		if want := fmt.Sprintf("vm.stop: the wait for job %d was cut off: context canceled", id); err == nil || err.Error() != want || !errors.Is(err, context.Canceled) {
			t.Errorf("a wait cut off at read %d (unanswered %v): %v, want %s", cut.n, cut.mute, err, want)
		}
		cancel()
		// A read cut off takes its connection with it: a new one waits on.
		if c, err = dial(t, s, truenastest.Key); err != nil {
			t.Fatal(err)
		}
	}
	var id int64
	s.Do(func() {
		id = s.Start("RUNNING")
		s.Polled = func(int64) { s.Jobs[id] = "SUCCESS" }
	})
	if err := c.Wait(context.Background(), id, "vm.stop"); err != nil {
		t.Errorf("a job that ends: %v", err)
	}
}

// cutBy: a call's error once ctx is done is its ending, unless TrueNAS answered it.
func TestCutBy(t *testing.T) {
	t.Parallel()
	done, cancel := context.WithCancel(context.Background())
	cancel()
	eof := fmt.Errorf("TrueNAS core.get_jobs: failed to read: %w", io.EOF)
	if !cutBy(done, eof) || cutBy(context.Background(), eof) || cutBy(done, &Error{Method: "core.get_jobs", Message: "jobs unread"}) {
		t.Error("cutBy: want a read's error cut off once ctx is done, and neither one with ctx live nor TrueNAS's answer")
	}
	for _, answer := range []string{`{"N": "x"}`, `{`} {
		var v struct{ N int }
		if err := json.Unmarshal([]byte(answer), &v); err == nil || cutBy(done, fmt.Errorf("TrueNAS core.get_jobs: %w", err)) {
			t.Errorf("cutBy: the answer %s, which does not decode, is cut off", answer)
		}
	}
}

func TestStop(t *testing.T) {
	t.Parallel()
	s := truenastest.New(t)
	s.Do(func() {
		for id, st := range map[int64]string{1: "RUNNING", 2: "STOPPED", 4: "SUSPENDED", 5: "RUNNING", 6: "SUSPENDED", 7: "RUNNING", 8: "SUSPENDED", 9: "RUNNING", 10: "PAUSED"} {
			s.VMs[id] = st
		}
	})
	// As on TrueNAS (the fake's own methods), but VM 5, which vm.stop leaves RUNNING, VM 7, which
	// stops on its own as the call comes (its job failing), VM 9, whose job fails it still running,
	// VM 6, which vm.poweroff leaves SUSPENDED, and VM 8, deleted as vm.poweroff comes.
	s.Handle("vm.stop", func(p []json.RawMessage) (any, *truenastest.Error) {
		var id int64
		_ = json.Unmarshal(p[0], &id)
		switch {
		case s.VMs[id] != "RUNNING":
			return s.Start("FAILED"), nil
		case id == 7:
			s.VMs[id] = "STOPPED"
			return s.Start("FAILED"), nil
		case id == 9:
			return s.Start("FAILED"), nil
		case id != 5:
			s.VMs[id] = "STOPPED"
		}
		return s.Start("SUCCESS"), nil
	})
	s.Handle("vm.poweroff", func(p []json.RawMessage) (any, *truenastest.Error) {
		var id int64
		_ = json.Unmarshal(p[0], &id)
		if id == 8 {
			delete(s.VMs, id)
			return nil, &truenastest.Error{Code: 2, Message: "no such VM"}
		}
		if st := s.VMs[id]; st != "RUNNING" && st != "SUSPENDED" {
			return nil, &truenastest.Error{Code: 22, Message: "not active"}
		}
		if id != 6 {
			s.VMs[id] = "STOPPED"
		}
		return nil, nil
	})
	c, err := dial(t, s, truenastest.Key)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	// Running, stopped, gone, suspended: each succeeds, and again.
	for range 2 {
		for _, id := range []int64{1, 2, 3, 4} {
			if err := c.Stop(ctx, id); err != nil {
				t.Fatalf("VM %d: %v", id, err)
			}
		}
	}
	var stops []string
	for _, l := range s.Calls() {
		if strings.HasPrefix(l, "vm.stop") || strings.HasPrefix(l, "vm.poweroff") {
			stops = append(stops, l)
		}
	}
	if want := []string{`vm.stop 1 {"force_after_timeout":true}`, `vm.poweroff 4`}; !slices.Equal(stops, want) {
		t.Errorf("stops %q, want %q: the VMs not stopped, once, the running one forced after its timeout, the suspended one powered off", stops, want)
	}
	// Not stopped after the stop: refused, naming the state and the call.
	if err := c.Stop(ctx, 5); err == nil || !strings.Contains(err.Error(), "VM 5 is RUNNING after vm.stop, not STOPPED") || !strings.HasSuffix(err.Error(), "destroy again") {
		t.Errorf("a VM the stop left running: %v", err)
	}
	if err := c.Stop(ctx, 6); err == nil || !strings.Contains(err.Error(), "VM 6 is SUSPENDED after vm.poweroff, not STOPPED") {
		t.Errorf("a VM the poweroff left suspended: %v", err)
	}
	// A call failing as the VM stops or goes meanwhile: stopped all the same.
	for _, id := range []int64{7, 8} {
		if err := c.Stop(ctx, id); err != nil {
			t.Errorf("VM %d stopped or gone as the call failed: %v", id, err)
		}
	}
	// A call failing, the VM not stopped: refused, naming its state and the call's error.
	if err := c.Stop(ctx, 9); err == nil || !strings.Contains(err.Error(), "VM 9 is RUNNING after vm.stop failed (vm.stop: job") {
		t.Errorf("a failed stop: %v", err)
	}
	if err := c.Stop(ctx, 10); err == nil || !strings.Contains(err.Error(), "VM 10 is PAUSED after vm.poweroff failed (") || !strings.Contains(err.Error(), "not active") {
		t.Errorf("a failed poweroff: %v", err)
	}
}
