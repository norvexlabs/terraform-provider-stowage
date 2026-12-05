package target

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// keyCheckTimeout bounds CheckKey's own steps: ssh -G and the agent's answer.
var keyCheckTimeout = 10 * time.Second

// goos is the system CheckKey runs on (a test sets another).
var goos = runtime.GOOS

// homeDir is the home ssh expands ~ to: the passwd entry's, not $HOME (a test sets another).
var homeDir = func() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}

// shellPath quotes p for a shell, a leading ~/ left outside the quotes so the shell expands it.
func shellPath(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return "~/" + ShellJoin([]string{rest})
	}
	return ShellJoin([]string{p})
}

// KeyError is CheckKey's refusal: KeyFile needs a passphrase that ssh, run with BatchMode, cannot
// ask for, nothing else ssh would offer the host can log in, and no agent ssh would use holds the
// key.
type KeyError struct {
	KeyFile string
	// Reason says why no agent helps; Fix is the way on.
	Reason, Fix string
}

func (e *KeyError) Error() string {
	return fmt.Sprintf("the private key file %s needs a passphrase, which ssh, run without asking anything (BatchMode), cannot ask for, and %s: %s; or give a key without a passphrase",
		e.KeyFile, e.Reason, e.Fix)
}

// CheckKey refuses a KeyFile ssh cannot use without asking for a passphrase, when ssh would offer
// the host nothing else: the key needs a passphrase; ssh's configuration for the host (ssh -G)
// names no other identity or certificate file and no PKCS#11 provider (its GSSAPI and host-based
// settings aside: a VM's sshd takes public keys alone, Debian's ssh_config turning GSSAPI on for
// every host); and the agent ssh would use (identityagent, else SSH_AUTH_SOCK) is none, cannot be
// reached, or holds neither the key nor the certificate in KeyFile-cert.pub — or ssh cannot match
// one there, KeyFile carrying no public key and no KeyFile.pub or KeyFile-cert.pub beside it. It
// refuses only when that is sure: anything it cannot tell (a file it cannot read or parse, ssh -G
// or the agent's list failing, an agent socket it cannot name, Windows' agent pipe) returns nil,
// and ssh's own run says what it met.
func (s SSH) CheckKey(ctx context.Context) error {
	if s.KeyFile == "" || goos == "windows" || strings.Contains(s.KeyFile, `"`) {
		return nil
	}
	file := s.KeyFile
	if rest, ok := strings.CutPrefix(file, "~/"); ok {
		home, err := homeDir()
		if err != nil {
			return nil
		}
		file = filepath.Join(home, rest)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	_, err = ssh.ParseRawPrivateKey(data)
	var missing *ssh.PassphraseMissingError
	if !errors.As(err, &missing) {
		return nil // no passphrase, or not a key this package reads: ssh's to say
	}
	// What ssh matches an agent's identity with: KeyFile.pub first, as ssh reads it, else the
	// public key the file carries; and the certificate ssh loads beside it.
	var want [][]byte
	if pub := readPublic(file + ".pub"); pub != nil {
		want = append(want, pub.Marshal())
	} else if missing.PublicKey != nil {
		want = append(want, missing.PublicKey.Marshal())
	}
	if cert := readPublic(file + "-cert.pub"); cert != nil {
		want = append(want, cert.Marshal())
	}
	ctx, cancel := context.WithTimeout(ctx, keyCheckTimeout)
	defer cancel()
	cfg, ok := s.config(ctx, file)
	if !ok || cfg.otherWays {
		return nil
	}
	if len(want) == 0 {
		return &KeyError{KeyFile: s.KeyFile,
			Reason: fmt.Sprintf("neither it nor %s.pub gives its public key, without which ssh cannot use an agent's copy", s.KeyFile),
			Fix:    fmt.Sprintf("write it beside the key (ssh-keygen -y -f %s > %s) and %s", shellPath(s.KeyFile), shellPath(s.KeyFile+".pub"), cfg.addHint(s.KeyFile))}
	}
	if cfg.sock == "" {
		return &KeyError{KeyFile: s.KeyFile, Reason: cfg.why, Fix: cfg.addHint(s.KeyFile)}
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", cfg.sock)
	if err != nil {
		return &KeyError{KeyFile: s.KeyFile, Reason: fmt.Sprintf("no ssh agent answers at %s (%s): %v", cfg.sock, cfg.why, err),
			Fix: fmt.Sprintf("start one there (ssh-agent -a %s) and add the key to it (SSH_AUTH_SOCK=%s ssh-add %s), or point %s at a running agent holding it",
				ShellJoin([]string{cfg.sock}), ShellJoin([]string{cfg.sock}), shellPath(s.KeyFile), cfg.source())}
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	keys, err := agent.NewClient(conn).List()
	if err != nil {
		return nil
	}
	for _, k := range keys {
		for _, w := range want {
			if bytes.Equal(k.Blob, w) {
				return nil
			}
		}
	}
	fix := cfg.addHint(s.KeyFile)
	if len(keys) == 0 {
		fix += " (an agent that lists no key may be locked: unlock it, ssh-add -X)"
	}
	return &KeyError{KeyFile: s.KeyFile, Reason: fmt.Sprintf("the ssh agent at %s (%s) does not hold it", cfg.sock, cfg.why), Fix: fix}
}

// readPublic is the public key (or certificate) in an authorized_keys-format file, nil when it
// cannot be read.
func readPublic(path string) ssh.PublicKey {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(b)
	if err != nil {
		return nil
	}
	return pub
}

// sshConfig is what CheckKey reads of ssh -G for the connection.
type sshConfig struct {
	// otherWays: ssh would offer the host something besides KeyFile and the agent's copy of it.
	otherWays bool
	// sock is the agent's socket, "" for none; why names where it comes from, or why there is none.
	sock, why string
	// none: the configuration sets IdentityAgent none for the host.
	none bool
	// fromConfig: sock is the configuration's IdentityAgent, not SSH_AUTH_SOCK.
	fromConfig bool
	// env is the variable that names the agent (SSH_AUTH_SOCK, or IdentityAgent's $NAME); "" for a
	// path in the configuration.
	env string
}

// source is what names the agent ssh uses, for a hint.
func (c sshConfig) source() string {
	if c.env != "" {
		return c.env
	}
	return "ssh's configuration's IdentityAgent"
}

// addHint is the command that puts keyFile in the agent ssh uses.
func (c sshConfig) addHint(keyFile string) string {
	k := shellPath(keyFile)
	switch {
	case c.none:
		return fmt.Sprintf("take IdentityAgent none out of ssh's configuration for this host, then add the key to a running ssh agent in the environment OpenTofu runs in (eval \"$(ssh-agent)\" if none runs; ssh-add %s)", k)
	case c.sock == "" && c.env != "SSH_AUTH_SOCK":
		return fmt.Sprintf("start an ssh agent, name it in %s and add the key to it (eval \"$(ssh-agent)\"; export %s=\"$SSH_AUTH_SOCK\"; ssh-add %s) in the environment OpenTofu runs in", c.env, c.env, k)
	case c.sock == "":
		return fmt.Sprintf("start an ssh agent and add the key to it (eval \"$(ssh-agent)\"; ssh-add %s) in the environment OpenTofu runs in", k)
	case c.fromConfig:
		return fmt.Sprintf("add the key to that agent (SSH_AUTH_SOCK=%s ssh-add %s)", ShellJoin([]string{c.sock}), k)
	}
	return fmt.Sprintf("add the key to the ssh agent (ssh-add %s) in the environment OpenTofu runs in", k)
}

// envName is IdentityAgent's $NAME or ${NAME}.
var envName = regexp.MustCompile(`^\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)\})$`)

// config reads ssh -G for s, KeyFile given as ssh's IdentityFile, quoted (so ssh lists no default
// key files; it prints it as given or with ~ expanded, file): ok false when it cannot tell.
func (s SSH) config(ctx context.Context, file string) (c sshConfig, ok bool) {
	bin := s.Binary
	if bin == "" {
		bin = "ssh"
	}
	port := s.Port
	if port == 0 {
		port = 22
	}
	out, err := exec.CommandContext(ctx, bin, "-G", "-o", `IdentityFile="`+s.KeyFile+`"`, "-o", "IdentitiesOnly=yes",
		"-p", strconv.Itoa(port), "-l", s.User, "--", s.Host).Output()
	if err != nil {
		return c, false
	}
	set := ""
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		k, v, _ := strings.Cut(sc.Text(), " ")
		v = strings.TrimSpace(v)
		switch k {
		case "identityagent":
			set = v
		case "identityfile":
			c.otherWays = c.otherWays || v != s.KeyFile && v != file
		case "certificatefile":
			c.otherWays = true
		case "pkcs11provider":
			c.otherWays = c.otherWays || v != "none"
		case "usekeychain":
			// Apple's ssh: the passphrase read from the macOS keychain, with no agent.
			c.otherWays = c.otherWays || v == "yes"
		}
	}
	env := func(name string) (sshConfig, bool) {
		c.sock, c.why, c.env = os.Getenv(name), name, name
		c.fromConfig = name != "SSH_AUTH_SOCK"
		if c.sock == "" {
			c.why = fmt.Sprintf("there is no ssh agent: %s is not set", name)
		}
		return c, true
	}
	switch {
	case set == "" || set == "SSH_AUTH_SOCK":
		return env("SSH_AUTH_SOCK")
	case set == "none":
		c.none, c.why = true, "there is no ssh agent: ssh's configuration sets IdentityAgent none for this host"
		return c, true
	case envName.MatchString(set):
		m := envName.FindStringSubmatch(set)
		return env(m[1] + m[2])
	case strings.ContainsAny(set, "%$"):
		return c, false
	case strings.HasPrefix(set, "~/"):
		home, err := homeDir()
		if err != nil {
			return c, false
		}
		set = filepath.Join(home, set[2:])
	}
	c.sock, c.why, c.fromConfig = set, "ssh's configuration's IdentityAgent", true
	return c, true
}
