package target

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// HostKeyAlias is the name the pinned host key is recorded under in the private known_hosts
// file, and the name ssh looks it up by: the key is checked whatever address reaches the host.
const HostKeyAlias = "stowage-target"

// SSH runs argv on a host through the system ssh binary. The host's key is the one given, and
// no other: StrictHostKeyChecking=yes against a private known_hosts file holding that key
// alone, the user's and the system's known_hosts files and KnownHostsCommand out of the
// lookup, as are DNS (VerifyHostKeyDNS) and a shared connection (ControlPath) — the options
// Stowage's own ssh takes. Nothing is asked (BatchMode=yes). A secret reaches the remote program only on its
// standard input: the command line is visible in the process table on both machines.
type SSH struct {
	Host string
	Port int // 0: 22
	User string
	// KeyFile is the private key's path; empty, ssh uses its agent and default keys.
	KeyFile string
	// KnownHostsLine is the host's known_hosts line (`[host] keytype base64`).
	KnownHostsLine string
	// AlsoKnownHostsLines are other keys the host may serve, accepted as KnownHostsLine is: a
	// VM's own key beside the one-time key it serves until its next reboot.
	AlsoKnownHostsLines []string
	// Binary is the ssh program; empty is "ssh" from PATH.
	Binary string
	// ConnectTimeout in seconds; 0 is 30.
	ConnectTimeout int
}

// HostKey is a parsed known_hosts line: its key type and base64 key; the host field is
// dropped, as HostKeyAlias replaces it.
type HostKey struct {
	Type string
	Key  string
}

var keyTypes = map[string]bool{
	"ssh-ed25519": true, "ssh-rsa": true,
	"ecdsa-sha2-nistp256": true, "ecdsa-sha2-nistp384": true, "ecdsa-sha2-nistp521": true,
	"sk-ssh-ed25519@openssh.com": true, "sk-ecdsa-sha2-nistp256@openssh.com": true,
}

// ParseKnownHostsLine reads one known_hosts line: `host keytype key [comment]` or `keytype key
// [comment]`. The host field, hashed or a pattern, is dropped (HostKeyAlias replaces it); a
// marker (@cert-authority, @revoked), an unknown key type, a key that is not base64 or not of its
// type, and more than one line are refused.
func ParseKnownHostsLine(line string) (HostKey, error) {
	line = strings.TrimSpace(line)
	if line == "" {
		return HostKey{}, errors.New("known_hosts line is empty")
	}
	if strings.ContainsAny(line, "\r\n") {
		return HostKey{}, errors.New("known_hosts line holds more than one line: give the host's key alone")
	}
	f := strings.Fields(line)
	if strings.HasPrefix(f[0], "@") {
		return HostKey{}, fmt.Errorf("known_hosts line: the marker %s is refused: give the host's own key", f[0])
	}
	if !keyTypes[f[0]] {
		f = f[1:]
	}
	if len(f) < 2 {
		return HostKey{}, errors.New("known_hosts line: want `host keytype key`, e.g. `host.example ssh-ed25519 AAAA…`")
	}
	if !keyTypes[f[0]] {
		return HostKey{}, fmt.Errorf("known_hosts line: unknown key type %q", f[0])
	}
	raw, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil || len(raw) < 4 {
		return HostKey{}, fmt.Errorf("known_hosts line: the %s key is not base64", f[0])
	}
	// The blob names its own type first: a key of another type under this one is refused.
	if n := binary.BigEndian.Uint32(raw); uint64(n) > uint64(len(raw)-4) || string(raw[4:4+n]) != f[0] {
		return HostKey{}, fmt.Errorf("known_hosts line: the key is not a %s key", f[0])
	}
	return HostKey{Type: f[0], Key: f[1]}, nil
}

// KnownHostsFile is the private known_hosts file's content: the key under HostKeyAlias.
func (k HostKey) KnownHostsFile() string {
	return HostKeyAlias + " " + k.Type + " " + k.Key + "\n"
}

// Argv is the ssh command line running remote (already a shell command line, see ShellJoin)
// with the pinned key read from knownHosts.
func (s SSH) Argv(knownHosts, remote string) []string {
	bin := s.Binary
	if bin == "" {
		bin = "ssh"
	}
	port := s.Port
	if port == 0 {
		port = 22
	}
	timeout := s.ConnectTimeout
	if timeout == 0 {
		timeout = 30
	}
	argv := []string{bin, "-T",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes",
		// Quoted: ssh splits an option's value at white space, into several files.
		"-o", `UserKnownHostsFile="` + knownHosts + `"`,
		"-o", "GlobalKnownHostsFile=/dev/null",
		// A key ssh records is written in the clear, which the operator can read and check.
		"-o", "HashKnownHosts=no",
		"-o", "KnownHostsCommand=none",
		"-o", "HostKeyAlias=" + HostKeyAlias,
		"-o", "CheckHostIP=no",
		"-o", "UpdateHostKeys=no",
		// No other source of trust: an SSHFP record in DNS, or a multiplexed connection another
		// ssh opened (and checked against another known_hosts), would skip the pinned key.
		"-o", "VerifyHostKeyDNS=no",
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"-o", "ConnectTimeout=" + strconv.Itoa(timeout),
		"-p", strconv.Itoa(port),
		"-l", s.User,
	}
	if s.KeyFile != "" {
		argv = append(argv, "-i", s.KeyFile, "-o", "IdentitiesOnly=yes")
	}
	return append(argv, "--", s.Host, remote)
}

// Validate refuses a connection ssh would misread: a key file whose path holds a % or $ (ssh
// expands them), an empty host or user, one starting with
// '-', or a host key that does not parse.
func (s SSH) Validate() error {
	if err := ValidateHostUser(s.Host, s.User); err != nil {
		return err
	}
	if err := ValidateKeyFile(s.KeyFile); err != nil {
		return err
	}
	if s.Port < 0 || s.Port > 65535 {
		return fmt.Errorf("ssh: port %d is out of range", s.Port)
	}
	if _, err := ParseKnownHostsLine(s.KnownHostsLine); err != nil {
		return err
	}
	for _, l := range s.AlsoKnownHostsLines {
		if _, err := ParseKnownHostsLine(l); err != nil {
			return err
		}
	}
	return nil
}

// ValidateKeyFile refuses a private key file's path holding a % or $, which ssh expands in it.
func ValidateKeyFile(f string) error {
	if strings.ContainsAny(f, "%$") {
		return fmt.Errorf("ssh: the private key file %s holds a %% or $, which ssh expands in a key file's path: move or link the key to a path without one", f)
	}
	return nil
}

// ValidateHostUser refuses a host or user ssh would misread: empty, starting with '-', or
// holding a space or a newline (and a user holding '@').
func ValidateHostUser(host, user string) error {
	if host == "" || strings.HasPrefix(host, "-") || strings.ContainsAny(host, " \t\r\n") {
		return fmt.Errorf("ssh: host %q is not a host name or address", host)
	}
	if user == "" || strings.HasPrefix(user, "-") || strings.ContainsAny(user, " \t\r\n@") {
		return fmt.Errorf("ssh: user %q is not a user name", user)
	}
	return nil
}

// Run implements Runner: it writes the pinned key to a private known_hosts file, which it
// removes afterwards, and runs argv on the host.
func (s SSH) Run(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, int, error) {
	if len(argv) == 0 {
		return nil, nil, -1, errors.New("ssh: no program to run")
	}
	if err := s.Validate(); err != nil {
		return nil, nil, -1, err
	}
	key, _ := ParseKnownHostsLine(s.KnownHostsLine)
	keys := key.KnownHostsFile()
	for _, l := range s.AlsoKnownHostsLines {
		k, _ := ParseKnownHostsLine(l)
		keys += k.KnownHostsFile()
	}
	dir, err := os.MkdirTemp("", "stowage-ssh-")
	if err != nil {
		return nil, nil, -1, fmt.Errorf("ssh: known_hosts: %w", err)
	}
	defer os.RemoveAll(dir)
	kh := filepath.Join(dir, "known_hosts")
	if err := sshReadable(kh); err != nil {
		return nil, nil, -1, err
	}
	if err := os.WriteFile(kh, []byte(keys), 0o600); err != nil {
		return nil, nil, -1, fmt.Errorf("ssh: known_hosts: %w", err)
	}
	full, err := s.probe(ctx, s.Argv(filepath.ToSlash(kh), ShellJoin(argv)))
	if err != nil {
		return nil, nil, -1, err
	}
	return run(ctx, exec.CommandContext(ctx, full[0], full[1:]...), stdin)
}

// sshReadable refuses a path ssh would not read as written once given as an option's value
// (filepath.ToSlash'd: Windows' separators as /, which its OpenSSH takes): a ", % or $, which ssh
// reads as quoting or expands, or a \ left, which it reads as an escape.
func sshReadable(path string) error { return readableWith(path, filepath.Separator) }

// readableWith is sshReadable on a system whose separator is sep.
func readableWith(path string, sep rune) error {
	if strings.ContainsAny(strings.ReplaceAll(path, string(sep), "/"), `"%$\`) {
		return fmt.Errorf(`ssh: the private known_hosts file %s is in the system's temporary directory, whose path holds a ", %%, $ or \, which ssh reads as quoting or expands: set TMPDIR (TMP on Windows) to a directory without one`, path)
	}
	return nil
}

// probeKey is what a probe's verdict depends on: the program, and the host's entry in its
// configuration (Host and Match blocks).
type probeKey struct {
	bin, host, user, keyFile string
	port                     int
}

// probed holds each probeKey's verdict once ssh read its options: whether KnownHostsCommand is left
// out. A refusal is not kept: the next run probes again.
var probed sync.Map

// probe has ssh read full's options without connecting (ssh -G), once per program and host in the
// provider's process, and returns the command line to run. An ssh that does not know KnownHostsCommand (before OpenSSH 8.5: older Windows builds',
// RHEL 8) runs none, so the option is left out for it; any other option ssh does not read refuses the
// run here, naming the fix, before a run whose failure would read as the host's — as Stowage's
// own ssh does.
func (s SSH) probe(ctx context.Context, full []string) ([]string, error) {
	key := probeKey{bin: full[0], host: s.Host, user: s.User, keyFile: s.KeyFile, port: s.Port}
	if drop, ok := probed.Load(key); ok {
		if drop.(bool) {
			full = withoutKnownHostsCommand(full)
		}
		return full, nil
	}
	read := func(argv []string) error {
		g := append([]string{argv[0], "-G"}, argv[1:]...)
		_, stderr, exit, err := run(ctx, exec.CommandContext(ctx, g[0], g[1:]...), nil)
		if err != nil {
			return err
		}
		if exit != 0 {
			return &probeError{exit: exit, stderr: strings.TrimSpace(string(stderr))}
		}
		return nil
	}
	err := read(full)
	var pe *probeError
	drop := errors.As(err, &pe) && strings.Contains(strings.ToLower(pe.stderr), "bad configuration option: knownhostscommand")
	if drop {
		full = withoutKnownHostsCommand(full)
		err = read(full)
	}
	switch {
	case err == nil:
		probed.Store(key, drop)
		return full, nil
	case errors.Is(err, exec.ErrNotFound):
		return nil, fmt.Errorf("ssh is not installed on the machine OpenTofu runs on, and the host is reached over SSH: %w", err)
	case errors.As(err, &pe):
		return nil, fmt.Errorf("ssh on the machine OpenTofu runs on does not read the options that make the host's pinned key the only one it trusts (ssh -G exited %d: %s): fix what ssh says — its configuration (~/.ssh/config, /etc/ssh/ssh_config) or an ssh too old for these options — then apply again", pe.exit, pe.stderr)
	}
	return nil, fmt.Errorf("ssh: %w", err)
}

// probeError is ssh -G's refusal of the options.
type probeError struct {
	exit   int
	stderr string
}

func (e *probeError) Error() string { return fmt.Sprintf("ssh -G exited %d: %s", e.exit, e.stderr) }

// withoutKnownHostsCommand is argv without -o KnownHostsCommand=none among ssh's options (before
// "--": the host and the remote command are kept as they are).
func withoutKnownHostsCommand(argv []string) []string {
	out := make([]string, 0, len(argv))
	for n := 0; n < len(argv); n++ {
		if argv[n] == "--" {
			return append(out, argv[n:]...)
		}
		if argv[n] == "-o" && n+1 < len(argv) && argv[n+1] == "KnownHostsCommand=none" {
			n++
			continue
		}
		out = append(out, argv[n])
	}
	return out
}
