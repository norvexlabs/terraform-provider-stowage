package provider

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/norvexlabs/terraform-provider-stowage/internal/installer"
	"github.com/norvexlabs/terraform-provider-stowage/internal/target"
)

// The VM's keys: its seed's one-time P-384 key, its own P-384 key (the pinned one) and ed25519 key
// (an older pin's), and another P-384 key no VM of the tests serves.
const (
	seedKey   = "AAAAE2VjZHNhLXNoYTItbmlzdHAzODQAAAAIbmlzdHAzODQAAABhBG3xaXwOpQ+o1kDQuuKes09XJM8grtMyxpq4u9WYzLHhQLBbieIyEfXi9ViTbqcSie7VEXdlpr6TJYGHj2MtZPqMHJLUmXeD7cCcuFLJXKrXc+AjS5QG/fM7zDeXqyHHpw=="
	seedLine  = "vm-seed-host-key ecdsa-sha2-nistp384 " + seedKey
	ownKey    = "AAAAE2VjZHNhLXNoYTItbmlzdHAzODQAAAAIbmlzdHAzODQAAABhBD3HbV4dcMLgpr1OZI/EyeBQu807zMpoQ0NSjig9pLNDo3N+f/2NGWtA8eOPW33netOyMPIliIUk+hPzQfKKiUx+3JXvrQZdAFGW/ZUmOpXuPCUXH0NHca+YH6NdTlWqxg=="
	ownLine   = "192.0.2.7 ecdsa-sha2-nistp384 " + ownKey
	edOwnKey  = "AAAAC3NzaC1lZDI1NTE5AAAAIA6m3nbmS3rbQ6jH1gm8K07n6l9Tqv9c0vY2pY6J6oTd"
	edOwnLine = "192.0.2.7 ssh-ed25519 " + edOwnKey
	otherKey  = "AAAAE2VjZHNhLXNoYTItbmlzdHAzODQAAAAIbmlzdHAzODQAAABhBMcKHYTpdI+SGOB1pI97+ZQmUZR71P/RxNtAY/A9yi8QsKbHeox3JgGo/yM44tgzL2mjESNlZqqiYDcniGJf0Ob6rxQg+rH/qhkoMxDTncJsCgxKLDs92hLKYNUpvV5gTA=="
)

// hostKeysJSON is host-key --json's object of format 2: keys (`TYPE <base64>`), each under the
// host name notes, retired or not, extra the fields after.
func hostKeysJSON(retired bool, extra string, keys ...string) string {
	var entries []string
	for _, k := range keys {
		t, _, _ := strings.Cut(k, " ")
		entries = append(entries, fmt.Sprintf(`{"type":%q,"public_key":%q,"known_hosts_line":%q,"fingerprint":"SHA256:x"}`, t, k, "notes "+k))
	}
	return fmt.Sprintf(`{"format":2,"host_keys":[%s],"retired":%t%s}`, strings.Join(entries, ","), retired, extra)
}

// ownKeysJSON is the VM's own keys, retired.
var ownKeysJSON = hostKeysJSON(true, "", "ecdsa-sha2-nistp384 "+ownKey, "ssh-ed25519 "+edOwnKey)

// vmFake answers a VM's commands: each op with its queued replies, then its set one. It serves
// one host key of a type, as sshd does: the one-time key until the key is retired (the retire op,
// or a status of another boot than the first: the boot after the install retires it), then the
// VM's own P-384 key, its ed25519 key beside it. A connection that does not accept the key served fails as ssh does, exit 255.
type vmFake struct {
	mu      sync.Mutex
	calls   []call
	conns   []Connection
	replies map[string]reply
	queue   map[string][]reply
	retired bool
	// callConns[i] is the connection calls[i] was made over.
	callConns []Connection
	// retireNoop: the retire op exits 0 but sshd goes on serving the one-time key (its reload not
	// taken).
	retireNoop bool
	// unjudged, when set, is the status the VM answers until the journal served a boot.judged
	// entry: a boot whose unit has not taken the install to the OS's release yet.
	unjudged *reply
	judged   bool
	// keyErr is what CheckKey says of the connection's private key.
	keyErr error
	// connErr, when set, refuses a connection it returns an error for.
	connErr func(Connection) error
}

var bootIDField = regexp.MustCompile(`"boot_id":"([^"]*)"`)

// fellBack is the journal of an upgrade to 1.2.0 whose trial boot the gate found unhealthy
// (reason) and sent back to the passive system, boot, judged healthy there on 1.1.0.
func fellBack(reason, boot string) reply {
	return reply{stdout: judgedJSON(10, "boot-trial", "1.2.0", "went_back", reason, true, "") + judgedJSON(11, boot, "1.1.0", "healthy", "", false, "")}
}

// judgedJSON is a boot.judged entry of the journal.
func judgedJSON(seq int, boot, version, verdict, reason string, onTrial bool, kept string) string {
	return fmt.Sprintf(`{"seq":%d,"at":"t","kind":"boot.judged","boot_id":%q,"release":{"version":%q,"revision":1},"on_trial":%t,"verdict":%q,"reason":%q,"kept":%q}`+"\n", seq, boot, version, onTrial, verdict, reason, kept)
}

// hang, a reply's stderr, makes the run block until its context ends, as a run the deadline cuts.
const hang = "<hang>"

// vmConn is the fake's runner for one connection.
type vmConn struct {
	f *vmFake
	c Connection
}

func (r vmConn) CheckKey(context.Context) error {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	return r.f.keyErr
}

func vmOp(argv []string) string {
	switch {
	case len(argv) > 9 && argv[0] == "sh" && argv[2] == installer.RunScript && argv[9] == "vm":
		return "vm-seed"
	case len(argv) > 9 && argv[0] == "sh" && argv[2] == installer.RunScript && argv[9] == "upgrade" && contains(argv, "--dry-run"):
		return "dry-upgrade" // given inputs on standard input
	case len(argv) > 9 && argv[0] == "sh" && argv[2] == installer.RunScript && argv[9] == "upgrade":
		return "upgrade"
	case len(argv) > 9 && argv[0] == "sh" && argv[2] == installer.RunScript && (argv[9] == "backup" || argv[9] == "restore"):
		return argv[9] // given its files on standard input
	case len(argv) > 2 && argv[0] == "sh" && argv[2] == installer.RunScript:
		return "install"
	case len(argv) > 9 && argv[0] == "sh" && argv[2] == installer.PositionalScript:
		return argv[9]
	case len(argv) > 2 && argv[0] == "sh" && argv[2] == installer.CtlScript:
		return "probe"
	case len(argv) == 3 && argv[1] == "describe":
		return "describe"
	case len(argv) == 3 && argv[1] == "status", len(argv) == 4 && argv[1] == "status" && argv[3] == "--values":
		return "status"
	case len(argv) == 5 && argv[1] == "events":
		return "events"
	case len(argv) == 5 && argv[1] == "updates":
		return "updates"
	case len(argv) > 4 && argv[0] == "sudo" && argv[2] == "systemctl":
		return "boot"
	case len(argv) == 5 && argv[0] == "sudo" && argv[3] == "host-key" && argv[4] == "--json":
		return "retire"
	case len(argv) == 5 && argv[0] == "sudo" && argv[3] == "network" && argv[4] == "--json":
		return "network-read"
	case len(argv) > 4 && argv[0] == "sudo" && argv[3] == "kit":
		return "kit-" + argv[4]
	case len(argv) > 4 && argv[0] == "sudo" && argv[3] == "ssh-allow" && argv[4] != "--json":
		return "ssh-allow-" + argv[4]
	case len(argv) > 4 && argv[0] == "sudo" && argv[3] == "vm" && argv[4] == "seed":
		return "vm-seed" // the destroy's disk-set check, no file on standard input
	case len(argv) > 3 && argv[0] == "sudo" && contains(argv, "--dry-run"):
		return "dry-" + argv[3]
	case len(argv) > 3 && argv[0] == "sudo":
		return argv[3]
	case len(argv) == 2 && argv[0] == "cat":
		return "hostkey"
	}
	return "?"
}

func vmStatusJSON(version, boot string, extra string) string {
	return fmt.Sprintf(`{"format":1,"name":"notes","os":{"version":%q,"revision":1},"installed":{"version":%q,"revision":1},"previous":null,"channel":"stable","inputs":["ADMIN_EMAIL"],"events":0,"boot":"active","boot_id":%q%s}`, version, version, boot, extra)
}

const vmDescribe = `{"format":1,"name":"notes","short_name":"notes","release":{"version":"1.1.0","revision":1},"channel":"","shapes":["docker","kairos"],"inputs":[{"key":"ADMIN_EMAIL"},{"key":"API_KEY","secret":true}],"first_install_only":["address","registry","registry_ca","channel"],"routes":[]}`

// describeOf is vmDescribe of another release, with more inputs.
func describeOf(version string, extraInputs string) string {
	d := strings.Replace(vmDescribe, `"version":"1.1.0"`, fmt.Sprintf(`"version":%q`, version), 1)
	if extraInputs != "" {
		d = strings.Replace(d, `{"key":"ADMIN_EMAIL"}`, `{"key":"ADMIN_EMAIL"},`+extraInputs, 1)
	}
	return d
}

func newVMFake() *vmFake {
	return &vmFake{queue: map[string][]reply{}, replies: map[string]reply{
		"describe": {stdout: vmDescribe},
		"boot":     {},
		"status":   {stdout: vmStatusJSON("1.1.0", "boot-1", "")},
		"install":  {stdout: `{"format":1,"result":"done","release":{"version":"1.1.0","revision":1}}`},
		"upgrade":  {stdout: `{"format":1,"result":"done","release":{"version":"1.1.0","revision":1}}`},
		"rollback": {stdout: `{"format":1,"result":"done","release":{"version":"1.2.0","revision":1}}`},
		"hostkey":  {stdout: "ecdsa-sha2-nistp384 " + ownKey + " root@notes\n"},
		"retire":   {stdout: ownKeysJSON},
		"probe":    {}, // the installer is found
		"updates":  {stdout: `{"channel":"stable","takes_inputs":true}`},
	}}
}

func (f *vmFake) then(op string, rs ...reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue[op] = append(f.queue[op], rs...)
}

func (f *vmFake) set(op string, r reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies[op] = r
}

func (f *vmFake) factory(c Connection) (target.Runner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conns = append(f.conns, c)
	if f.connErr != nil {
		if err := f.connErr(c); err != nil {
			return nil, err
		}
	}
	return vmConn{f: f, c: c}, nil
}

// accepts says whether c accepts the key whose base64 is key.
func (c Connection) accepts(key string) bool {
	for _, l := range append([]string{c.KnownHostsLine}, c.AlsoKnownHostsLines...) {
		if strings.HasSuffix(l, " "+key) {
			return true
		}
	}
	return false
}

func (r vmConn) Run(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, int, error) {
	f := r.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{argv: append([]string(nil), argv...), stdin: append([]byte(nil), stdin...)})
	f.callConns = append(f.callConns, r.c)
	if err := ctx.Err(); err != nil {
		return nil, nil, -1, err
	}
	served := seedKey
	if f.retired {
		served = ownKey
	}
	if !r.c.accepts(served) && !(f.retired && r.c.accepts(edOwnKey)) {
		return nil, []byte("Host key verification failed."), 255, nil
	}
	op := vmOp(argv)
	rep, ok := f.replies[op]
	if q := f.queue[op]; len(q) > 0 {
		rep, ok, f.queue[op] = q[0], true, q[1:]
	}
	if op == "status" && f.unjudged != nil && !f.judged && len(f.calls) > 1 {
		rep, ok = *f.unjudged, true
	}
	if !ok && op == "events" {
		// The gate's healthy verdict on the boot the VM settles in: the one its steady status
		// (the reply set, after any queued) answers from.
		boot := ""
		if m := bootIDField.FindStringSubmatch(f.replies["status"].stdout); m != nil {
			boot = m[1]
		}
		rep, ok = reply{stdout: judgedJSON(100, boot, "x", "healthy", "", false, "")}, true
	}
	if !ok {
		return nil, []byte("unexpected call"), 99, nil
	}
	if op == "events" && strings.Contains(rep.stdout, `"boot.judged"`) {
		f.judged = true
	}
	if rep.stderr == hang {
		f.mu.Unlock()
		<-ctx.Done()
		f.mu.Lock()
		return nil, nil, -1, fmt.Errorf("%s: %w", argv[0], ctx.Err())
	}
	switch {
	case op == "retire" && rep.exit == 0 && !f.retireNoop:
		f.retired = true
	case op == "status" && strings.Contains(rep.stdout, `"boot_id":"boot-`) && !strings.Contains(rep.stdout, `"boot_id":"boot-1"`):
		f.retired = true // a later boot than the install's
	}
	return []byte(rep.stdout), []byte(rep.stderr), rep.exit, nil
}

func (f *vmFake) ops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		out = append(out, vmOp(c.argv))
	}
	return out
}

func (f *vmFake) callsOf(op string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if vmOp(c.argv) == op {
			out = append(out, c)
		}
	}
	return out
}

func (f *vmFake) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls, f.conns, f.callConns = nil, nil, nil
}

func (f *vmFake) lastConn() Connection {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conns[len(f.conns)-1]
}

// newVMHarness is a harness whose targets are answered by a vmFake.
func newVMHarness(t *testing.T) (*harness, *vmFake) {
	t.Helper()
	return newVMHarnessPoll(t, time.Millisecond)
}

// newVMHarnessPoll is newVMHarness polling every poll.
func newVMHarnessPoll(t *testing.T, poll time.Duration) (*harness, *vmFake) {
	t.Helper()
	f := newVMFake()
	srv, err := providerserver.NewProtocol6WithError(newWithPoll("test", f.factory, poll)())()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s, err := srv.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil || len(s.Diagnostics) > 0 {
		t.Fatalf("schema: %v %v", err, s.Diagnostics)
	}
	h := &harness{t: t, srv: srv, typ: modelType(), outers: outersOf(t, s)}
	h.ptyp = s.Provider.ValueType().(tftypes.Object)
	cfg := h.dv(h.ptyp, fill(h.ptyp, nil))
	if resp, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: &cfg}); err != nil || len(resp.Diagnostics) > 0 {
		t.Fatalf("configure: %v %s", err, diagText(resp.Diagnostics))
	}
	return h, f
}

func (h *harness) vmBlock(version string, extra map[string]tftypes.Value) tftypes.Value {
	vals := map[string]tftypes.Value{"host": str("192.0.2.7"), "user": str("ops"), "known_hosts_line": str(seedLine), "version": str(version), "short_name": str("notes")}
	for k, v := range extra {
		vals[k] = v
	}
	return h.block("vm", vals)
}

func (h *harness) vmConfig(version string, extra map[string]tftypes.Value) tftypes.Value {
	vals := map[string]tftypes.Value{"vm": h.vmBlock(version, nil), "inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b"})}
	for k, v := range extra {
		vals[k] = v
	}
	return fill(h.typ, vals)
}

func vmAttr(t *testing.T, h *harness, state *tfprotov6.DynamicValue, name string) string {
	t.Helper()
	var vm map[string]tftypes.Value
	if err := h.attrs(state)["vm"].As(&vm); err != nil {
		t.Fatal(err)
	}
	return asString(t, vm[name])
}

func TestVMCreate(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	// The VM boots: ssh fails, then it answers; its daemon is not up yet; the boot is done.
	f.then("describe", reply{exit: 255, stderr: "ssh: connect to host 192.0.2.7 port 22: Connection refused"})
	f.then("status", reply{exit: 1, stderr: "the host daemon does not answer"}, reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")},
		reply{exit: 1, stderr: "the host daemon restarts"}) // after the install: tried again
	config := h.vmConfig("1.1.0", map[string]tftypes.Value{
		"secret_inputs_wo": strMap(map[string]string{"API_KEY": secretVal}), "secret_inputs_wo_version": num(1),
	})
	state := h.create(config)
	// A failed status is looked into (probe: the installer is there), then waited out.
	want := []string{"describe", "describe", "boot", "status", "probe", "describe", "boot", "status", "describe", "install", "status", "status", "retire", "hostkey"}
	if got := f.ops(); !slices.Equal(got, want) {
		t.Errorf("ops\n%q\nwant\n%q", got, want)
	}
	if b := f.callsOf("boot")[0]; !slices.Equal(b.argv, []string{"sudo", "-n", "systemctl", "start", "notes.service"}) {
		t.Errorf("boot %q", b.argv)
	}
	if r := f.callsOf("retire")[0]; !slices.Equal(r.argv, []string{"sudo", "-n", "notes-stow", "host-key", "--json"}) {
		t.Errorf("retire %q", r.argv)
	}
	in := f.callsOf("install")[0]
	if strings.Contains(strings.Join(in.argv, " "), secretVal) || !strings.Contains(string(in.stdin), secretVal) {
		t.Errorf("the secret input is not on standard input alone: %q", in.argv)
	}
	if !slices.Contains(in.argv, "ADMIN_EMAIL=a@b") || !slices.Contains(in.argv, "sudo") {
		t.Errorf("install argv %q", in.argv)
	}
	a := h.attrs(state)
	if vmAttr(t, h, state, "version") != "1.1.0" || asString(t, a["status"]) != "installed" || asString(t, a["id"]) != "192.0.2.7/notes-stow" || vmAttr(t, h, state, "short_name") != "notes" {
		t.Errorf("state %v", a)
	}
	if got := vmAttr(t, h, state, "host_key_line"); got != ownLine {
		t.Errorf("host_key_line %q", got)
	}
	// The one-time key is retired: nothing accepts it any more.
	if got := vmAttr(t, h, state, "seed_boot_id"); got != "<null>" {
		t.Errorf("seed_boot_id after the retirement %q", got)
	}
	if !a["secret_inputs_wo"].IsNull() {
		t.Error("a write-only value in state")
	}
	f.reset()
	if r := h.read(state); errorsOf(r.Diagnostics) != "" {
		t.Fatal(errorsOf(r.Diagnostics))
	}
	if c := f.lastConn(); c.KnownHostsLine != ownLine || len(c.AlsoKnownHostsLines) != 0 {
		t.Errorf("a connection after the install %+v", c)
	}
	// A VM ssh does not reach stays in state, the error naming the ways on; another failure is
	// not taken for it.
	f.set("status", reply{exit: 255, stderr: "ssh: connect to host 192.0.2.7 port 22: No route to host"})
	r := h.read(state)
	if got := errorsOf(r.Diagnostics); !strings.Contains(got, "Cannot reach the VM 192.0.2.7") || !strings.Contains(got, "tofu state rm") || !strings.Contains(got, "-refresh=false") {
		t.Errorf("an unreachable VM: %q", got)
	}
	if h.attrs(r.NewState) == nil {
		t.Error("an unreachable VM is forgotten")
	}
	f.set("status", reply{exit: 255, stderr: "@@@ WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED! @@@\nHost key verification failed."})
	if got := errorsOf(h.read(state).Diagnostics); !strings.Contains(got, "The VM 192.0.2.7 serves another host key") ||
		!strings.Contains(got, "`192.0.2.7/notes-stow`") || !strings.Contains(got, "VM made again from its seed") || !strings.Contains(got, "known_hosts_line") {
		t.Errorf("a VM serving another key: %q", got)
	}
	f.set("status", reply{exit: 255, stderr: "ops@192.0.2.7: Permission denied (publickey)."})
	if got := errorsOf(h.read(state).Diagnostics); !strings.Contains(got, "ssh's login to the VM 192.0.2.7 was refused") ||
		!strings.Contains(got, "user or private_key_file") || !strings.Contains(got, "tofu apply -refresh=false") ||
		strings.Contains(got, "docker.") || strings.Contains(got, "made again") {
		t.Errorf("a VM refusing the login: %q", got)
	}
	f.set("status", reply{exit: 1, stderr: "status: the daemon is down"})
	if got := errorsOf(h.read(state).Diagnostics); strings.Contains(got, "Cannot reach") {
		t.Errorf("a failed status taken for an unreachable VM: %q", got)
	}
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	// known_hosts_line may go once the own key is in state.
	noLine := fill(h.typ, map[string]tftypes.Value{"vm": h.block("vm", map[string]tftypes.Value{
		"host": str("192.0.2.9"), "user": str("deploy"), "private_key_file": str("/keys/deploy"), "version": str("1.1.0"), "short_name": str("notes")}),
		"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b"}), "secret_inputs_wo_version": num(1), "deletion_protection": boolean(false)})
	if d := errorsOf(h.validate(noLine)); d != "" {
		t.Fatalf("no known_hosts_line after the install: %s", d)
	}
	f.reset()
	a2 := h.update(state, noLine)
	if d := errorsOf(a2.Diagnostics); d != "" {
		t.Fatal(d)
	}
	// A change of the connection alone (the way on of a refused login) runs nothing on the VM.
	if ops := f.ops(); len(ops) != 0 || vmAttr(t, h, a2.NewState, "user") != "deploy" || vmAttr(t, h, a2.NewState, "private_key_file") != "/keys/deploy" {
		t.Errorf("a connection change: ops %q, vm %v", ops, h.attrs(a2.NewState)["vm"])
	}
	// Another key on the VM at its new address: the import named is the address a read uses.
	f.set("status", reply{exit: 255, stderr: "Host key verification failed."})
	if got := errorsOf(h.read(a2.NewState).Diagnostics); !strings.Contains(got, "`192.0.2.9/notes-stow`") {
		t.Errorf("another key after a new address: %q", got)
	}
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	if vmAttr(t, h, a2.NewState, "host_key_line") != ownLine || vmAttr(t, h, a2.NewState, "seed_boot_id") != "<null>" {
		t.Errorf("an update of the provider's own settings changed the VM's keys: %v", h.attrs(a2.NewState)["vm"])
	}
	// Destroying it forgets it: nothing runs on the VM.
	f.reset()
	if d := errorsOf(h.destroy(a2.NewState).Diagnostics); d != "" || len(f.ops()) != 0 {
		t.Errorf("destroy: %s %q", d, f.ops())
	}
}

// TestVMRetireFails: a retirement that fails is a warning; the one-time key is accepted beside
// the VM's own until a later boot is seen, then no more.
func TestVMRetireFails(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.set("retire", reply{exit: 1, stderr: "sudo: a terminal is required"})
	config := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, config).PlannedState, config)
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if !strings.Contains(diagText(a.Diagnostics), "was not retired") {
		t.Errorf("no warning: %s", diagText(a.Diagnostics))
	}
	state := a.NewState
	if got := vmAttr(t, h, state, "seed_boot_id"); got != "boot-1" {
		t.Errorf("seed_boot_id %q", got)
	}
	f.reset()
	state = h.read(state).NewState
	if c := f.lastConn(); c.KnownHostsLine != ownLine || !slices.Equal(c.AlsoKnownHostsLines, []string{seedLine}) {
		t.Errorf("a connection before the reboot %+v", c)
	}
	// Another host key while the one-time key is still accepted beside the own one: the own key
	// state holds is the one a read needs, so a changed own key is a new import.
	f.set("status", reply{exit: 255, stderr: "Host key verification failed."})
	if got := errorsOf(h.read(state).Diagnostics); !strings.Contains(got, "serves another host key") || !strings.Contains(got, "the seed's line beside it") ||
		!strings.Contains(got, "`tofu import` it again (`192.0.2.7/notes-stow`)") || strings.Contains(got, "tofu apply -refresh=false`, which saves") {
		t.Errorf("another key before the retirement: %q", got)
	}
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	// An upgrade's reboot retires it: the update's reads go on under the VM's own key.
	f.reset()
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	up := h.update(state, h.vmConfig("1.2.0", nil))
	if d := errorsOf(up.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if got := vmAttr(t, h, up.NewState, "seed_boot_id"); got != "<null>" {
		t.Errorf("seed_boot_id after the upgrade %q", got)
	}
	f.reset()
	h.read(up.NewState)
	if c := f.lastConn(); len(c.AlsoKnownHostsLines) != 0 {
		t.Errorf("the one-time key is still accepted after the reboot %+v", c)
	}
}

func TestVMCreateRefused(t *testing.T) {
	t.Parallel()
	timeout := func(h *harness) tftypes.Value {
		return h.vmConfig("1.1.0", map[string]tftypes.Value{"timeouts": h.block("timeouts", map[string]tftypes.Value{"create": str("300ms")})})
	}
	for name, c := range map[string]struct {
		setup func(*vmFake)
		cfg   func(*harness) tftypes.Value
		want  string
		ran   string                 // an op that must not have run
		at    *tftypes.AttributePath // the error's attribute, when it names one
	}{
		"the installer refuses": {
			setup: func(f *vmFake) {
				f.set("install", reply{exit: 3, stdout: `{"format":1,"result":"nothing","refused":{"reason":"API_KEY is required","fix":"give it"}}`})
			},
			want: "API_KEY is required", ran: "hostkey",
		},
		"the install failed": {
			setup: func(f *vmFake) {
				f.set("status", reply{stdout: `{"format":1,"name":"notes","installed":null,"install_failed":"provision hook exited 1","boot":"active","boot_id":"b"}`})
			},
			want: "provision hook exited 1", ran: "hostkey",
		},
		"a version other than the disk's": {
			cfg:  func(h *harness) tftypes.Value { return h.vmConfig("1.2.0", nil) },
			want: `set version = "1.1.0"`, ran: "install",
		},
		"a secret input in inputs": {
			cfg: func(h *harness) tftypes.Value {
				return h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"API_KEY": "x"})})
			},
			want: "secret input in inputs", ran: "install",
		},
		"no known_hosts_line": {
			cfg: func(h *harness) tftypes.Value {
				return fill(h.typ, map[string]tftypes.Value{"vm": h.block("vm", map[string]tftypes.Value{
					"host": str("192.0.2.7"), "user": str("ops"), "version": str("1.1.0"), "short_name": str("notes")})})
			},
			want: "known_hosts_line is required to install", ran: "describe",
		},
		"still on the recovery system": {
			setup: func(f *vmFake) {
				f.set("status", reply{stdout: strings.Replace(vmStatusJSON("1.1.0", "boot-1", ""), `"boot":"active"`, `"boot":"recovery"`, 1)})
			},
			cfg: timeout, want: "answers from its recovery system", ran: "install",
		},
		"a key ssh cannot use": {
			setup: func(f *vmFake) {
				f.keyErr = &target.KeyError{KeyFile: "/k/id", Reason: "there is no ssh agent: SSH_AUTH_SOCK is not set", Fix: "ssh-add /k/id"}
			},
			cfg: func(h *harness) tftypes.Value {
				return h.vmConfig("1.1.0", map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"private_key_file": str("/k/id")})})
			},
			want: "ssh-add /k/id", ran: "describe", at: tftypes.NewAttributePath().WithAttributeName("private_key_file"), // stowage_vm_install's own
		},
		"a refused login": {
			setup: func(f *vmFake) {
				f.set("describe", reply{exit: 255, stderr: "ops@192.0.2.7: Permission denied (publickey)."})
			},
			cfg: timeout, want: "logs in only through an ssh agent", ran: "boot",
		},
		"never answering": {
			setup: func(f *vmFake) { f.set("describe", reply{exit: 255, stderr: "No route to host"}) },
			cfg:   timeout, want: "No route to host", ran: "boot",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, f := newVMHarness(t)
			if c.setup != nil {
				c.setup(f)
			}
			cfg := h.vmConfig("1.1.0", nil)
			if c.cfg != nil {
				cfg = c.cfg(h)
			}
			a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
			if got := errorsOf(a.Diagnostics); !strings.Contains(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
			if slices.Contains(f.ops(), c.ran) {
				t.Errorf("%s ran: %q", c.ran, f.ops())
			}
			if c.at != nil && !slices.ContainsFunc(a.Diagnostics, func(d *tfprotov6.Diagnostic) bool { return c.at.Equal(d.Attribute) }) {
				for _, d := range a.Diagnostics {
					t.Logf("%s %s: %v", d.Severity, d.Summary, d.Attribute)
				}
				t.Errorf("no error on %s", c.at)
			}
			if h.attrs(a.NewState) != nil {
				t.Error("a failed create left state")
			}
		})
	}
}

// TestVMFirstBootSwitchesOS: a disk of another release writes this release's OS and reboots in its
// boot unit: the provider reads the OS that answers after it.
func TestVMFirstBootSwitchesOS(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.then("describe", reply{stdout: describeOf("1.0.0", "")})
	f.then("boot", reply{exit: 255, stderr: "Connection closed by remote host"})
	state := h.create(h.vmConfig("1.1.0", nil))
	if vmAttr(t, h, state, "version") != "1.1.0" || len(f.callsOf("install")) != 1 {
		t.Errorf("state %v ops %q", h.attrs(state), f.ops())
	}
	// An OS that changes between the boot unit and the read is read again.
	h3, f3 := newVMHarness(t)
	f3.then("describe", reply{stdout: describeOf("1.0.0", "")}, reply{stdout: vmDescribe})
	if s := h3.create(h3.vmConfig("1.1.0", nil)); vmAttr(t, h3, s, "version") != "1.1.0" || f3.ops()[3] != "describe" || f3.ops()[4] != "describe" {
		t.Errorf("state %v ops %q", h3.attrs(s), f3.ops())
	}
}

// TestVMUpdateWaitsForARestartedVM: an apply finding the VM restarted by another resource (ssh
// failing, then its daemon not up, then its boot not settled) waits it out and goes on.
func TestVMUpdateWaitsForARestartedVM(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	f.reset()
	unsettled := strings.Replace(vmStatusJSON("1.1.0", "boot-1", ""), `"boot_id"`, `"boot_settled":false,"boot_id"`, 1)
	f.then("status", reply{exit: 255, stderr: "ssh: connect to host vm port 22: No route to host"},
		reply{exit: 1, stderr: "error: the host daemon is not reachable"}, reply{stdout: unsettled})
	cfg := h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "new@b"})})
	a := h.update(state, cfg)
	// The re-run comes after the fourth read: the first settled one.
	ops := f.ops()
	reads, rerun := 0, -1
	for _, op := range ops {
		switch op {
		case "status":
			reads++
		case "install":
			rerun = reads
		}
	}
	if d := errorsOf(a.Diagnostics); d != "" || len(f.callsOf("install")) != 1 || rerun != 4 {
		t.Fatalf("%s, the re-run after %d reads, ops %q", d, rerun, ops)
	}
}

// TestVMUpgradeAddsInputs: the inputs the new release adds go with the upgrade, which stages them
// for the boot into it; the domains of the routes it adds go to its re-run after the reboot. An
// OS whose upgrade takes no input (built before Stowage 0.43.0) is upgraded without them, and its
// re-run gives them. An input the new release declares secret, given in inputs, is refused once
// it runs, and kept out of state.
func TestVMUpgradeAddsInputs(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	f.reset()
	f.then("status",
		reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")},
		reply{exit: 255, stderr: "Connection closed"}, // the status after the verdict, cut once
	)
	f.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	f.then("describe", reply{stdout: vmDescribe}, reply{stdout: describeOf("1.2.0", `{"key":"NEW_IN_12"},{"key":"NEW_TOKEN","secret":true}`)})
	cfg := h.vmConfig("1.2.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b", "NEW_IN_12": "x"}),
		"domains": strMap(map[string]string{"admin": "admin.lan"})})
	a := h.update(state, cfg)
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	installs, upgrades := f.callsOf("install"), f.callsOf("upgrade")
	if len(upgrades) != 1 || !strings.Contains(untarAll(t, upgrades[0].stdin)["answers"], `NEW_IN_12: "x"`) || slices.Contains(upgrades[0].argv, "--set") || slices.Contains(upgrades[0].argv, "admin=admin.lan") {
		t.Errorf("upgrades %q", upgrades)
	}
	if len(installs) != 1 || slices.Contains(installs[0].argv, "NEW_IN_12=x") || !slices.Contains(installs[0].argv, "admin=admin.lan") {
		t.Errorf("installs %q", installs)
	}
	if i := slices.Index(f.ops(), "upgrade"); i < 0 || i > slices.Index(f.ops(), "install") {
		t.Errorf("the re-run is not after the upgrade: %q", f.ops())
	}
	if vmAttr(t, h, a.NewState, "version") != "1.2.0" {
		t.Errorf("state %v", h.attrs(a.NewState))
	}

	// An older OS: the upgrade refuses --answers, runs again without it, and the re-run gives it.
	ho, fo := newVMHarness(t)
	state = ho.create(ho.vmConfig("1.1.0", nil))
	fo.reset()
	fo.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	fo.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	fo.then("describe", reply{stdout: vmDescribe}, reply{stdout: describeOf("1.2.0", `{"key":"NEW_IN_12"}`)})
	fo.then("upgrade", reply{exit: 1, stderr: "Error: unknown flag: --answers\n"})
	a = ho.update(state, ho.vmConfig("1.2.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b", "NEW_IN_12": "x"})}))
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if up, in := fo.callsOf("upgrade"), fo.callsOf("install"); len(up) != 2 || len(up[1].stdin) != 0 || len(in) != 1 || !slices.Contains(in[0].argv, "NEW_IN_12=x") {
		t.Errorf("an older OS: upgrades %q, installs %q", up, in)
	}

	// A release whose boot takes no input (the VM's updates says so: built before Stowage 0.43.0):
	// upgraded without it, the re-run gives it.
	hn, fn := newVMHarness(t)
	state = hn.create(hn.vmConfig("1.1.0", nil))
	fn.reset()
	fn.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	fn.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	fn.then("describe", reply{stdout: vmDescribe}, reply{stdout: describeOf("1.2.0", `{"key":"NEW_IN_12"}`)})
	fn.set("updates", reply{stdout: `{"channel":"stable"}`})
	a = hn.update(state, hn.vmConfig("1.2.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b", "NEW_IN_12": "x"})}))
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if up, in := fn.callsOf("upgrade"), fn.callsOf("install"); len(up) != 1 || len(up[0].stdin) != 0 || len(in) != 1 || !slices.Contains(in[0].argv, "NEW_IN_12=x") {
		t.Errorf("a release taking no input: upgrades %q, installs %q", up, in)
	}

	// updates failing: an error before the upgrade, which does not run.
	hu, fu := newVMHarness(t)
	state = hu.create(hu.vmConfig("1.1.0", nil))
	fu.reset()
	fu.set("updates", reply{exit: 3, stdout: `{"format":1,"result":"nothing","refused":{"reason":"1.2.0 is not on beta"}}`})
	a = hu.update(state, hu.vmConfig("1.2.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b", "NEW_IN_12": "x"})}))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "Reading the VM's updates") || !strings.Contains(got, "1.2.0 is not on beta") || len(fu.callsOf("upgrade")) != 0 {
		t.Errorf("updates refused: %s, ops %q", got, fu.ops())
	}
	hu, fu = newVMHarness(t)
	state = hu.create(hu.vmConfig("1.1.0", nil))
	fu.reset()
	fu.set("updates", reply{exit: 1, stderr: "error: the registry did not answer"})
	a = hu.update(state, hu.vmConfig("1.2.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b", "NEW_IN_12": "x"})}))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "Reading the VM's updates") || !strings.Contains(got, "updates failed (exit 1)") || len(fu.callsOf("upgrade")) != 0 {
		t.Errorf("updates failing: %s, ops %q", got, fu.ops())
	}

	// A secret input of the new release given in inputs: refused once it runs, no re-run, and
	// kept out of state.
	h2, f2 := newVMHarness(t)
	state = h2.create(h2.vmConfig("1.1.0", nil))
	f2.reset()
	f2.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f2.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	f2.then("describe", reply{stdout: vmDescribe}, reply{stdout: describeOf("1.2.0", `{"key":"NEW_TOKEN","secret":true}`)})
	a = h2.update(state, h2.vmConfig("1.2.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b", "NEW_TOKEN": secretVal})}))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "NEW_TOKEN is a secret input of notes 1.2.0") {
		t.Errorf("a secret input the release adds: %s", got)
	}
	if len(f2.callsOf("install")) != 0 {
		t.Errorf("the re-run ran: %q", f2.ops())
	}
	var inputs map[string]tftypes.Value
	_ = h2.attrs(a.NewState)["inputs"].As(&inputs)
	if _, ok := inputs["NEW_TOKEN"]; ok || vmAttr(t, h2, a.NewState, "version") != "1.2.0" {
		t.Errorf("state after the refusal: %v", h2.attrs(a.NewState))
	}
}

// TestVMUpgradeFallsBack: an upgrade whose boot fails its health gate is an error saving the
// release the VM runs, and the next plan proposes the upgrade again.
func TestVMUpgradeFallsBack(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	f.reset()
	f.then("status",
		reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")},
		reply{stdout: vmStatusJSON("1.1.0", "boot-2", `,"on_trial":true`)},
	)
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-3", `,"fallback":true,"failed_boot":{"release":{"version":"1.2.0","revision":1},"at":"t","reason":"api not ready in 5m"}`)})
	f.set("events", fellBack("api not ready in 5m", "boot-3"))
	config := h.vmConfig("1.2.0", nil)
	a := h.update(state, config)
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "did not keep 1.2.0's boot (api not ready in 5m): the VM went back to the passive system") || !strings.Contains(got, "runs 1.1.0") {
		t.Errorf("a fallback: %s", got)
	}
	if v := vmAttr(t, h, a.NewState, "version"); v != "1.1.0" {
		t.Errorf("state's version after a fallback: %s", v)
	}
	if p := h.plan(a.NewState, config); errorsOf(p.Diagnostics) != "" || vmAttr(t, h, p.PlannedState, "version") != "1.2.0" {
		t.Errorf("the next plan does not propose the upgrade again: %s", errorsOf(p.Diagnostics))
	}

	// The trial boot's went_back is read before the passive boot's verdict: the wait goes on to
	// that verdict, and reads the status after it.
	h3, f3 := newVMHarness(t)
	state = h3.create(h3.vmConfig("1.1.0", nil))
	f3.reset()
	f3.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f3.set("status", reply{stdout: passiveStatus("1.1.0", "1.1.0", "boot-3", "")})
	f3.then("events", reply{stdout: judgedJSON(10, "boot-trial", "1.2.0", "went_back", "api not ready in 5m", true, "")})
	f3.set("events", reply{stdout: judgedJSON(11, "boot-3", "1.1.0", "healthy", "", false, "")})
	a = h3.update(state, config)
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "went back to the passive system") || !strings.Contains(got, "runs 1.1.0") || vmAttr(t, h3, a.NewState, "version") != "1.1.0" {
		t.Errorf("a fallback read mid-boot: %s, version %s", got, vmAttr(t, h3, a.NewState, "version"))
	}

	// The passive boot failed too, its unit never taking the install back: both verdicts said,
	// never the upgrade taken as done.
	h4, f4 := newVMHarness(t)
	state = h4.create(h4.vmConfig("1.1.0", nil))
	f4.reset()
	f4.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f4.set("status", reply{stdout: passiveStatus("1.1.0", "1.2.0", "boot-3", "")})
	f4.set("events", reply{stdout: judgedJSON(10, "boot-trial", "1.2.0", "went_back", "api not ready in 5m", true, "") +
		judgedJSON(11, "boot-3", "1.1.0", "kept_unhealthy", "the boot unit failed", false, "the boot is not on trial: there is nothing to go back to")})
	a = h4.update(state, config)
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "did not keep 1.2.0's boot (api not ready in 5m)") || !strings.Contains(got, "1.1.0's boot unhealthy: the boot unit failed") || !strings.Contains(got, "runs 1.2.0") || strings.Contains(got, "re-run") {
		t.Errorf("a failed passive boot after a fallback: %s", got)
	}

	// A kept boot on trial: the gate's reason and why it kept the boot.
	h6, f6 := newVMHarness(t)
	state = h6.create(h6.vmConfig("1.1.0", nil))
	f6.reset()
	f6.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f6.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	f6.set("events", reply{stdout: judgedJSON(10, "boot-2", "1.2.0", "kept_unhealthy", "api not ready", true, "a rollback barrier")})
	a = h6.update(state, config)
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "It kept that boot, as going back is refused: a rollback barrier") || !strings.Contains(got, "no plan changes that") || strings.Contains(got, "re-run") || vmAttr(t, h6, a.NewState, "version") != "1.2.0" {
		t.Errorf("a kept boot: %s", got)
	}

	// A went_back whose reboot never came (marking the boot good failed): the wait runs out
	// naming the verdict; a journal that started again is read on from its last entry.
	h7, f7 := newVMHarness(t)
	state = h7.create(h7.vmConfig("1.1.0", nil))
	f7.reset()
	f7.then("status", reply{stdout: strings.Replace(vmStatusJSON("1.1.0", "boot-1", ""), `"boot_id"`, `"events":900,"boot_id"`, 1)})
	f7.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	f7.then("events", reply{stdout: `{"seq":1,"at":"t","kind":"boot.started","boot_id":"boot-2"}` + "\n" + judgedJSON(2, "boot-2", "1.2.0", "went_back", "marking the boot good failed: read-only", true, "")})
	f7.set("events", reply{})
	a = h7.update(state, h7.vmConfig("1.2.0", map[string]tftypes.Value{"timeouts": h7.block("timeouts", map[string]tftypes.Value{"update": str("300ms")})}))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "had not come back") || !strings.Contains(got, "did not keep 1.2.0's boot (marking the boot good failed: read-only)") || !strings.Contains(got, "the VM still runs that boot") {
		t.Errorf("a went_back without its reboot: %s", got)
	}
	if ev := f7.callsOf("events"); len(ev) < 2 || ev[0].argv[3] != "900" || ev[1].argv[3] != "2" {
		t.Errorf("the journal's cursor: %v", ev)
	}

	// The same, the new release adding a route whose domain the re-run gives: the error says that
	// re-run comes next; a verdict without a reason or a release still reads.
	h9, f9 := newVMHarness(t)
	state = h9.create(h9.vmConfig("1.1.0", nil))
	f9.reset()
	f9.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f9.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	f9.then("describe", reply{stdout: vmDescribe}, reply{stdout: describeOf("1.2.0", `{"key":"NEW_IN_12"}`)})
	f9.set("events", reply{stdout: `{"seq":4,"kind":"boot.judged","boot_id":"boot-2","on_trial":true,"verdict":"kept_unhealthy"}` + "\n"})
	a = h9.update(state, h9.vmConfig("1.2.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b", "NEW_IN_12": "x"}),
		"domains": strMap(map[string]string{"admin": "admin.lan"})}))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "found a release's boot unhealthy: no reason given. It kept that boot, as going back is refused: no reason given") || !strings.Contains(got, "What 1.2.0 adds (inputs, domains, ports) was not given: the next plan proposes that re-run") {
		t.Errorf("a kept boot adding an input: %s", got)
	}

	// The wait's own account at a timeout: no verdict yet, then a verdict on a boot the VM no
	// longer runs.
	for name, c := range map[string]struct{ events, want string }{
		"no verdict":     {"", "the journal holds no verdict yet on a boot after the change's"},
		"another boot":   {judgedJSON(3, "boot-2", "1.2.0", "healthy", "", true, ""), "the gate judged boot boot-2, and the VM answers from boot boot-3"},
		"went back, off": {judgedJSON(3, "boot-2", "1.2.0", "went_back", "", true, ""), "the gate did not keep boot boot-2; the VM answers from boot boot-3, not judged yet"},
	} {
		hc, fc := newVMHarness(t)
		state = hc.create(hc.vmConfig("1.1.0", nil))
		fc.reset()
		fc.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
		fc.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-3", "")})
		fc.set("events", reply{stdout: c.events})
		a = hc.update(state, hc.vmConfig("1.2.0", map[string]tftypes.Value{"timeouts": hc.block("timeouts", map[string]tftypes.Value{"update": str("300ms")})}))
		if got := errorsOf(a.Diagnostics); !strings.Contains(got, c.want) {
			t.Errorf("%s: %s", name, got)
		}
	}

	// GRUB fell back before the gate judged the trial boot: no went_back, the passive boot judged
	// healthy; the error says Kairos fell back.
	h8, f8 := newVMHarness(t)
	state = h8.create(h8.vmConfig("1.1.0", nil))
	f8.reset()
	f8.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f8.set("status", reply{stdout: passiveStatus("1.1.0", "1.1.0", "boot-3", "")})
	a = h8.update(state, config)
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "Kairos booted the passive system") || !strings.Contains(got, "runs 1.1.0") {
		t.Errorf("a fallback with no verdict: %s", got)
	}

	// A reboot never followed: the error, and state saved as before the upgrade.
	h2, f2 := newVMHarness(t)
	state = h2.create(h2.vmConfig("1.1.0", nil))
	f2.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	cfg := h2.vmConfig("1.2.0", map[string]tftypes.Value{"timeouts": h2.block("timeouts", map[string]tftypes.Value{"update": str("300ms")})})
	a = h2.update(state, cfg)
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "had not come back from its reboot") || a.NewState == nil || vmAttr(t, h2, a.NewState, "version") != "1.1.0" {
		t.Errorf("no reboot: %s", got)
	}
}

// TestVMUpgradeLastReadFails: the release changed and the re-run went: a status that cannot be
// read at the end keeps the one read after the reboot, never the state before.
func TestVMUpgradeLastReadFails(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	f.reset()
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")}, reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	f.set("status", reply{exit: 1, stderr: "the host daemon does not answer"})
	f.set("events", reply{stdout: judgedJSON(3, "boot-2", "1.2.0", "healthy", "", true, "")})
	f.then("describe", reply{stdout: vmDescribe}, reply{stdout: describeOf("1.2.0", `{"key":"NEW_IN_12"}`)})
	a := h.update(state, h.vmConfig("1.2.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b", "NEW_IN_12": "x"}),
		"domains": strMap(map[string]string{"admin": "admin.lan"})}))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "the host daemon does not answer") {
		t.Errorf("got %s", got)
	}
	var inputs map[string]tftypes.Value
	_ = h.attrs(a.NewState)["inputs"].As(&inputs)
	if vmAttr(t, h, a.NewState, "version") != "1.2.0" || inputs["NEW_IN_12"].IsNull() {
		t.Errorf("state %v", h.attrs(a.NewState))
	}
}

func TestVMRollback(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	withPrev := strings.Replace(vmStatusJSON("1.2.0", "boot-1", ""), `"previous":null`, `"previous":{"version":"1.1.0","revision":1}`, 1)
	f.set("describe", reply{stdout: describeOf("1.2.0", "")})
	f.set("status", reply{stdout: withPrev})
	state := h.create(h.vmConfig("1.2.0", nil))
	back := h.vmConfig("1.1.0", nil)
	if got := errorsOf(h.plan(state, back).Diagnostics); !strings.Contains(got, "a rollback needs allow_rollback") {
		t.Errorf("a rollback without allow_rollback: %s", got)
	}
	f.reset()
	f.then("status", reply{stdout: withPrev})
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-2", `,"boot":"passive","fallback":true`)})
	a := h.update(state, h.vmConfig("1.1.0", map[string]tftypes.Value{"allow_rollback": boolean(true)}))
	if got := errorsOf(a.Diagnostics); got != "" {
		t.Fatal(got)
	}
	if len(f.callsOf("rollback")) != 1 || len(f.callsOf("upgrade")) != 0 || vmAttr(t, h, a.NewState, "version") != "1.1.0" {
		t.Errorf("ops %q, state %v", f.ops(), h.attrs(a.NewState))
	}
	both := h.vmConfig("1.1.0", map[string]tftypes.Value{"allow_rollback": boolean(true), "inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})})
	if got := errorsOf(h.plan(state, both).Diagnostics); !strings.Contains(got, "a rollback goes alone") || !strings.Contains(got, "version goes back to previous.version") {
		t.Errorf("a rollback with an input change: %s", got)
	}
}

// passiveStatus is a passive boot's status: the OS carries os, the install runs installed — the
// release the rollback left until the boot unit takes it back.
func passiveStatus(os, installed, boot, extra string) string {
	s := strings.Replace(vmStatusJSON(installed, boot, `,"boot":"passive","fallback":true`+extra), `"os":{"version":"`+installed+`"`, `"os":{"version":"`+os+`"`, 1)
	return s
}

// TestVMRollbackWaitsForTheBoot: a rollback's passive boot answers before its boot unit has taken
// the install back; the provider reads on until the install runs the OS's release.
func TestVMRollbackWaitsForTheBoot(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	withPrev := strings.Replace(vmStatusJSON("1.2.0", "boot-1", ""), `"previous":null`, `"previous":{"version":"1.1.0","revision":1}`, 1)
	f.set("describe", reply{stdout: describeOf("1.2.0", "")})
	f.set("status", reply{stdout: withPrev})
	state := h.create(h.vmConfig("1.2.0", nil))
	f.reset()
	f.then("status", reply{stdout: strings.Replace(withPrev, `"boot_id"`, `"events":7,"boot_id"`, 1)})
	f.set("status", reply{stdout: passiveStatus("1.1.0", "1.1.0", "boot-2", "")})
	f.mu.Lock()
	f.unjudged = &reply{stdout: passiveStatus("1.1.0", "1.2.0", "boot-2", "")} // until the gate judged it
	f.mu.Unlock()
	f.then("events", reply{}, reply{}) // the gate has not judged the passive boot yet
	a := h.update(state, h.vmConfig("1.1.0", map[string]tftypes.Value{"allow_rollback": boolean(true)}))
	if got := errorsOf(a.Diagnostics); got != "" {
		t.Fatal(got)
	}
	if v := vmAttr(t, h, a.NewState, "version"); v != "1.1.0" || len(f.callsOf("events")) < 3 {
		t.Errorf("version %s after %d journal reads", v, len(f.callsOf("events")))
	}
	if ev := f.callsOf("events"); len(ev) == 0 || !slices.Equal(ev[0].argv, []string{"notes-stow", "events", "--after", "7", "--json"}) {
		t.Errorf("the journal read from the status's last entry: %v", ev)
	}

	// The passive boot's unit refused to go back: the gate's failed boot ends the wait, and the
	// error says the VM runs 1.2.0.
	h2, f2 := newVMHarness(t)
	f2.set("describe", reply{stdout: describeOf("1.2.0", "")})
	f2.set("status", reply{stdout: withPrev})
	state = h2.create(h2.vmConfig("1.2.0", nil))
	f2.reset()
	f2.then("status", reply{stdout: withPrev}, reply{stdout: passiveStatus("1.1.0", "1.2.0", "boot-2", "")})
	f2.set("status", reply{stdout: passiveStatus("1.1.0", "1.2.0", "boot-2", `,"failed_boot":{"release":{"version":"1.1.0","revision":1},"at":"t","reason":"the boot unit failed"}`)})
	f2.set("events", reply{stdout: judgedJSON(5, "boot-2", "1.1.0", "kept_unhealthy", "the boot unit failed", false, "the boot is not on trial: there is nothing to go back to")})
	a = h2.update(state, h2.vmConfig("1.1.0", map[string]tftypes.Value{"allow_rollback": boolean(true), "timeouts": h2.block("timeouts", map[string]tftypes.Value{"update": str("2s")})}))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "the boot unit failed") || !strings.Contains(got, "runs 1.2.0") || strings.Contains(got, "had not come back") {
		t.Errorf("a refused rollback boot: %s", got)
	}
	if v := vmAttr(t, h2, a.NewState, "version"); v != "1.2.0" {
		t.Errorf("state's version after a refused rollback boot: %s", v)
	}

	// The boot took the install back, then the gate found it unhealthy: the error says the
	// gate's verdict, and that the VM runs 1.1.0.
	h3, f3 := newVMHarness(t)
	f3.set("describe", reply{stdout: describeOf("1.2.0", "")})
	f3.set("status", reply{stdout: withPrev})
	state = h3.create(h3.vmConfig("1.2.0", nil))
	f3.reset()
	f3.then("status", reply{stdout: withPrev})
	f3.set("status", reply{stdout: passiveStatus("1.1.0", "1.1.0", "boot-2", `,"failed_boot":{"release":{"version":"1.1.0","revision":1},"at":"t","reason":"api not ready"}`)})
	f3.set("events", reply{stdout: judgedJSON(5, "boot-2", "1.1.0", "kept_unhealthy", "api not ready", false, "the boot is not on trial: there is nothing to go back to")})
	a = h3.update(state, h3.vmConfig("1.1.0", map[string]tftypes.Value{"allow_rollback": boolean(true)}))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "1.1.0's boot unhealthy: api not ready") || !strings.Contains(got, "runs 1.1.0") {
		t.Errorf("an unhealthy rolled-back boot: %s", got)
	}
}

func TestVMRerun(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	f.reset()
	a := h.update(state, h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})}))
	if got := errorsOf(a.Diagnostics); got != "" {
		t.Fatal(got)
	}
	if in := f.callsOf("install"); len(in) != 1 || !slices.Contains(in[0].argv, "ADMIN_EMAIL=c@d") || len(f.callsOf("upgrade")) != 0 {
		t.Errorf("ops %q", f.ops())
	}
}

// secrets_wo goes to the VM's first install, a file on standard input (never an argument), for a
// seed whose first install awaits it; a re-run never gets it.
func TestVMCreateGivesTheSecretsExport(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.then("status", reply{stdout: awaitingSecrets()}, reply{stdout: awaitingSecrets()})
	state := h.create(h.vmConfig("1.1.0", map[string]tftypes.Value{"secrets_wo": str("export-" + secretVal)}))
	in := f.callsOf("install")
	if len(in) != 1 || !slices.Contains(in[0].argv, "secrets") || untarAll(t, in[0].stdin)["secrets"] != "export-"+secretVal ||
		strings.Contains(strings.Join(in[0].argv, " "), secretVal) {
		t.Fatalf("install %q", in)
	}
	f.reset()
	h.update(state, h.vmConfig("1.1.0", map[string]tftypes.Value{"secrets_wo": str("export-" + secretVal), "inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})}))
	if in := f.callsOf("install"); len(in) != 1 || in[0].stdin != nil && untarAll(t, in[0].stdin)["secrets"] != "" {
		t.Fatalf("a re-run given the export: %q", in)
	}
}

func TestVMValidation(t *testing.T) {
	t.Parallel()
	h, _ := newVMHarness(t)
	for name, c := range map[string]struct {
		cfg  tftypes.Value
		want string
	}{
		"no short_name": {fill(h.typ, map[string]tftypes.Value{"vm": h.block("vm", map[string]tftypes.Value{
			"host": str("192.0.2.7"), "user": str("ops"), "known_hosts_line": str(seedLine), "version": str("1.1.0")})}), "short_name is required"},
		"a bad short_name": {fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"short_name": str("a/b")})}), "not an installer's short name"},
		"a bad line":       {fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"known_hosts_line": str("@revoked x ssh-ed25519 " + edKey)})}), "does not parse"},
	} {
		if got := errorsOf(h.validate(c.cfg)); !strings.Contains(got, c.want) {
			t.Errorf("%s: %s", name, got)
		}
	}
	if got := errorsOf(h.validate(h.vmConfig("1.1.0", nil))); got != "" {
		t.Errorf("the clean configuration: %s", got)
	}
}

func TestVMImport(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	for id, want := range map[string]string{
		"vm:192.0.2.7/notes-stow": "",
		"vm:192.0.2.7/notes":      "want <host>/<short>-stow",
		"vm:-o/notes-stow":        "want <host>/<short>-stow",
	} {
		resp := h.importState(id)
		if got := errorsOf(resp.Diagnostics); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%s: %s", id, got)
		}
	}
	// An imported VM's first apply: the configuration's own key, its inputs given to the re-run.
	f.retired = true
	resp := h.importState("vm:192.0.2.7/notes-stow")
	state := resp.ImportedResources[0].State
	if r := h.read(state); errorsOf(r.Diagnostics) != "" || len(f.ops()) != 0 {
		t.Fatalf("an imported state is read before its first apply: %s %q", errorsOf(r.Diagnostics), f.ops())
	}
	bare := fill(h.typ, map[string]tftypes.Value{"vm": h.block("vm", map[string]tftypes.Value{
		"host": str("192.0.2.7"), "user": str("ops"), "version": str("1.1.0"), "short_name": str("notes")}),
		"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b"})})
	if got := errorsOf(h.update(state, bare).Diagnostics); !strings.Contains(got, "known_hosts_line is required to install") {
		t.Errorf("an imported state's apply without a key: %s", got)
	}
	cfg := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"known_hosts_line": str(ownLine)}),
		"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b"})})
	a := h.update(state, cfg)
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if in := f.callsOf("install"); len(in) != 1 || !slices.Contains(in[0].argv, "ADMIN_EMAIL=a@b") {
		t.Errorf("ops %q", f.ops())
	}
	if vmAttr(t, h, a.NewState, "version") != "1.1.0" {
		t.Errorf("state %v", h.attrs(a.NewState))
	}
}

// TestVMFirstBootWaits: a boot unit cut by the reboot it scheduled, or a status saying one is
// pending, is waited out: the release read is the one the VM answers from after it.
func TestVMFirstBootWaits(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	// The old OS answers twice, its boot unit cut by the reboot into the new one.
	f.then("describe", reply{stdout: describeOf("1.0.0", "")}, reply{stdout: describeOf("1.0.0", "")})
	f.then("boot", reply{exit: 255, stderr: "Connection closed by remote host"})
	if s := h.create(h.vmConfig("1.1.0", nil)); vmAttr(t, h, s, "version") != "1.1.0" {
		t.Errorf("state %v", h.attrs(s))
	}
	h2, f2 := newVMHarness(t)
	f2.then("describe", reply{stdout: describeOf("1.0.0", "")}, reply{stdout: describeOf("1.0.0", "")})
	f2.then("status", reply{stdout: vmStatusJSON("1.0.0", "boot-1", `,"reboot_pending":true`)})
	if s := h2.create(h2.vmConfig("1.1.0", nil)); vmAttr(t, h2, s, "version") != "1.1.0" {
		t.Errorf("state %v ops %q", h2.attrs(s), f2.ops())
	}
	// A second describe failing for another reason than ssh is an error at once.
	h3, f3 := newVMHarness(t)
	f3.then("describe", reply{stdout: vmDescribe}, reply{exit: 1, stderr: `Error: unknown command "describe"`})
	cfg := h3.vmConfig("1.1.0", map[string]tftypes.Value{"timeouts": h3.block("timeouts", map[string]tftypes.Value{"create": str("10s")})})
	start := time.Now()
	a := h3.apply(nil, h3.plan(nil, cfg).PlannedState, cfg)
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "unknown command") || time.Since(start) > 5*time.Second || slices.Contains(f3.ops(), "install") {
		t.Errorf("a failing describe: %s (after %s)", got, time.Since(start))
	}
}

// TestVMRetireNotHeld: a retirement whose verb exits 0 while the VM still serves the one-time key
// (sshd's reload not taken) is a warning, the key accepted beside the VM's own; a VM without a
// boot id keeps it so.
func TestVMRetireNotHeld(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.retireNoop = true
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "", "")})
	config := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, config).PlannedState, config)
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if !strings.Contains(diagText(a.Diagnostics), "was not retired") || !strings.Contains(diagText(a.Diagnostics), "its six polls") || vmAttr(t, h, a.NewState, "seed_boot_id") != unreadBoot {
		t.Errorf("warning %s seed_boot_id %s", diagText(a.Diagnostics), vmAttr(t, h, a.NewState, "seed_boot_id"))
	}
	f.reset()
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")}) // the same boot, its id read now
	r := h.read(a.NewState)
	if errorsOf(r.Diagnostics) != "" || vmAttr(t, h, r.NewState, "seed_boot_id") != unreadBoot {
		t.Fatalf("a read under both keys: %s, seed_boot_id %s", errorsOf(r.Diagnostics), vmAttr(t, h, r.NewState, "seed_boot_id"))
	}
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "", "")})
	// Dropping the line the one-time key is accepted by is a plan error while it is served.
	noLine := fill(h.typ, map[string]tftypes.Value{"vm": h.block("vm", map[string]tftypes.Value{
		"host": str("192.0.2.7"), "user": str("ops"), "version": str("1.1.0"), "short_name": str("notes")}),
		"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b"})})
	if got := errorsOf(h.plan(a.NewState, noLine).Diagnostics); !strings.Contains(got, "known_hosts_line is still needed") {
		t.Errorf("dropping known_hosts_line: %s", got)
	}
	// A release change on a VM reporting no boot id is refused before it runs.
	f.reset()
	a2 := h.update(a.NewState, h.vmConfig("1.2.0", nil))
	if got := errorsOf(a2.Diagnostics); !strings.Contains(got, "no boot_id") || len(f.callsOf("upgrade")) != 0 {
		t.Errorf("no boot id: %s %q", got, f.ops())
	}
}

// TestVMUpgradeReadsTheOwnKey: a create that could not read the VM's own key leaves it to the
// update, which reads it before a release change and follows the reboot under it; one that
// cannot read it refuses the change before it runs.
func TestVMUpgradeReadsTheOwnKey(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.then("retire", reply{exit: 1, stderr: "sudo: a password is required"})
	f.then("hostkey", reply{exit: 1, stderr: "cat: permission denied"})
	config := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, config).PlannedState, config)
	if d := errorsOf(a.Diagnostics); d != "" || vmAttr(t, h, a.NewState, "host_key_line") != "<null>" {
		t.Fatalf("%s %s", d, vmAttr(t, h, a.NewState, "host_key_line"))
	}
	state := a.NewState
	// Another host key while no own key is recorded: a read accepts state's known_hosts_line
	// alone, which an apply that does not read saves; no import.
	f.set("status", reply{exit: 255, stderr: "Host key verification failed."})
	if got := errorsOf(h.read(state).Diagnostics); !strings.Contains(got, "state's known_hosts_line alone") ||
		!strings.Contains(got, "tofu apply -refresh=false`, which saves") || strings.Contains(got, "tofu import") {
		t.Errorf("another key with no own key recorded: %q", got)
	}
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	// The key still cannot be read: the upgrade is refused before it runs.
	f.reset()
	f.set("retire", reply{exit: 1, stderr: "sudo: a password is required"})
	f.set("hostkey", reply{exit: 1, stderr: "cat: permission denied"})
	if got := errorsOf(h.update(state, h.vmConfig("1.2.0", nil)).Diagnostics); !strings.Contains(got, "The VM's own host key is not known") || len(f.callsOf("upgrade")) != 0 {
		t.Errorf("no own key: %s %q", got, f.ops())
	}
	// Read now: the reboot retires the one-time key, and the reads after it go under the own key.
	f.reset()
	f.set("hostkey", reply{stdout: "ecdsa-sha2-nistp384 " + ownKey + "\n"})
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	up := h.update(state, h.vmConfig("1.2.0", nil))
	if d := errorsOf(up.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if vmAttr(t, h, up.NewState, "host_key_line") != ownLine || vmAttr(t, h, up.NewState, "version") != "1.2.0" {
		t.Errorf("state %v", h.attrs(up.NewState))
	}
	// An upgrade that falls back keeps the key it read: the reads after the reboot need it.
	h2, f2 := newVMHarness(t)
	f2.then("retire", reply{exit: 1, stderr: "sudo: a password is required"})
	f2.then("hostkey", reply{exit: 1, stderr: "cat: permission denied"})
	a = h2.apply(nil, h2.plan(nil, config).PlannedState, config)
	f2.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f2.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-2", `,"fallback":true,"failed_boot":{"release":{"version":"1.2.0","revision":1},"at":"t","reason":"not ready"}`)})
	f2.set("events", fellBack("not ready", "boot-2"))
	fb := h2.update(a.NewState, h2.vmConfig("1.2.0", nil))
	if got := errorsOf(fb.Diagnostics); !strings.Contains(got, "not ready") || vmAttr(t, h2, fb.NewState, "host_key_line") != ownLine {
		t.Errorf("a fallback: %s, host_key_line %s", got, vmAttr(t, h2, fb.NewState, "host_key_line"))
	}
}

// TestVMUpdateLearnsTheKey: an update that reads the VM's own key for the first time retires the
// one-time key as a create does; when that fails, every state the update saves accepts both keys.
func TestVMUpdateLearnsTheKey(t *testing.T) {
	t.Parallel()
	noKey := func(t *testing.T) (*harness, *vmFake, *tfprotov6.DynamicValue) {
		h, f := newVMHarness(t)
		f.then("retire", reply{exit: 1, stderr: "sudo: a password is required"})
		f.then("hostkey", reply{exit: 1, stderr: "cat: permission denied"})
		cfg := h.vmConfig("1.1.0", nil)
		a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
		if d := errorsOf(a.Diagnostics); d != "" {
			t.Fatal(d)
		}
		f.reset()
		return h, f, a.NewState
	}
	// A re-run alone: the key read, the one-time key retired, the VM's own alone accepted after.
	h, f, state := noKey(t)
	a := h.update(state, h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})}))
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	if !slices.Contains(f.ops(), "retire") || vmAttr(t, h, a.NewState, "host_key_line") != ownLine || vmAttr(t, h, a.NewState, "seed_boot_id") != "<null>" {
		t.Errorf("ops %q vm %v", f.ops(), h.attrs(a.NewState)["vm"])
	}
	f.reset()
	if r := h.read(a.NewState); errorsOf(r.Diagnostics) != "" {
		t.Errorf("a read after: %s", errorsOf(r.Diagnostics))
	}
	// The retirement does not hold: the re-run's state accepts both keys, so the next read works.
	h, f, state = noKey(t)
	f.retireNoop = true
	a = h.update(state, h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})}))
	if d := errorsOf(a.Diagnostics); d != "" || vmAttr(t, h, a.NewState, "seed_boot_id") != "boot-1" {
		t.Fatalf("%s seed_boot_id %s", d, vmAttr(t, h, a.NewState, "seed_boot_id"))
	}
	if r := h.read(a.NewState); errorsOf(r.Diagnostics) != "" {
		t.Errorf("a read under both keys: %s", errorsOf(r.Diagnostics))
	}
	// The same, then an upgrade that fails before its reboot: the re-run's saved state accepts both.
	h, f, state = noKey(t)
	f.retireNoop = true
	f.set("upgrade", reply{exit: 1, stderr: "1.2.0 is not in the mirror"})
	a = h.update(state, h.vmConfig("1.2.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})}))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "not in the mirror") || vmAttr(t, h, a.NewState, "seed_boot_id") != "boot-1" {
		t.Fatalf("%s seed_boot_id %s", got, vmAttr(t, h, a.NewState, "seed_boot_id"))
	}
	if r := h.read(a.NewState); errorsOf(r.Diagnostics) != "" {
		t.Errorf("a read after the failed upgrade: %s", errorsOf(r.Diagnostics))
	}
}

// TestVMUpgradeNothing: an upgrade with nothing to do makes no reboot: the one-time key a failed
// retirement left accepted stays accepted.
func TestVMUpgradeNothing(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.retireNoop = true
	cfg := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if vmAttr(t, h, a.NewState, "seed_boot_id") != "boot-1" {
		t.Fatalf("seed_boot_id %s", vmAttr(t, h, a.NewState, "seed_boot_id"))
	}
	f.reset()
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-1", "")})
	f.set("upgrade", reply{stdout: `{"format":1,"result":"nothing","release":{"version":"1.2.0","revision":1}}`})
	up := h.update(a.NewState, h.vmConfig("1.2.0", nil))
	if d := errorsOf(up.Diagnostics); d != "" || vmAttr(t, h, up.NewState, "seed_boot_id") != "boot-1" || !strings.Contains(diagText(up.Diagnostics), "still not retired") {
		t.Errorf("%s seed_boot_id %s", diagText(up.Diagnostics), vmAttr(t, h, up.NewState, "seed_boot_id"))
	}
	// The retirement holds this time: no reboot needed.
	f.retireNoop = false
	f.reset()
	f.then("status", reply{stdout: vmStatusJSON("1.2.0", "boot-1", "")})
	f.set("status", reply{stdout: vmStatusJSON("1.3.0", "boot-1", "")})
	f.set("upgrade", reply{stdout: `{"format":1,"result":"nothing","release":{"version":"1.3.0","revision":1}}`})
	up = h.update(up.NewState, h.vmConfig("1.3.0", nil))
	if d := errorsOf(up.Diagnostics); d != "" || vmAttr(t, h, up.NewState, "seed_boot_id") != "<null>" || !slices.Contains(f.ops(), "retire") {
		t.Errorf("%s seed_boot_id %s ops %q", d, vmAttr(t, h, up.NewState, "seed_boot_id"), f.ops())
	}
}

// TestVMShortNameChange: short_name is first-install only: the VM's installer is its seed's.
func TestVMShortNameChange(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	other := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"short_name": str("nt")}),
		"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b"})})
	if got := errorsOf(h.plan(state, other).Diagnostics); !strings.Contains(got, "short_name is first-install only") {
		t.Errorf("got %s", got)
	}
	// Unknown at plan time (a replaced seed's): refused at apply, before anything runs.
	unknownShort := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.2.0", map[string]tftypes.Value{"short_name": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)}),
		"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b"})})
	p := h.plan(state, unknownShort)
	if d := errorsOf(p.Diagnostics); d != "" {
		t.Fatal(d)
	}
	f.reset()
	newShort := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.2.0", map[string]tftypes.Value{"short_name": str("nt")}),
		"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b"})})
	a := h.apply(state, p.PlannedState, newShort)
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "short_name is first-install only") || len(f.ops()) != 0 {
		t.Errorf("at apply: %s ops %q", got, f.ops())
	}
	// An imported state's short name is its import ID's.
	resp := h.importState("vm:192.0.2.7/notes-stow")
	if got := errorsOf(h.plan(resp.ImportedResources[0].State, other).Diagnostics); !strings.Contains(got, "short_name is first-install only") || !strings.Contains(got, "give known_hosts_line the VM's own key") || !strings.Contains(got, "reboot the VM first") {
		t.Errorf("an imported state: %s", got)
	}
	// The import route it names: a channel in the configuration is no refusal there.
	withChannel := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"channel": str("stable"), "known_hosts_line": str(ownLine)})})
	if got := errorsOf(h.plan(resp.ImportedResources[0].State, withChannel).Diagnostics); got != "" {
		t.Errorf("an imported state with channel: %s", got)
	}
	// Its first apply compares it with the channel the VM follows, before anything runs.
	f.reset()
	f.retired = true
	beta := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"channel": str("beta"), "known_hosts_line": str(ownLine)})})
	imp := resp.ImportedResources[0].State
	if got := errorsOf(h.apply(imp, h.plan(imp, beta).PlannedState, beta).Diagnostics); !strings.Contains(got, "channel is not the VM's") || slices.Contains(f.ops(), "install") || slices.Contains(f.ops(), "hostkey") || slices.Contains(f.ops(), "retire") {
		t.Errorf("an imported state's wrong channel: %s %q", got, f.ops())
	}
	if a := h.apply(imp, h.plan(imp, withChannel).PlannedState, withChannel); errorsOf(a.Diagnostics) != "" {
		t.Errorf("an imported state's own channel: %s", errorsOf(a.Diagnostics))
	}
}

// TestVMNoBootIDRefusesFirst: a release change on a VM reporting no boot id is refused before
// anything runs, the re-run of the same apply included.
func TestVMNoBootIDRefusesFirst(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	f.reset()
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "", "")})
	a := h.update(state, h.vmConfig("1.2.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})}))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "no boot_id") || slices.Contains(f.ops(), "install") || slices.Contains(f.ops(), "upgrade") {
		t.Errorf("%s ops %q", got, f.ops())
	}
	// No event journal: the gate's verdict could not be read, so nothing runs either.
	f.reset()
	f.set("status", reply{stdout: strings.Replace(vmStatusJSON("1.1.0", "boot-1", ""), `"events":0`, `"events":null,"events_error":"the event journal cannot be read: permission denied"`, 1)})
	a = h.update(state, h.vmConfig("1.2.0", nil))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "no event journal") || !strings.Contains(got, "permission denied") || slices.Contains(f.ops(), "upgrade") {
		t.Errorf("%s ops %q", got, f.ops())
	}
	f.set("status", reply{stdout: strings.Replace(vmStatusJSON("1.1.0", "boot-1", ""), `"events":0`, `"events":null`, 1)})
	a = h.update(state, h.vmConfig("1.2.0", nil))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "no events_error either") {
		t.Errorf("no events_error: %s", got)
	}
}

// TestImportFirstApplyIsConsistent: a Docker install's import and first apply, held to
// OpenTofu's rule: the registry it records is planned unknown.
func TestImportFirstApplyIsConsistent(t *testing.T) {
	t.Parallel()
	h := newHarness(t, nil)
	state := h.importState("app.example:/srv/notes/notes-stow").ImportedResources[0].State
	a := h.update(state, h.dockerConfig(map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@example.com"})}))
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
}

// TestImportFirstApplyRecordsTheRegistryCA: an imported state's first apply records the
// registry CA the install keeps, planned unknown, on every target, a provider given a CA.
func TestImportFirstApplyRecordsTheRegistryCA(t *testing.T) {
	t.Parallel()
	ca := "-----BEGIN CERTIFICATE-----\nA\n"
	withCA := map[string]tftypes.Value{"registry_ca": str(ca)}
	check := func(t *testing.T, h *harness, a *tfprotov6.ApplyResourceChangeResponse) {
		t.Helper()
		if d := errorsOf(a.Diagnostics); d != "" {
			t.Fatal(d)
		}
		if got := asString(t, h.attrs(a.NewState)["registry_ca_digest"]); got != caDigest(ca) {
			t.Errorf("registry_ca_digest %q, want %q", got, caDigest(ca))
		}
	}
	t.Run("docker", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, withCA)
		h.fake.set("status", reply{stdout: `{"format":1,"name":"notes","installed":{"version":"1.2.0","revision":1,"installer":"` + image + `"},"channel":"stable","inputs":[],"registry_ca":"` + caDigest(ca) + `"}`})
		state := h.importState("app.example:/srv/notes/notes-stow").ImportedResources[0].State
		check(t, h, h.update(state, h.dockerConfig(map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@example.com"})})))
	})
	t.Run("kubernetes", func(t *testing.T) {
		t.Parallel()
		h := k8sHarness(t, withCA)
		state := h.importState("kubernetes:prod/notes").ImportedResources[0].State
		check(t, h, h.update(state, h.k8sConfig(map[string]tftypes.Value{"kubernetes": h.block("kubernetes", map[string]tftypes.Value{"namespace": str("prod")}),
			"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@example.com"})})))
	})
	t.Run("vm", func(t *testing.T) {
		t.Parallel()
		h, f := newVMHarness(t)
		cfg := h.dv(h.ptyp, fill(h.ptyp, withCA))
		if resp, err := h.srv.ConfigureProvider(context.Background(), &tfprotov6.ConfigureProviderRequest{Config: &cfg}); err != nil || len(resp.Diagnostics) > 0 {
			t.Fatalf("configure: %v %s", err, diagText(resp.Diagnostics))
		}
		f.retired = true
		resp := h.importState("vm:192.0.2.7/notes-stow")
		check(t, h, h.update(resp.ImportedResources[0].State, h.vmConfig("1.1.0", map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"known_hosts_line": str(ownLine)})})))
	})
}

// TestVMUnreadSeedAfterReboot: a one-time key left accepted with no boot id is retired by the
// reboot an upgrade made, even when that upgrade falls back.
func TestVMUnreadSeedAfterReboot(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.retireNoop = true
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "", "")}, reply{stdout: vmStatusJSON("1.1.0", "", "")})
	cfg := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if vmAttr(t, h, a.NewState, "seed_boot_id") != unreadBoot {
		t.Fatalf("seed_boot_id %s", vmAttr(t, h, a.NewState, "seed_boot_id"))
	}
	f.reset()
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-2", `,"fallback":true,"failed_boot":{"release":{"version":"1.2.0","revision":1},"at":"t","reason":"not ready"}`)})
	f.set("events", fellBack("not ready", "boot-2"))
	up := h.apply(a.NewState, h.plan(a.NewState, h.vmConfig("1.2.0", nil)).PlannedState, h.vmConfig("1.2.0", nil))
	if got := errorsOf(up.Diagnostics); !strings.Contains(got, "not ready") || vmAttr(t, h, up.NewState, "seed_boot_id") != "<null>" {
		t.Errorf("%s seed_boot_id %s", got, vmAttr(t, h, up.NewState, "seed_boot_id"))
	}
}

// TestVMKeySavedFirst: an update that learns the VM's own key saves it before anything can fail:
// its retirement means the VM no longer serves the key state accepted.
func TestVMKeySavedFirst(t *testing.T) {
	t.Parallel()
	noKey := func(t *testing.T) (*harness, *vmFake, *tfprotov6.DynamicValue) {
		h, f := newVMHarness(t)
		f.then("retire", reply{exit: 1, stderr: "sudo: a password is required"})
		f.then("hostkey", reply{exit: 1, stderr: "cat: permission denied"})
		cfg := h.vmConfig("1.1.0", nil)
		a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
		f.reset()
		return h, f, a.NewState
	}
	// The upgrade fails after the key was learnt: state holds it, and the next read works.
	h, f, state := noKey(t)
	f.set("upgrade", reply{exit: 1, stderr: "1.2.0 is not in the mirror"})
	a := h.apply(state, h.plan(state, h.vmConfig("1.2.0", nil)).PlannedState, h.vmConfig("1.2.0", nil))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "not in the mirror") || vmAttr(t, h, a.NewState, "host_key_line") != ownLine {
		t.Fatalf("%s host_key_line %s", got, vmAttr(t, h, a.NewState, "host_key_line"))
	}
	if r := h.read(a.NewState); errorsOf(r.Diagnostics) != "" {
		t.Errorf("a read after: %s", errorsOf(r.Diagnostics))
	}
	// A refusal that needs no change comes before the key is learnt: nothing runs on the VM.
	h, f, state = noKey(t)
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "", "")})
	a = h.apply(state, h.plan(state, h.vmConfig("1.2.0", nil)).PlannedState, h.vmConfig("1.2.0", nil))
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "no boot_id") || slices.Contains(f.ops(), "retire") || slices.Contains(f.ops(), "hostkey") {
		t.Errorf("%s ops %q", got, f.ops())
	}
}

// TestVMRetireTriedAgain: a retirement a create could not make is tried again by the next update
// that changes no release (a re-run here), and its success saved.
func TestVMRetireTriedAgain(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.retireNoop = true
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "", "")}, reply{stdout: vmStatusJSON("1.1.0", "", "")})
	cfg := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if vmAttr(t, h, a.NewState, "seed_boot_id") != unreadBoot {
		t.Fatalf("seed_boot_id %s", vmAttr(t, h, a.NewState, "seed_boot_id"))
	}
	f.reset()
	f.retireNoop = false
	up := h.update(a.NewState, h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})}))
	if d := errorsOf(up.Diagnostics); d != "" || !slices.Contains(f.ops(), "retire") || vmAttr(t, h, up.NewState, "seed_boot_id") != "<null>" {
		t.Errorf("%s ops %q seed_boot_id %s", d, f.ops(), vmAttr(t, h, up.NewState, "seed_boot_id"))
	}
	f.reset()
	h.read(up.NewState)
	if c := f.lastConn(); len(c.AlsoKnownHostsLines) != 0 {
		t.Errorf("the one-time key is still accepted %+v", c)
	}
}

// TestVMImportedSavesItsConnection: an imported state's first apply that fails after the key was
// learnt saves the configuration's connection with it, so the next refresh reaches the VM.
func TestVMImportedSavesItsConnection(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]func(*vmFake){
		"the upgrade fails": func(f *vmFake) { f.set("upgrade", reply{exit: 1, stderr: "1.2.0 is not in the mirror"}) },
		"the upgrade falls back": func(f *vmFake) {
			f.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
			f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-2", `,"fallback":true,"failed_boot":{"release":{"version":"1.2.0","revision":1},"at":"t","reason":"not ready"}`)})
			f.set("events", fellBack("not ready", "boot-2"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, f := newVMHarness(t)
			resp := h.importState("vm:192.0.2.7/notes-stow")
			state := resp.ImportedResources[0].State
			setup(f)
			cfg := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.2.0", map[string]tftypes.Value{"port": num(2222)})})
			a := h.apply(state, h.plan(state, cfg).PlannedState, cfg)
			if errorsOf(a.Diagnostics) == "" {
				t.Fatal("no error")
			}
			if vmAttr(t, h, a.NewState, "user") != "ops" || vmAttr(t, h, a.NewState, "host_key_line") != ownLine {
				t.Errorf("state %v", h.attrs(a.NewState)["vm"])
			}
			f.reset()
			if r := h.read(a.NewState); errorsOf(r.Diagnostics) != "" {
				t.Fatalf("a read after: %s", errorsOf(r.Diagnostics))
			}
			if c := f.lastConn(); c.Port != 2222 || c.User != "ops" {
				t.Errorf("connection %+v", c)
			}
		})
	}
}

// TestVMRetireRetry: an update tries a failed retirement again only when nothing else retires the
// key: a later boot did (no SSH), a release change's reboot will (none); a re-run alone tries, and
// says when it fails again.
func TestVMRetireRetry(t *testing.T) {
	t.Parallel()
	withSeed := func(t *testing.T) (*harness, *vmFake, *tfprotov6.DynamicValue) {
		h, f := newVMHarness(t)
		f.retireNoop = true
		cfg := h.vmConfig("1.1.0", nil)
		a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
		if vmAttr(t, h, a.NewState, "seed_boot_id") != "boot-1" {
			t.Fatalf("seed_boot_id %s", vmAttr(t, h, a.NewState, "seed_boot_id"))
		}
		f.reset()
		return h, f, a.NewState
	}
	rerun := func(h *harness) tftypes.Value {
		return h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})})
	}
	// A re-run alone, the retirement failing again: a warning, the key still accepted.
	h, f, state := withSeed(t)
	a := h.update(state, rerun(h))
	if d := errorsOf(a.Diagnostics); d != "" || !slices.Contains(f.ops(), "retire") || !strings.Contains(diagText(a.Diagnostics), "still not retired") || vmAttr(t, h, a.NewState, "seed_boot_id") != "boot-1" {
		t.Errorf("%s seed_boot_id %s", diagText(a.Diagnostics), vmAttr(t, h, a.NewState, "seed_boot_id"))
	}
	// A later boot already retired it: cleared without a retirement run.
	h, f, state = withSeed(t)
	f.retired = true
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-2", "")})
	a = h.update(state, rerun(h))
	if d := errorsOf(a.Diagnostics); d != "" || slices.Contains(f.ops(), "retire") || vmAttr(t, h, a.NewState, "seed_boot_id") != "<null>" {
		t.Errorf("%s ops %q seed_boot_id %s", d, f.ops(), vmAttr(t, h, a.NewState, "seed_boot_id"))
	}
	// A release change: its reboot retires it, no retirement run.
	h, f, state = withSeed(t)
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	a = h.update(state, h.vmConfig("1.2.0", nil))
	if d := errorsOf(a.Diagnostics); d != "" || slices.Contains(f.ops(), "retire") || vmAttr(t, h, a.NewState, "seed_boot_id") != "<null>" {
		t.Errorf("%s ops %q", d, f.ops())
	}
}

// TestVMNoUpgradeWithoutPlan: a VM that runs another release than state says (a refresh skipped)
// is not upgraded by an apply whose plan does not change version.
func TestVMNoUpgradeWithoutPlan(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.set("describe", reply{stdout: describeOf("1.2.0", "")})
	f.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-1", "")})
	state := h.create(h.vmConfig("1.2.0", nil))
	f.reset()
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")}) // fell back since
	f.set("describe", reply{stdout: vmDescribe})
	a := h.update(state, h.vmConfig("1.2.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})}))
	if d := errorsOf(a.Diagnostics); d != "" || slices.Contains(f.ops(), "upgrade") {
		t.Errorf("%s ops %q", d, f.ops())
	}
	// The next refresh shows the release it runs, which the next plan changes back.
	if r := h.read(a.NewState); vmAttr(t, h, r.NewState, "version") != "1.1.0" {
		t.Errorf("read: version %s", vmAttr(t, h, r.NewState, "version"))
	}
}

// TestVMRetireCut: a retirement the resource's timeout cuts says so.
func TestVMRetireCut(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.set("retire", reply{stderr: hang})
	cfg := h.vmConfig("1.1.0", map[string]tftypes.Value{"timeouts": h.block("timeouts", map[string]tftypes.Value{"create": str("200ms")})})
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if got := diagText(a.Diagnostics); !strings.Contains(got, "cut when the timeout (the resource's timeouts block) ran out") {
		t.Errorf("got %s", got)
	}
}

// TestInconsistencies: the harness's check fires on what OpenTofu refuses: a known planned value
// applied otherwise, at the top or nested, and an unknown left in the applied state.
func TestInconsistencies(t *testing.T) {
	t.Parallel()
	h, _ := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	vals := h.attrs(state)
	with := func(name string, v tftypes.Value) *tfprotov6.DynamicValue {
		m := map[string]tftypes.Value{}
		for k, x := range vals {
			m[k] = x
		}
		m[name] = v
		d := h.dv(h.typ, tftypes.NewValue(h.typ, m))
		return &d
	}
	if got := h.inconsistencies(state, state, true); len(got) != 0 {
		t.Errorf("a state against itself: %q", got)
	}
	if got := h.inconsistencies(state, with("status", str("failed: x")), true); len(got) != 1 || !strings.Contains(got[0], `AttributeName("status") planned`) {
		t.Errorf("a top-level value: %q", got)
	}
	nested := h.vmBlock("1.1.0", map[string]tftypes.Value{"host_key_line": str("other"), "seed_boot_id": tftypes.NewValue(tftypes.String, nil)})
	if got := h.inconsistencies(state, with("vm", nested), true); len(got) == 0 || !strings.Contains(strings.Join(got, " "), `AttributeName("vm").AttributeName("host_key_line") planned`) {
		t.Errorf("a nested value: %q", got)
	}
	if got := h.inconsistencies(state, with("vm", tftypes.NewValue(h.typ.AttributeTypes["vm"], nil)), true); len(got) == 0 || !strings.Contains(strings.Join(got, " "), "absent") {
		t.Errorf("a block gone: %q", got)
	}
	// A planned block known in part: its known leaves are still held.
	partly := with("vm", h.vmBlock("1.1.0", map[string]tftypes.Value{"host_key_line": str(ownLine), "seed_boot_id": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)}))
	if got := h.inconsistencies(partly, with("vm", nested), true); len(got) == 0 || !strings.Contains(strings.Join(got, " "), "host_key_line") {
		t.Errorf("a known leaf of a partly known block: %q", got)
	}
	mapOf := func(m map[string]tftypes.Value) tftypes.Value {
		return tftypes.NewValue(tftypes.Map{ElementType: tftypes.String}, m)
	}
	planIn := with("inputs", mapOf(map[string]tftypes.Value{"A": tftypes.NewValue(tftypes.String, tftypes.UnknownValue)}))
	if got := h.inconsistencies(planIn, with("inputs", mapOf(map[string]tftypes.Value{"A": str("x"), "B": str("y")})), true); len(got) == 0 || !strings.Contains(strings.Join(got, " "), "planned 1 elements, then 2") {
		t.Errorf("a collection grown: %q", got)
	}
	if got := h.inconsistencies(state, with("status", tftypes.NewValue(tftypes.String, tftypes.UnknownValue)), true); len(got) == 0 || !strings.Contains(strings.Join(got, " "), "unknown value") {
		t.Errorf("an unknown applied: %q", got)
	}
}

// TestVMRetiredKeyDropped: once a followed reboot retired the one-time key, the rest of the
// update — the new release's describe and its re-run, which may carry secret inputs — goes over
// a connection that no longer accepts it.
func TestVMRetiredKeyDropped(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.retireNoop = true
	cfg := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if vmAttr(t, h, a.NewState, "seed_boot_id") != "boot-1" {
		t.Fatalf("seed_boot_id %s", vmAttr(t, h, a.NewState, "seed_boot_id"))
	}
	f.reset()
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	f.then("describe", reply{stdout: vmDescribe}, reply{stdout: describeOf("1.2.0", `{"key":"NEW_IN_12"}`)})
	up := h.update(a.NewState, h.vmConfig("1.2.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b", "NEW_IN_12": "x"})}))
	if d := errorsOf(up.Diagnostics); d != "" {
		t.Fatal(d)
	}
	after := slices.Index(f.ops(), "upgrade")
	for i, op := range f.ops() {
		if i > after && (op == "describe" || op == "install") && len(f.callConns[i].AlsoKnownHostsLines) != 0 {
			t.Errorf("%s after the reboot over %+v", op, f.callConns[i])
		}
	}
}

// TestVMOneRetryPerApply: a retirement that failed in the update's key step is not tried again by
// an upgrade with nothing to do in the same apply.
func TestVMOneRetryPerApply(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.then("retire", reply{exit: 1, stderr: "sudo: a password is required"})
	f.then("hostkey", reply{exit: 1, stderr: "cat: permission denied"})
	cfg := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	f.reset()
	f.retireNoop = true
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-1", "")})
	f.set("upgrade", reply{stdout: `{"format":1,"result":"nothing","release":{"version":"1.2.0","revision":1}}`})
	up := h.update(a.NewState, h.vmConfig("1.2.0", nil))
	retires := 0
	for _, op := range f.ops() {
		if op == "retire" {
			retires++
		}
	}
	if d := errorsOf(up.Diagnostics); d != "" || retires != 1 || strings.Count(diagText(up.Diagnostics), "not retired") != 1 {
		t.Errorf("%s retires %d", diagText(up.Diagnostics), retires)
	}
}

// TestVMRetiredKeyDroppedNoReboot: a retirement an upgrade with nothing to do makes drops the
// one-time key from the connection before the new release's describe and re-run.
func TestVMRetiredKeyDroppedNoReboot(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.retireNoop = true
	cfg := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	f.reset()
	f.retireNoop = false
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-1", "")})
	f.set("upgrade", reply{stdout: `{"format":1,"result":"nothing","release":{"version":"1.2.0","revision":1}}`})
	f.then("describe", reply{stdout: vmDescribe}, reply{stdout: describeOf("1.2.0", `{"key":"NEW_IN_12"}`)})
	// The key step leaves the retirement to the release change: release() makes it.
	up := h.update(a.NewState, h.vmConfig("1.2.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b", "NEW_IN_12": "x"})}))
	if d := errorsOf(up.Diagnostics); d != "" || vmAttr(t, h, up.NewState, "seed_boot_id") != "<null>" {
		t.Fatalf("%s seed_boot_id %s", d, vmAttr(t, h, up.NewState, "seed_boot_id"))
	}
	retired := slices.Index(f.ops(), "retire")
	for i, op := range f.ops() {
		if i > retired && (op == "describe" || op == "install") && len(f.callConns[i].AlsoKnownHostsLines) != 0 {
			t.Errorf("%s after the retirement over %+v", op, f.callConns[i])
		}
	}
}

// TestBreachesSet: a set planned in part may shrink (its unknown elements coalescing) but never
// grow, and each element planned wholly known is in it; a list's elements are held one by one.
func TestBreachesSet(t *testing.T) {
	t.Parallel()
	typ := tftypes.Object{AttributeTypes: map[string]tftypes.Type{"s": tftypes.Set{ElementType: tftypes.String}, "l": tftypes.List{ElementType: tftypes.String}}}
	obj := func(s, l []tftypes.Value) tftypes.Value {
		return tftypes.NewValue(typ, map[string]tftypes.Value{
			"s": tftypes.NewValue(tftypes.Set{ElementType: tftypes.String}, s),
			"l": tftypes.NewValue(tftypes.List{ElementType: tftypes.String}, l),
		})
	}
	unknown := tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
	list := []tftypes.Value{str("a"), str("x")}
	planned := obj([]tftypes.Value{str("a"), unknown}, []tftypes.Value{str("a"), unknown})
	for name, c := range map[string]struct {
		s    []tftypes.Value
		l    []tftypes.Value
		want string
	}{
		"the known element and another":  {[]tftypes.Value{str("a"), str("c")}, list, ""},
		"coalesced to the known element": {[]tftypes.Value{str("a")}, list, ""},
		"the known element gone":         {[]tftypes.Value{str("b"), str("c")}, list, "does not correlate"},
		"grown":                          {[]tftypes.Value{str("a"), str("b"), str("c")}, list, "planned 2 elements, then 3"},
		"a list's known element changed": {[]tftypes.Value{str("a")}, []tftypes.Value{str("z"), str("x")}, "ElementKeyInt(0)"},
		"an element not planned":         {[]tftypes.Value{str("a"), str("b")}, list, ""},
	} {
		got := strings.Join(breaches(planned, obj(c.s, c.l), true), " ")
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// TestApplyBreaches: an apply that fails still returns a wholly known state, and a destroy that
// succeeds returns none.
func TestApplyBreaches(t *testing.T) {
	t.Parallel()
	h, _ := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	vals := h.attrs(state)
	vals["status"] = tftypes.NewValue(tftypes.String, tftypes.UnknownValue)
	withUnknown := h.dv(h.typ, tftypes.NewValue(h.typ, vals))
	if got := h.applyBreaches(state, &withUnknown, false); len(got) != 1 || !strings.Contains(got[0], "unknown value") {
		t.Errorf("an unknown on an error path: %q", got)
	}
	null := h.dv(h.typ, tftypes.NewValue(h.typ, nil))
	if got := h.applyBreaches(&null, state, true); len(got) == 0 {
		t.Error("a destroy returning a state passes")
	}
	if got := h.applyBreaches(&null, &null, true); len(got) != 0 {
		t.Errorf("a destroy returning none: %q", got)
	}
	if got := h.applyBreaches(state, nil, true); len(got) == 0 {
		t.Error("an update succeeding with no state passes")
	}
	if got := h.applyBreaches(state, &null, true); len(got) != 1 || !strings.Contains(got[0], "succeeded with no state") {
		t.Errorf("an update succeeding with a null state: %q", got)
	}
	// A set's element known in part correlates by its known part.
	et := tftypes.Object{AttributeTypes: map[string]tftypes.Type{"x": tftypes.String, "y": tftypes.String}}
	st := tftypes.Set{ElementType: et}
	el := func(x, y tftypes.Value) tftypes.Value {
		return tftypes.NewValue(et, map[string]tftypes.Value{"x": x, "y": y})
	}
	planned := tftypes.NewValue(st, []tftypes.Value{el(str("1"), tftypes.NewValue(tftypes.String, tftypes.UnknownValue))})
	if got := breaches(planned, tftypes.NewValue(st, []tftypes.Value{el(str("2"), str("3"))}), true); len(got) == 0 {
		t.Error("a set element whose known part changed passes")
	}
	if got := breaches(planned, tftypes.NewValue(st, []tftypes.Value{el(str("1"), str("3"))}), true); len(got) != 0 {
		t.Errorf("a set element whose unknown part was filled: %q", got)
	}
	// Each planned element matched, one applied element matching none.
	two := tftypes.NewValue(st, []tftypes.Value{el(str("1"), tftypes.NewValue(tftypes.String, tftypes.UnknownValue)), el(str("1"), str("9"))})
	if got := breaches(two, tftypes.NewValue(st, []tftypes.Value{el(str("1"), str("9")), el(str("2"), str("3"))}), true); len(got) != 1 || !strings.Contains(got[0], "was not planned") {
		t.Errorf("an applied element not planned: %q", got)
	}
	// The proposal OpenTofu makes: a computed attribute config leaves null takes prior's.
	cfg := h.vmConfig("1.1.0", nil)
	o := h.outers["vm"]
	prop := h.proposedNew(o.schema, h.out("vm", h.value(state)), h.out("vm", cfg))
	var pa map[string]tftypes.Value
	_ = prop.As(&pa)
	if !pa["id"].Equal(str("192.0.2.7/notes-stow")) || !pa["host_key_line"].Equal(str(ownLine)) || !pa["inputs"].Equal(strMap(map[string]string{"ADMIN_EMAIL": "a@b"})) {
		t.Errorf("proposed %v", prop)
	}
}

// TestApplyRevalidates: an apply validates and plans its configuration again, as OpenTofu does
// once every value is known: a refusal there stops it, and the warnings of both reach the apply.
func TestApplyRevalidates(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	planned := h.plan(state, h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})})).PlannedState
	f.reset()
	bad := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"short_name": str("a/b")}),
		"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})})
	if got := errorsOf(h.apply(state, planned, bad).Diagnostics); !strings.Contains(got, "not an installer's short name") || len(f.ops()) != 0 {
		t.Errorf("an apply config refused by validation: %s %q", got, f.ops())
	}
	// A final plan's refusal keeps the validation's warnings.
	warnedBad := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"short_name": str("nt")}),
		"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"}), "secret_inputs_wo": strMap(map[string]string{"API_KEY": "k"})})
	if got := diagText(h.apply(state, planned, warnedBad).Diagnostics); !strings.Contains(got, "first-install only") || !strings.Contains(got, "secret_inputs_wo_version is not set") {
		t.Errorf("a final plan's refusal: %s", got)
	}
	warned := h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"}),
		"secret_inputs_wo": strMap(map[string]string{"API_KEY": "k"})})
	a := h.apply(state, h.plan(state, warned).PlannedState, warned)
	if errorsOf(a.Diagnostics) != "" || !strings.Contains(diagText(a.Diagnostics), "secret_inputs_wo_version is not set") {
		t.Errorf("the validation's warning: %s", diagText(a.Diagnostics))
	}
}

// TestVMCreateChannel: a create whose channel is not the VM's is refused before the key is
// learnt, saving no state; a VM reporting no channel asks to leave it out.
func TestVMCreateChannel(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	cfg := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"channel": str("beta")})})
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, `Set channel to "stable"`) || slices.Contains(f.ops(), "hostkey") || h.attrs(a.NewState) != nil {
		t.Errorf("%s ops %q", got, f.ops())
	}
	ok := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"channel": str("stable")})})
	if s := h.create(ok); vmAttr(t, h, s, "channel") != "stable" {
		t.Errorf("state %v", h.attrs(s))
	}
	h2, f2 := newVMHarness(t)
	f2.set("status", reply{stdout: strings.Replace(vmStatusJSON("1.1.0", "boot-1", ""), `"channel":"stable",`, "", 1)})
	a = h2.apply(nil, h2.plan(nil, cfg).PlannedState, cfg)
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "reports no channel") || !strings.Contains(got, "Leave channel out") || slices.Contains(f2.ops(), "hostkey") || h2.attrs(a.NewState) != nil {
		t.Errorf("no channel: %s ops %q", got, f2.ops())
	}
	// The same on an imported state's first apply, before anything runs.
	h3, f3 := newVMHarness(t)
	f3.retired = true
	f3.set("status", reply{stdout: strings.Replace(vmStatusJSON("1.1.0", "boot-1", ""), `"channel":"stable",`, "", 1)})
	resp := h3.importState("vm:192.0.2.7/notes-stow")
	imp := resp.ImportedResources[0].State
	icfg := fill(h3.typ, map[string]tftypes.Value{"vm": h3.vmBlock("1.1.0", map[string]tftypes.Value{"channel": str("beta"), "known_hosts_line": str(ownLine)})})
	if got := errorsOf(h3.apply(imp, h3.plan(imp, icfg).PlannedState, icfg).Diagnostics); !strings.Contains(got, "reports no channel") || slices.Contains(f3.ops(), "hostkey") || slices.Contains(f3.ops(), "install") {
		t.Errorf("an imported state, no channel: %s ops %q", got, f3.ops())
	}
}

// TestVMRenamedInstaller: a VM whose shell does not find the installer state names (a release
// that renamed it, an import under a wrong name) fails its read with the route to take the install
// over; a program the installer runs missing (exit 127 too, the installer found) is no rename.
func TestVMRenamedInstaller(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	f.set("status", reply{exit: 127, stderr: "zsh:1: command not found: notes-stow"})
	f.set("probe", reply{exit: 1})
	if got := errorsOf(h.read(state).Diagnostics); !strings.Contains(got, "The VM has no notes-stow") || !strings.Contains(got, "tofu import") || !strings.Contains(got, "/usr/sbin/*-stow") {
		t.Errorf("got %s", got)
	}
	if p := f.callsOf("probe"); len(p) != 1 || p[0].argv[len(p[0].argv)-1] != "notes-stow" {
		t.Errorf("probe %q", p)
	}
	// tcsh gives a missing command exit 1: the probe tells it the same way.
	f.set("status", reply{exit: 1, stderr: "notes-stow: Command not found."})
	if got := errorsOf(h.read(state).Diagnostics); !strings.Contains(got, "The VM has no notes-stow") {
		t.Errorf("tcsh: %s", got)
	}
	// ssh's own failure is not looked into: no probe.
	f.reset()
	f.set("status", reply{exit: 255, stderr: "Connection refused"})
	if got := errorsOf(h.read(state).Diagnostics); strings.Contains(got, "The VM has no") || !strings.Contains(got, "Cannot reach the VM") || slices.Contains(f.ops(), "probe") {
		t.Errorf("ssh's failure: %s ops %q", got, f.ops())
	}
	// A probe that fails says so.
	f.set("status", reply{exit: 127, stderr: ""})
	f.set("probe", reply{exit: 255, stderr: "Connection closed"})
	if got := errorsOf(h.read(state).Diagnostics); !strings.Contains(got, "could not be checked") || strings.Contains(got, "tofu import") {
		t.Errorf("a failed probe: %s", got)
	}
	f.set("probe", reply{})
	f.set("status", reply{exit: 127, stderr: "sh: jq: not found"})
	if got := errorsOf(h.read(state).Diagnostics); strings.Contains(got, "tofu import") || !strings.Contains(got, "exit 127") {
		t.Errorf("another program missing: %s", got)
	}
	// An import under a wrong name: its first apply's read says so, before any key or install.
	h2, f2 := newVMHarness(t)
	f2.retired = true
	resp := h2.importState("vm:192.0.2.7/notse-stow")
	f2.set("status", reply{exit: 127, stderr: "sh: notse-stow: not found"})
	f2.set("probe", reply{exit: 1})
	cfg := fill(h2.typ, map[string]tftypes.Value{"vm": h2.vmBlock("1.1.0", map[string]tftypes.Value{"short_name": str("notse"), "known_hosts_line": str(ownLine)})})
	imp := resp.ImportedResources[0].State
	got := errorsOf(h2.apply(imp, h2.plan(imp, cfg).PlannedState, cfg).Diagnostics)
	if !strings.Contains(got, "The VM has no notse-stow") || !strings.Contains(got, "tofu import") || slices.Contains(f2.ops(), "hostkey") || slices.Contains(f2.ops(), "install") {
		t.Errorf("an import under a wrong name: %s ops %q", got, f2.ops())
	}
	// A create given another short name than the seed's: named so, nothing run after, no state.
	h3, f3 := newVMHarness(t)
	f3.set("describe", reply{exit: 127})
	f3.set("probe", reply{exit: 1})
	bad := fill(h3.typ, map[string]tftypes.Value{"vm": h3.vmBlock("1.1.0", map[string]tftypes.Value{"short_name": str("nt")})})
	a := h3.apply(nil, h3.plan(nil, bad).PlannedState, bad)
	got = errorsOf(a.Diagnostics)
	if !strings.Contains(got, "stowage_vm_seed's short_name") || strings.Contains(got, "made by Stowage before") || strings.Contains(got, "The VM's shell:") ||
		!slices.Equal(f3.ops(), []string{"describe", "probe"}) || h3.attrs(a.NewState) != nil {
		t.Errorf("a create with another short name: %s ops %q", got, f3.ops())
	}
	// A describe exiting 127 with the installer found: neither a rename nor an old installer.
	h4, f4 := newVMHarness(t)
	f4.set("describe", reply{exit: 127, stderr: "sh: jq: not found"})
	a = h4.apply(nil, h4.plan(nil, h4.vmConfig("1.1.0", nil)).PlannedState, h4.vmConfig("1.1.0", nil))
	if got := errorsOf(a.Diagnostics); strings.Contains(got, "made by Stowage before") || strings.Contains(got, "short_name") || !strings.Contains(got, "jq: not found") {
		t.Errorf("a describe exiting 127: %s", got)
	}
}

// TestMergeComputed: the proposal takes prior's computed values in single and list blocks and in
// nested attributes; config's own values stand.
func TestMergeComputed(t *testing.T) {
	t.Parallel()
	inner := &tfprotov6.SchemaBlock{Attributes: []*tfprotov6.SchemaAttribute{
		{Name: "c", Type: tftypes.String, Computed: true}, {Name: "o", Type: tftypes.String, Optional: true}}}
	it := tftypes.Object{AttributeTypes: map[string]tftypes.Type{"c": tftypes.String, "o": tftypes.String}}
	b := &tfprotov6.SchemaBlock{
		Attributes: []*tfprotov6.SchemaAttribute{{Name: "n", NestedType: &tfprotov6.SchemaObject{Nesting: tfprotov6.SchemaObjectNestingModeSingle, Attributes: inner.Attributes}}},
		BlockTypes: []*tfprotov6.SchemaNestedBlock{{TypeName: "l", Nesting: tfprotov6.SchemaNestedBlockNestingModeList, Block: inner}},
	}
	typ := tftypes.Object{AttributeTypes: map[string]tftypes.Type{"n": it, "l": tftypes.List{ElementType: it}}}
	el := func(c, o tftypes.Value) tftypes.Value {
		return tftypes.NewValue(it, map[string]tftypes.Value{"c": c, "o": o})
	}
	null := tftypes.NewValue(tftypes.String, nil)
	all := func(n tftypes.Value, l ...tftypes.Value) tftypes.Value {
		return tftypes.NewValue(typ, map[string]tftypes.Value{"n": n, "l": tftypes.NewValue(tftypes.List{ElementType: it}, l)})
	}
	prior := all(el(str("pn"), str("x")), el(str("p0"), str("a")), el(str("p1"), str("b")))
	config := all(el(null, str("y")), el(null, str("a")), el(null, str("b")), el(null, str("c")))
	want := all(el(str("pn"), str("y")), el(str("p0"), str("a")), el(str("p1"), str("b")), el(null, str("c")))
	if got, err := mergeComputed(b, prior, config); err != nil || !got.Equal(want) {
		t.Errorf("got %v %v\nwant %v", got, err, want)
	}
	set := &tfprotov6.SchemaBlock{BlockTypes: []*tfprotov6.SchemaNestedBlock{{TypeName: "l", Nesting: tfprotov6.SchemaNestedBlockNestingModeSet, Block: inner}}}
	if _, err := mergeComputed(set, prior, config); err == nil {
		t.Error("a set block is merged as if modelled")
	}
}

// TestVMFirstBootMissingCtl: a status that fails in the first-boot wait because the installer is
// missing stops the wait at once, as the short_name error.
func TestVMFirstBootMissingCtl(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.set("status", reply{exit: 127, stderr: "sh: notes-stow: not found"})
	f.set("probe", reply{exit: 1})
	start := time.Now()
	cfg := h.vmConfig("1.1.0", map[string]tftypes.Value{"timeouts": h.block("timeouts", map[string]tftypes.Value{"create": str("10s")})})
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if got := errorsOf(a.Diagnostics); !strings.Contains(got, "The VM has no notes-stow") || time.Since(start) > 5*time.Second {
		t.Errorf("%s (after %s)", got, time.Since(start))
	}
}

// TestHarnessAppliesOnlyPlans: the harness applies no plan that failed, nor none, as OpenTofu.
func TestHarnessAppliesOnlyPlans(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	bad := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"short_name": str("nt")})})
	p := h.plan(state, bad)
	if errorsOf(p.Diagnostics) == "" {
		t.Fatal("the plan did not fail")
	}
	f.reset()
	if got := errorsOf(h.apply(state, p.PlannedState, h.vmConfig("1.1.0", nil)).Diagnostics); !strings.Contains(got, "the plan applied failed") || len(f.ops()) != 0 {
		t.Errorf("a failed plan: %s %q", got, f.ops())
	}
	if got := errorsOf(h.apply(state, nil, h.vmConfig("1.1.0", nil)).Diagnostics); !strings.Contains(got, "no plan to apply") {
		t.Errorf("no plan: %s", got)
	}
}

// A VM's status leaves registry_ca out when it cannot read it: a read keeps state's digest, one
// that gives it records it.
func TestVMRegistryCADigest(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	if v := h.attrs(state)["registry_ca_digest"]; !v.IsNull() {
		t.Fatalf("no CA: %v", v)
	}
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "", `,"registry_ca":"sha256:bb"`)})
	read := h.read(state).NewState
	if got := asString(t, h.attrs(read)["registry_ca_digest"]); got != "sha256:bb" {
		t.Fatalf("given: %q", got)
	}
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "", "")})
	if got := asString(t, h.attrs(h.read(read).NewState)["registry_ca_digest"]); got != "sha256:bb" {
		t.Fatalf("left out: %q", got)
	}
}

// TestVMRetireProofCut: a retirement proof the resource's timeout cuts says so, not its own bound.
func TestVMRetireProofCut(t *testing.T) {
	t.Parallel()
	h, f := newVMHarnessPoll(t, 100*time.Millisecond)
	f.retireNoop = true
	cfg := h.vmConfig("1.1.0", map[string]tftypes.Value{"timeouts": h.block("timeouts", map[string]tftypes.Value{"create": str("250ms")})})
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if got := diagText(a.Diagnostics); !strings.Contains(got, "the resource's timeouts block") || strings.Contains(got, "six polls") {
		t.Errorf("got %s", got)
	}
}

// A retry of the retirement compares the VM's key with state's by the key alone (a host
// changed in place is the same key); a VM serving another key is an error that stops the update,
// as neither key state accepts is served any more.
func TestVMRetireRetryComparesTheKey(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*harness, *vmFake, *tfprotov6.DynamicValue) {
		h, f := newVMHarness(t)
		f.retireNoop = true
		f.then("status", reply{stdout: vmStatusJSON("1.1.0", "", "")}, reply{stdout: vmStatusJSON("1.1.0", "", "")})
		cfg := h.vmConfig("1.1.0", nil)
		a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
		if vmAttr(t, h, a.NewState, "seed_boot_id") != unreadBoot {
			t.Fatalf("seed_boot_id %s", vmAttr(t, h, a.NewState, "seed_boot_id"))
		}
		f.reset()
		f.retireNoop = false
		return h, f, a.NewState
	}
	h, f, state := setup(t)
	f.set("retire", reply{stdout: strings.ReplaceAll(ownKeysJSON, `"notes `, `"NOTES.example. `)})
	moved := h.vmConfig("1.1.0", map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"host": str("vm.example")}),
		"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})})
	up := h.update(state, moved)
	if d := errorsOf(up.Diagnostics); d != "" || vmAttr(t, h, up.NewState, "seed_boot_id") != "<null>" {
		t.Fatalf("another host field, the same key: %s seed_boot_id %s", d, vmAttr(t, h, up.NewState, "seed_boot_id"))
	}
	h, f, state = setup(t)
	f.set("retire", reply{stdout: hostKeysJSON(true, "", "ecdsa-sha2-nistp384 "+otherKey)})
	got := errorsOf(h.update(state, h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})})).Diagnostics)
	if !strings.Contains(got, "The VM's own host key changed") || len(f.callsOf("install")) != 0 || slices.Contains(f.ops(), "hostkey") {
		t.Fatalf("another key: %q, calls %q", got, f.ops())
	}
}

// When only the proof fails, the verb's key is state's and the warning says the files are retired
// (no reboot needed); an installer without the verb is named, the key read alone.
func TestVMRetireWarnings(t *testing.T) {
	t.Parallel()
	h2, f2 := newVMHarness(t)
	f2.retireNoop = true
	cfg := h2.vmConfig("1.1.0", nil)
	ap := h2.apply(nil, h2.plan(nil, cfg).PlannedState, cfg)
	if d := diagText(ap.Diagnostics); !strings.Contains(d, "host-key retired the one-time key's files") || vmAttr(t, h2, ap.NewState, "host_key_line") != ownLine {
		t.Fatalf("proof alone: %s %s", d, vmAttr(t, h2, ap.NewState, "host_key_line"))
	}
	h3, f3 := newVMHarness(t)
	f3.set("retire", reply{exit: 1, stderr: `Error: unknown command "host-key" for "notes-stow"`})
	ap = h3.apply(nil, h3.plan(nil, cfg).PlannedState, cfg)
	if d := diagText(ap.Diagnostics); !strings.Contains(d, "has no host-key verb") || vmAttr(t, h3, ap.NewState, "host_key_line") != ownLine || vmAttr(t, h3, ap.NewState, "seed_boot_id") == "<null>" {
		t.Fatalf("no verb: %s %s", d, vmAttr(t, h3, ap.NewState, "host_key_line"))
	}
}

// An upgrade with nothing to do retries the retirement after it; a VM serving another key then
// stops the update with an error, nothing more run, state as before.
func TestVMUpgradeNothingStopsOnAnotherKey(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.retireNoop = true
	cfg := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if vmAttr(t, h, a.NewState, "seed_boot_id") != "boot-1" {
		t.Fatalf("seed_boot_id %s", vmAttr(t, h, a.NewState, "seed_boot_id"))
	}
	f.reset()
	f.retireNoop = false
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-1", "")})
	f.set("upgrade", reply{stdout: `{"format":1,"result":"nothing","release":{"version":"1.2.0","revision":1}}`})
	f.set("retire", reply{stdout: hostKeysJSON(true, "", "ecdsa-sha2-nistp384 "+otherKey)})
	up := h.update(a.NewState, h.vmConfig("1.2.0", nil))
	if got := errorsOf(up.Diagnostics); !strings.Contains(got, "The VM's own host key changed") || !strings.Contains(got, "as <host>/<short>-stow") || len(f.callsOf("install")) != 0 {
		t.Fatalf("got %q, calls %q", got, f.ops())
	}
}

// A state line that does not parse is said so, not taken for another key.
func TestSameKeyAndAMalformedStateLine(t *testing.T) {
	t.Parallel()
	if !sameKey("a ecdsa-sha2-nistp384 "+ownKey, "B.example ecdsa-sha2-nistp384 "+ownKey) || sameKey("a ecdsa-sha2-nistp384 "+ownKey, "a ecdsa-sha2-nistp384 "+seedKey) {
		t.Fatal("sameKey")
	}
	f := newVMFake()
	m := installModel{VM: &vmModel{Host: types.StringValue("192.0.2.7"), User: types.StringValue("ops"), KnownHostsLine: types.StringValue(seedLine), ShortName: types.StringValue("notes")}}
	r := &installResource{data: &Data{NewRunner: f.factory, Poll: time.Millisecond}}
	v, err := r.vm(&m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.retire(context.Background(), &m, v, "192.0.2.7", types.StringValue("not a line")); err == nil || !strings.Contains(err.Error(), "state's host_key_line") || errors.Is(err, errOtherKey) {
		t.Fatalf("%v", err)
	}
}

// A create whose timeout runs out during host-key reads nothing more on the dead context, and its
// warning names the fix.
func TestVMRetireCutByTheTimeout(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.set("retire", reply{stderr: hang})
	cfg := h.vmConfig("1.1.0", map[string]tftypes.Value{"timeouts": h.block("timeouts", map[string]tftypes.Value{"create": str("300ms")})})
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	d := diagText(a.Diagnostics)
	if !strings.Contains(d, "The VM's own host key was not read") || !strings.Contains(d, "cat /etc/ssh/ssh_host_ecdsa384_key.pub") || strings.Contains(d, "reading it alone") {
		t.Fatalf("%s, calls %q", d, f.ops())
	}
}

// A host-key whose sshd reload did not take (exit 1, "retired": false) gives the VM's key: state
// records it, the one-time key still accepted beside it, no check of the own key alone run, and
// the warning names the reload.
func TestVMRetireReloadNotTaken(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.set("retire", reply{exit: 1, stdout: hostKeysJSON(false, `,"reason":"sshd did not reload: it may serve the one-time key until it does"`, "ecdsa-sha2-nistp384 "+ownKey),
		stderr: "error: sshd did not reload; run `sudo systemctl reload ssh`, or reboot the VM"})
	cfg := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	d := diagText(a.Diagnostics)
	if errorsOf(a.Diagnostics) != "" || !strings.Contains(d, "sudo systemctl reload ssh") || vmAttr(t, h, a.NewState, "host_key_line") != ownLine ||
		vmAttr(t, h, a.NewState, "seed_boot_id") != "boot-1" || !slices.Contains(f.ops(), "retire") || slices.Contains(f.ops()[slices.Index(f.ops(), "retire"):], "hostkey") ||
		strings.Contains(d, "no reboot needed") {
		t.Fatalf("%s %s %s %q", d, vmAttr(t, h, a.NewState, "host_key_line"), vmAttr(t, h, a.NewState, "seed_boot_id"), f.ops())
	}
}

// A retry whose reload is still not taken keeps seed, runs no check of the own key alone.
func TestVMRetryReloadNotTaken(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.retireNoop = true
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "", "")}, reply{stdout: vmStatusJSON("1.1.0", "", "")})
	cfg := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	f.reset()
	f.retireNoop = false
	f.set("retire", reply{exit: 1, stdout: hostKeysJSON(false, `,"reason":"sshd did not reload"`, "ecdsa-sha2-nistp384 "+ownKey)})
	up := h.update(a.NewState, h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})}))
	if errorsOf(up.Diagnostics) != "" || vmAttr(t, h, up.NewState, "seed_boot_id") != unreadBoot || !strings.Contains(diagText(up.Diagnostics), "still not retired") ||
		slices.Contains(f.ops()[slices.Index(f.ops(), "retire")+1:], "hostkey") {
		t.Fatalf("%s %s %q", diagText(up.Diagnostics), vmAttr(t, h, up.NewState, "seed_boot_id"), f.ops())
	}
}

// An imported VM's first apply compares the configuration with what the install records: matching,
// it runs no install; a differing input goes alone.
func TestVMImportedTakeOverComparesTheRecordedValues(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		email string
		want  []string // the re-run's --set, nil for none
	}{{"a@b", nil}, {"c@d", []string{"ADMIN_EMAIL=c@d"}}} {
		h, f := newVMHarness(t)
		f.retired = true
		f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", `,"values":{"inputs":{"ADMIN_EMAIL":"a@b"},"tls":"none"}`)})
		resp := h.importState("vm:192.0.2.7/notes-stow")
		cfg := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"known_hosts_line": str(ownLine)}),
			"inputs": strMap(map[string]string{"ADMIN_EMAIL": c.email})})
		a := h.update(resp.ImportedResources[0].State, cfg)
		if d := errorsOf(a.Diagnostics); d != "" {
			t.Fatal(d)
		}
		st := f.callsOf("status")
		in := f.callsOf("install")
		switch {
		case len(st) == 0 || !slices.Contains(st[0].argv, "--values"):
			t.Errorf("%s: status %q", c.email, f.ops())
		case c.want == nil && len(in) != 0:
			t.Errorf("%s: an install ran: %q", c.email, f.ops())
		case c.want != nil && (len(in) != 1 || !slices.Contains(in[0].argv, c.want[0])):
			t.Errorf("%s: install %q", c.email, in)
		}
	}
}

// A rollback of an imported VM is refused: it is taken over first.
func TestVMImportedRollbackIsRefused(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.retired = true
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", `,"previous":{"version":"1.0.0","revision":1},"values":{"inputs":{"ADMIN_EMAIL":"a@b"},"tls":"none"}`)})
	resp := h.importState("vm:192.0.2.7/notes-stow")
	cfg := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.0.0", map[string]tftypes.Value{"known_hosts_line": str(ownLine)}), "allow_rollback": boolean(true),
		"inputs": strMap(map[string]string{"ADMIN_EMAIL": "a@b"})})
	if got := errorsOf(h.update(resp.ImportedResources[0].State, cfg).Diagnostics); !strings.Contains(got, "a rollback of an imported install") || len(f.callsOf("rollback")) != 0 {
		t.Fatalf("got %q, ops %q", got, f.ops())
	}
}

// An imported VM's plan with plan_dry_run says what the take-over changes.
func TestVMImportedPlanReportsTheTakeOver(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.retired = true
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", `,"values":{"inputs":{"ADMIN_EMAIL":"a@b"},"tls":"none"}`)})
	resp := h.importState("vm:192.0.2.7/notes-stow")
	cfg := fill(h.typ, map[string]tftypes.Value{"vm": h.vmBlock("1.1.0", map[string]tftypes.Value{"known_hosts_line": str(ownLine)}), "plan_dry_run": boolean(true),
		"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})})
	p := h.plan(resp.ImportedResources[0].State, cfg)
	if w := warningsOf(p.Diagnostics); !strings.Contains(w, "its values differ") || !strings.Contains(w, "input ADMIN_EMAIL") {
		t.Fatalf("%s %s %q", errorsOf(p.Diagnostics), w, f.ops())
	}
}

// withVMAttr is state with the vm block's attribute name set to value.
func withVMAttr(t *testing.T, h *harness, state *tfprotov6.DynamicValue, name, value string) *tfprotov6.DynamicValue {
	t.Helper()
	v, err := tftypes.Transform(h.value(state), func(p *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
		if p.Equal(tftypes.NewAttributePath().WithAttributeName("vm").WithAttributeName(name)) {
			return tftypes.NewValue(tftypes.String, value), nil
		}
		return v, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	d := h.dv(h.typ, v)
	return &d
}

// A pin of another type than P-384 (a state an older provider saved on the VM's ed25519 key) moves
// to the VM's P-384 key at the next update, the key the VM serves beside it and proved alone; a
// VM that does not serve the state's key stops the update; one whose installer is older (format 1)
// keeps the pin, nothing failing; a run that fails otherwise keeps it with a warning.
func TestVMPinMovesToP384(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*harness, *vmFake, *tfprotov6.DynamicValue) {
		h, f := newVMHarness(t)
		cfg := h.vmConfig("1.1.0", nil)
		a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
		if d := errorsOf(a.Diagnostics); d != "" || vmAttr(t, h, a.NewState, "host_key_line") != ownLine {
			t.Fatalf("%s %s", d, vmAttr(t, h, a.NewState, "host_key_line"))
		}
		f.reset()
		f.retired = true
		return h, f, withVMAttr(t, h, a.NewState, "host_key_line", edOwnLine)
	}
	change := func(h *harness) tftypes.Value {
		return h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})})
	}
	h, f, state := setup(t)
	up := h.update(state, change(h))
	if d := errorsOf(up.Diagnostics); d != "" || vmAttr(t, h, up.NewState, "host_key_line") != ownLine || len(up.Diagnostics) != 0 {
		t.Fatalf("moved: %s %s", diagText(up.Diagnostics), vmAttr(t, h, up.NewState, "host_key_line"))
	}
	// Run through the old pin, then every later call through the P-384 key alone.
	r := slices.Index(f.ops(), "retire")
	if r < 0 || f.callConns[r].KnownHostsLine != edOwnLine || f.lastConn().KnownHostsLine != ownLine || len(f.lastConn().AlsoKnownHostsLines) != 0 {
		t.Fatalf("connections: %q %+v", f.ops(), f.lastConn())
	}
	// Run again: nothing moves, no host-key run.
	f.reset()
	if up2 := h.update(up.NewState, h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "e@f"})})); errorsOf(up2.Diagnostics) != "" || slices.Contains(f.ops(), "retire") {
		t.Fatalf("again: %s %q", diagText(up2.Diagnostics), f.ops())
	}
	// The VM no longer serves the state's key: stopped, nothing installed.
	h, f, state = setup(t)
	f.set("retire", reply{stdout: hostKeysJSON(true, "", "ecdsa-sha2-nistp384 "+ownKey)})
	if got := errorsOf(h.update(state, change(h)).Diagnostics); !strings.Contains(got, "The VM's own host key changed") || len(f.callsOf("install")) != 0 {
		t.Fatalf("not served: %q %q", got, f.ops())
	}
	// An older installer (format 1): its P-384 key read from its own fields, the pin moved; one
	// whose OS serves none (built before Stowage 0.56.0) keeps the pin, a warning naming the upgrade.
	h, f, state = setup(t)
	f.set("retire", reply{stdout: `{"format":1,"public_key":"ssh-ed25519 ` + edOwnKey + `","public_key_p384":"ecdsa-sha2-nistp384 ` + ownKey + `","retired":true}`})
	up = h.update(state, change(h))
	if d := errorsOf(up.Diagnostics); d != "" || vmAttr(t, h, up.NewState, "host_key_line") != ownLine || len(up.Diagnostics) != 0 || len(f.callsOf("install")) != 1 {
		t.Fatalf("format 1: %s %s %q", diagText(up.Diagnostics), vmAttr(t, h, up.NewState, "host_key_line"), f.ops())
	}
	h, f, state = setup(t)
	f.set("retire", reply{stdout: `{"format":1,"public_key":"ssh-ed25519 ` + edOwnKey + `","retired":true}`})
	up = h.update(state, change(h))
	if d := errorsOf(up.Diagnostics); d != "" || vmAttr(t, h, up.NewState, "host_key_line") != edOwnLine || !strings.Contains(diagText(up.Diagnostics), "built before Stowage 0.56.0") || len(f.callsOf("install")) != 1 {
		t.Fatalf("format 1 without P-384: %s %s %q", diagText(up.Diagnostics), vmAttr(t, h, up.NewState, "host_key_line"), f.ops())
	}
	// A run that fails: the pin kept, a warning, the update run.
	h, f, state = setup(t)
	f.set("retire", reply{exit: 1, stderr: "sudo: a password is required"})
	up = h.update(state, change(h))
	if d := errorsOf(up.Diagnostics); d != "" || vmAttr(t, h, up.NewState, "host_key_line") != edOwnLine || !strings.Contains(diagText(up.Diagnostics), "was not moved to its ecdsa-sha2-nistp384 key") || len(f.callsOf("install")) != 1 {
		t.Fatalf("failed: %s %s %q", diagText(up.Diagnostics), vmAttr(t, h, up.NewState, "host_key_line"), f.ops())
	}
}

// A release change moves an older pin after its reboot, once the OS the VM then runs is known (an
// OS rolled back to may serve no P-384 key): no host-key before the upgrade; after it, the
// P-384 key every later call accepts alone, which the state saved holds. A rollback moves it
// after its reboot alike, and a failure there is one warning, the pin kept.
func TestVMPinMovesAfterTheUpgrade(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	cfg := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if d := errorsOf(a.Diagnostics); d != "" {
		t.Fatal(d)
	}
	f.reset()
	f.retired = true
	state := withVMAttr(t, h, a.NewState, "host_key_line", edOwnLine)
	f.set("retire", reply{stdout: ownKeysJSON})
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	up := h.update(state, h.vmConfig("1.2.0", nil))
	if d := errorsOf(up.Diagnostics); d != "" || vmAttr(t, h, up.NewState, "host_key_line") != ownLine || vmAttr(t, h, up.NewState, "version") != "1.2.0" {
		t.Fatalf("%s %s %q", diagText(up.Diagnostics), vmAttr(t, h, up.NewState, "host_key_line"), f.ops())
	}
	ops := f.ops()
	first, last := slices.Index(ops, "retire"), -1
	for i, op := range ops {
		if op == "retire" {
			last = i
		}
	}
	if first < slices.Index(ops, "upgrade") || first != last || f.lastConn().KnownHostsLine != ownLine {
		t.Fatalf("ops %q, last connection %+v", ops, f.lastConn())
	}
}

// A rollback moves an older pin after its reboot alone: no host-key before it; the OS rolled back
// to serving no P-384 key (built before Stowage 0.56.0) keeps the pin, one warning.
func TestVMPinMovesAfterARollback(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	withPrev := strings.Replace(vmStatusJSON("1.2.0", "boot-1", ""), `"previous":null`, `"previous":{"version":"1.1.0","revision":1}`, 1)
	f.set("describe", reply{stdout: describeOf("1.2.0", "")})
	f.set("status", reply{stdout: withPrev})
	state := withVMAttr(t, h, h.create(h.vmConfig("1.2.0", nil)), "host_key_line", edOwnLine)
	f.reset()
	f.retired = true
	f.then("status", reply{stdout: withPrev})
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-2", `,"boot":"passive","fallback":true`)})
	f.set("retire", reply{stdout: `{"format":1,"public_key":"ssh-ed25519 ` + edOwnKey + `","retired":true}`})
	a := h.update(state, h.vmConfig("1.1.0", map[string]tftypes.Value{"allow_rollback": boolean(true)}))
	ops := f.ops()
	if d := errorsOf(a.Diagnostics); d != "" || vmAttr(t, h, a.NewState, "host_key_line") != edOwnLine || vmAttr(t, h, a.NewState, "version") != "1.1.0" ||
		strings.Count(diagText(a.Diagnostics), "built before Stowage 0.56.0") != 1 || len(f.callsOf("retire")) != 1 || slices.Index(ops, "retire") < slices.Index(ops, "rollback") {
		t.Fatalf("%s %s %q", diagText(a.Diagnostics), vmAttr(t, h, a.NewState, "host_key_line"), ops)
	}
}

// A host-key that refuses as the VM does not serve its P-384 key reads its ed25519 key alone (a P-384
// key file there may be one sshd does not serve), kept with a warning; another refusal reads the
// P-384 key.
func TestVMRefusedHostKeyReadsTheServedKey(t *testing.T) {
	t.Parallel()
	for reason, want := range map[string]string{
		"the VM does not serve its own P-384 host key": "/etc/ssh/ssh_host_ed25519_key.pub",
		"the first install is not done":                "/etc/ssh/ssh_host_ecdsa384_key.pub",
	} {
		h, f := newVMHarness(t)
		f.set("retire", reply{exit: 3, stdout: `{"format":2,"refused":{"reason":"` + reason + `","fix":"x"}}`})
		key := "ecdsa-sha2-nistp384 " + ownKey
		if strings.Contains(reason, "P-384") {
			key = "ssh-ed25519 " + edOwnKey
		}
		f.set("hostkey", reply{stdout: key + "\n"})
		cfg := h.vmConfig("1.1.0", nil)
		a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
		cats := f.callsOf("hostkey")
		if d := diagText(a.Diagnostics); errorsOf(a.Diagnostics) != "" || !strings.Contains(d, reason) || vmAttr(t, h, a.NewState, "host_key_line") != "192.0.2.7 "+key ||
			len(cats) != 1 || cats[0].argv[1] != want || strings.Contains(reason, "P-384") != strings.Contains(d, "host_key_line keeps its ed25519 key, which it serves. x;") {
			t.Fatalf("%s: %s %s %q", reason, d, vmAttr(t, h, a.NewState, "host_key_line"), f.ops())
		}
	}
}

// A move after an upgrade's reboot that finds the VM no longer serving state's key stops, saving
// the release the VM runs and the retirement its reboot made.
func TestVMPinMoveStopAfterTheUpgradeSaves(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	cfg := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	f.reset()
	f.retired = true
	state := withVMAttr(t, h, a.NewState, "host_key_line", edOwnLine)
	f.set("retire", reply{stdout: hostKeysJSON(true, "", "ecdsa-sha2-nistp384 "+ownKey)})
	f.then("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
	up := h.update(state, h.vmConfig("1.2.0", nil))
	if got := errorsOf(up.Diagnostics); !strings.Contains(got, "The VM's own host key changed") || up.NewState == nil || vmAttr(t, h, up.NewState, "version") != "1.2.0" || vmAttr(t, h, up.NewState, "host_key_line") != edOwnLine {
		t.Fatalf("%s %q", got, f.ops())
	}
}

// An update that learns the VM's key (state has none) on an OS serving no P-384 key runs host-key
// once and warns once: no move tries it again in the same apply.
func TestVMLearntKeyIsNotMovedAgain(t *testing.T) {
	t.Parallel()
	h, f := newVMHarness(t)
	f.then("retire", reply{exit: 1, stderr: "sudo: a password is required"})
	f.then("hostkey", reply{exit: 1, stderr: "cat: permission denied"})
	cfg := h.vmConfig("1.1.0", nil)
	a := h.apply(nil, h.plan(nil, cfg).PlannedState, cfg)
	if vmAttr(t, h, a.NewState, "host_key_line") != "<null>" {
		t.Fatalf("%s", vmAttr(t, h, a.NewState, "host_key_line"))
	}
	f.reset()
	f.set("retire", reply{stdout: `{"format":1,"public_key":"ssh-ed25519 ` + edOwnKey + `","retired":true}`})
	up := h.update(a.NewState, h.vmConfig("1.1.0", map[string]tftypes.Value{"inputs": strMap(map[string]string{"ADMIN_EMAIL": "c@d"})}))
	if d := errorsOf(up.Diagnostics); d != "" || vmAttr(t, h, up.NewState, "host_key_line") != edOwnLine || len(f.callsOf("retire")) != 1 ||
		strings.Count(diagText(up.Diagnostics), "built before Stowage 0.56.0") != 1 {
		t.Fatalf("%s %s %q", diagText(up.Diagnostics), vmAttr(t, h, up.NewState, "host_key_line"), f.ops())
	}
}

// allow_metered passes --metered to the VM's upgrade and to a plan's dry run of it; left out or
// false, neither names it. A change of it alone runs nothing on the VM.
func TestVMAllowMetered(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		v    tftypes.Value
		want bool
	}{"true": {boolean(true), true}, "false": {boolean(false), false}, "left out": {tftypes.NewValue(tftypes.Bool, nil), false}} {
		h, f := newVMHarness(t)
		f.set("describe", reply{stdout: naming(vmDescribe, installer.CapUpgradeMetered)})
		state := h.create(h.vmConfig("1.1.0", nil))
		config := func(version string) tftypes.Value {
			return h.vmConfig(version, map[string]tftypes.Value{"plan_dry_run": boolean(true), "vm": h.vmBlock(version, map[string]tftypes.Value{"allow_metered": c.v})})
		}
		f.reset()
		a := h.update(state, config("1.1.0"))
		if ops := f.ops(); errorsOf(a.Diagnostics) != "" || len(ops) != 0 {
			t.Fatalf("%s, alone: %s, calls %q", name, errorsOf(a.Diagnostics), ops)
		}
		state = a.NewState
		f.set("dry-upgrade", reply{stdout: `{"format":1,"result":"nothing","release":{"version":"1.1.0","revision":1}}`})
		running := reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")}
		f.then("status", running, running, running) // two plans and the apply's own reading
		f.set("status", reply{stdout: vmStatusJSON("1.2.0", "boot-2", "")})
		f.set("events", reply{stdout: judgedJSON(3, "boot-2", "1.2.0", "healthy", "", true, "")})
		if d := errorsOf(h.update(state, config("1.2.0")).Diagnostics); d != "" {
			t.Fatalf("%s: %s", name, d)
		}
		for _, op := range []string{"dry-upgrade", "upgrade"} {
			calls := f.callsOf(op)
			if len(calls) == 0 {
				t.Fatalf("%s: no %s: %q", name, op, f.ops())
			}
			for _, r := range calls {
				if slices.Contains(r.argv, "--metered") != c.want {
					t.Errorf("%s: %s %q", name, op, r.argv)
				}
			}
		}
	}
}

// An OS that does not name upgrade-metered is refused allow_metered at the plan of an upgrade, and
// of nothing else; one that names it and refuses the flag is refused at the dry run and the apply.
func TestVMAllowMeteredOnAnOlderOS(t *testing.T) {
	t.Parallel()
	const want = "allow_metered needs an OS built by Stowage 0.77.0 or later"
	h, f := newVMHarness(t)
	state := h.create(h.vmConfig("1.1.0", nil))
	config := func(version string, dry bool) tftypes.Value {
		return h.vmConfig(version, map[string]tftypes.Value{"plan_dry_run": boolean(dry), "allow_rollback": boolean(true),
			"vm": h.vmBlock(version, map[string]tftypes.Value{"allow_metered": boolean(true)})})
	}
	f.reset()
	if d := errorsOf(h.plan(state, config("1.2.0", false)).Diagnostics); !strings.Contains(d, "does not name the capability upgrade-metered: "+want) || !strings.Contains(d, "take allow_metered out for that apply") || slices.Contains(f.ops(), "upgrade") {
		t.Fatalf("the plan: %s, calls %q", d, f.ops())
	}
	f.reset()
	if p := h.plan(state, config("1.1.0", false)); diagText(p.Diagnostics) != "" || len(f.ops()) != 0 {
		t.Fatalf("no upgrade: %s, calls %q", diagText(p.Diagnostics), f.ops())
	}
	f.set("status", reply{stdout: strings.Replace(vmStatusJSON("1.1.0", "boot-1", ""), `"previous":null`, `"previous":{"version":"1.0.0","revision":1}`, 1)})
	if d := diagText(h.plan(h.read(state).NewState, config("1.0.0", false)).Diagnostics); strings.Contains(d, "allow_metered") {
		t.Fatalf("a rollback: %s", d)
	}
	f.set("status", reply{stdout: vmStatusJSON("1.1.0", "boot-1", "")})
	f.set("describe", reply{exit: 255, stderr: "ssh: connect to host 192.0.2.7 port 22: Connection refused"})
	if p := h.plan(state, config("1.2.0", false)); errorsOf(p.Diagnostics) != "" || !strings.Contains(diagText(p.Diagnostics), "Whether the VM takes allow_metered is not checked yet") {
		t.Fatalf("a VM not read: %s", diagText(p.Diagnostics))
	}
	f.set("describe", reply{stdout: naming(vmDescribe, installer.CapUpgradeMetered)})
	f.reset()
	old := reply{exit: 1, stderr: "Error: unknown flag: --metered\n"}
	f.set("dry-upgrade", old)
	f.set("upgrade", old)
	if d := errorsOf(h.plan(state, config("1.2.0", true)).Diagnostics); !strings.Contains(d, want) {
		t.Fatalf("the dry run: %s", d)
	}
	a := h.update(state, config("1.2.0", false))
	if d := errorsOf(a.Diagnostics); !strings.Contains(d, want) || vmAttr(t, h, a.NewState, "version") != "1.1.0" {
		t.Fatalf("the apply: %s, version %s", d, vmAttr(t, h, a.NewState, "version"))
	}
	if n := len(f.callsOf("upgrade")); n != 1 {
		t.Fatalf("%d upgrades: one refused is not run again without --metered", n)
	}
}
