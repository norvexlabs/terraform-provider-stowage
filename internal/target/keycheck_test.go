package target

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/norvexlabs/terraform-provider-stowage/internal/testutil"
)

// keyFile writes an ed25519 private key, with a passphrase unless pass is "", and returns its
// path and key.
func keyFile(t *testing.T, dir, pass string) (string, ed25519.PrivateKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var block *pem.Block
	if pass == "" {
		block, err = ssh.MarshalPrivateKey(priv, "test")
	} else {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "test", []byte(pass))
	}
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "id")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, priv
}

// serveAgent serves keyring on a socket in dir and returns its path.
func serveAgent(t *testing.T, dir string, keyring agent.Agent) string {
	t.Helper()
	sock := filepath.Join(dir, "agent.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _ = agent.ServeAgent(keyring, c) }()
		}
	}()
	return sock
}

// fakeSSH writes an ssh whose -G prints lines, and fails when lines is "fail".
func fakeSSH(t *testing.T, dir, lines string) string {
	t.Helper()
	bin := filepath.Join(dir, "ssh")
	body := "#!/bin/sh\n[ \"$1\" = -G ] || exit 9\nprintf '%s\\n' 'user u' " + shellQuote(lines) + "\n"
	if lines == "fail" {
		body = "#!/bin/sh\nexit 255\n"
	}
	testutil.WriteExecutable(t, bin, body)
	return bin
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func checkKey(t *testing.T, key, bin string) error {
	t.Helper()
	return SSH{Host: "h", User: "u", KeyFile: key, Binary: bin}.CheckKey(context.Background())
}

// wantKeyError fails unless err is a KeyError whose message holds each of want.
func wantKeyError(t *testing.T, err error, want ...string) {
	t.Helper()
	var ke *KeyError
	if !errors.As(err, &ke) {
		t.Fatalf("err = %v, want a KeyError", err)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("%q does not name %q", err, w)
		}
	}
}

// A key that needs a passphrase is used only through an agent ssh would use that holds it; one
// without a passphrase, and no key file at all, are never refused.
func TestCheckKeyAgent(t *testing.T) {
	t.Parallel()
	t.Run("no passphrase", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		key, _ := keyFile(t, dir, "")
		if err := checkKey(t, key, fakeSSH(t, dir, "identityagent none")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("no key file", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := checkKey(t, "", fakeSSH(t, dir, "identityagent none")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("agent holds it", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		key, priv := keyFile(t, dir, "pass")
		ring := agent.NewKeyring()
		if err := ring.Add(agent.AddedKey{PrivateKey: priv}); err != nil {
			t.Fatal(err)
		}
		sock := serveAgent(t, dir, ring)
		if err := checkKey(t, key, fakeSSH(t, dir, "identityagent "+sock)); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("agent holds its certificate", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		key, priv := keyFile(t, dir, "pass")
		_, caPriv, _ := ed25519.GenerateKey(rand.Reader)
		ca, err := ssh.NewSignerFromKey(caPriv)
		if err != nil {
			t.Fatal(err)
		}
		pub, err := ssh.NewPublicKey(priv.Public())
		if err != nil {
			t.Fatal(err)
		}
		cert := &ssh.Certificate{Key: pub, CertType: ssh.UserCert, ValidPrincipals: []string{"u"}, ValidBefore: ssh.CertTimeInfinity}
		if err := cert.SignCert(rand.Reader, ca); err != nil {
			t.Fatal(err)
		}
		ring := agent.NewKeyring()
		if err := ring.Add(agent.AddedKey{PrivateKey: priv, Certificate: cert}); err != nil {
			t.Fatal(err)
		}
		sock := serveAgent(t, dir, ring)
		bin := fakeSSH(t, dir, "identityagent "+sock)
		// ssh offers the agent's certificate only through the key's -cert.pub.
		wantKeyError(t, checkKey(t, key, bin), "does not hold it")
		if err := os.WriteFile(key+"-cert.pub", ssh.MarshalAuthorizedKey(cert), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := checkKey(t, key, bin); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a .pub beside the key is read first", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		key, priv := keyFile(t, dir, "pass")
		_, other, _ := ed25519.GenerateKey(rand.Reader)
		otherPub, _ := ssh.NewPublicKey(other.Public())
		if err := os.WriteFile(key+".pub", ssh.MarshalAuthorizedKey(otherPub), 0o644); err != nil {
			t.Fatal(err)
		}
		ring := agent.NewKeyring()
		if err := ring.Add(agent.AddedKey{PrivateKey: priv}); err != nil {
			t.Fatal(err)
		}
		sock := serveAgent(t, dir, ring)
		bin := fakeSSH(t, dir, "identityagent "+sock)
		wantKeyError(t, checkKey(t, key, bin), "does not hold it")
		if err := ring.Add(agent.AddedKey{PrivateKey: other}); err != nil {
			t.Fatal(err)
		}
		if err := checkKey(t, key, bin); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("agent holds another key", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		key, _ := keyFile(t, dir, "pass")
		_, other, _ := ed25519.GenerateKey(rand.Reader)
		ring := agent.NewKeyring()
		if err := ring.Add(agent.AddedKey{PrivateKey: other}); err != nil {
			t.Fatal(err)
		}
		sock := serveAgent(t, dir, ring)
		wantKeyError(t, checkKey(t, key, fakeSSH(t, dir, "identityagent "+sock)), "does not hold it", "SSH_AUTH_SOCK="+sock+" ssh-add "+key)
	})
	t.Run("IdentityAgent none", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		key, _ := keyFile(t, dir, "pass")
		wantKeyError(t, checkKey(t, key, fakeSSH(t, dir, "identityagent none")), "sets IdentityAgent none", "take IdentityAgent none out", "ssh-add "+key)
	})
	t.Run("agent not running", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		key, _ := keyFile(t, dir, "pass")
		gone := filepath.Join(dir, "gone.sock")
		wantKeyError(t, checkKey(t, key, fakeSSH(t, dir, "identityagent "+gone)), "no ssh agent answers at "+gone, "ssh-agent -a "+gone, "SSH_AUTH_SOCK="+gone+" ssh-add")
	})
	t.Run("an empty agent may be locked", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		key, _ := keyFile(t, dir, "pass")
		sock := serveAgent(t, dir, agent.NewKeyring())
		wantKeyError(t, checkKey(t, key, fakeSSH(t, dir, "identityagent "+sock)), "does not hold it", "ssh-add -X")
	})
	t.Run("a path with a space and shell characters", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), "my keys (vm)")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		key, _ := keyFile(t, dir, "pass")
		// The fake ssh refuses an unquoted IdentityFile holding a space, as ssh does.
		bin := filepath.Join(dir, "ssh")
		testutil.WriteExecutable(t, bin, "#!/bin/sh\nfor a; do case $a in IdentityFile=\\\"*\\\") ;; IdentityFile=*\\ *) exit 255;; esac; done\nprintf 'identityagent none\\n'\n")
		wantKeyError(t, checkKey(t, key, bin), "ssh-add "+ShellJoin([]string{key}))
	})
	t.Run("a path with a double quote", func(t *testing.T) {
		t.Parallel()
		dir := filepath.Join(t.TempDir(), `a"b`)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		key, _ := keyFile(t, dir, "pass")
		if err := checkKey(t, key, fakeSSH(t, dir, "identityagent none")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("agent named by a variable", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		key, _ := keyFile(t, dir, "pass")
		for _, v := range []string{"$STOWAGE_TEST_NO_SUCH_AGENT", "${STOWAGE_TEST_NO_SUCH_AGENT}"} {
			wantKeyError(t, checkKey(t, key, fakeSSH(t, dir, "identityagent "+v)), "STOWAGE_TEST_NO_SUCH_AGENT is not set", `export STOWAGE_TEST_NO_SUCH_AGENT="$SSH_AUTH_SOCK"`)
		}
	})
	// GSSAPI and host-based logins do not count: the VM takes public keys alone.
	t.Run("its own identityfile line", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		key, _ := keyFile(t, dir, "pass")
		wantKeyError(t, checkKey(t, key, fakeSSH(t, dir, "identityfile "+key+"\nidentityagent none\ngssapiauthentication yes\nhostbasedauthentication yes\npkcs11provider none")), "IdentityAgent none")
	})
	// Unsure: ssh's run says what it met.
	for name, lines := range map[string]string{
		"ssh -G fails":          "fail",
		"a % token":             "identityagent ~/.ssh/%d.sock",
		"a variable in a path":  "identityagent ${XDG_RUNTIME_DIR}/agent.sock",
		"another identity file": "identityagent none\nidentityfile /k/other",
		"a certificate file":    "identityagent none\ncertificatefile /k/cert.pub",
		"macOS's keychain":      "identityagent none\nusekeychain yes",
		"a PKCS#11 provider":    "identityagent none\npkcs11provider /usr/lib/p11.so",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			key, _ := keyFile(t, dir, "pass")
			if err := checkKey(t, key, fakeSSH(t, dir, lines)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Without identityagent, ssh uses SSH_AUTH_SOCK; one under ~ is the home's (sets the environment:
// no t.Parallel).
func TestCheckKeyAuthSock(t *testing.T) {
	dir := t.TempDir()
	key, priv := keyFile(t, dir, "pass")
	bin := fakeSSH(t, dir, "forwardagent no")
	t.Setenv("SSH_AUTH_SOCK", "")
	wantKeyError(t, checkKey(t, key, bin), "SSH_AUTH_SOCK is not set", "ssh-add "+key)
	ring := agent.NewKeyring()
	if err := ring.Add(agent.AddedKey{PrivateKey: priv}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_AUTH_SOCK", serveAgent(t, dir, ring))
	if err := checkKey(t, key, bin); err != nil {
		t.Fatal(err)
	}
	// identityagent under ~ (an ssh that does not expand it in -G) is the passwd home's, never
	// $HOME's.
	home := func(d string) {
		homeDir = func() (string, error) { return d, nil }
	}
	defer func() { homeDir = func() (string, error) { return passwdHome() } }()
	t.Setenv("HOME", t.TempDir())
	home(dir)
	if err := checkKey(t, key, fakeSSH(t, dir, "identityagent ~/agent.sock")); err != nil {
		t.Fatal(err)
	}
	home(t.TempDir())
	t.Setenv("HOME", dir)
	wantKeyError(t, checkKey(t, key, fakeSSH(t, dir, "identityagent ~/agent.sock")), "no ssh agent answers", "ssh-agent -a ")
	// A key file under ~ is read there, and ssh -G's line for it, as given or expanded, is the
	// key's own.
	home(dir)
	t.Setenv("HOME", t.TempDir())
	for _, line := range []string{"identityfile " + key, "identityfile ~/id"} {
		wantKeyError(t, checkKey(t, "~/id", fakeSSH(t, dir, line+"\nidentityagent none")), "~/id needs a passphrase", "ssh-add ~/id")
	}
}

func passwdHome() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}

// On Windows ssh's agent is a named pipe, which the check does not reach: it goes on (sets goos:
// no t.Parallel).
func TestCheckKeyWindows(t *testing.T) {
	dir := t.TempDir()
	key, _ := keyFile(t, dir, "pass")
	bin := fakeSSH(t, dir, "identityagent none")
	wantKeyError(t, checkKey(t, key, bin), "IdentityAgent none")
	goos = "windows"
	defer func() { goos = runtime.GOOS }()
	if err := checkKey(t, key, bin); err != nil {
		t.Fatal(err)
	}
}

// An encrypted PEM key carries no public key: its .pub gives it, and without one ssh cannot match
// it with an agent's.
func TestCheckKeyLegacyPEM(t *testing.T) {
	t.Parallel()
	pemKey, err := os.ReadFile("testdata/legacy-encrypted.pem")
	if err != nil {
		t.Fatal(err)
	}
	pubLine, err := os.ReadFile("testdata/legacy-encrypted.pem.pub")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "id")
	if err := os.WriteFile(key, pemKey, 0o600); err != nil {
		t.Fatal(err)
	}
	bin := fakeSSH(t, dir, "identityagent none")
	wantKeyError(t, checkKey(t, key, bin), "ssh-keygen -y -f "+key)
	if err := os.WriteFile(key+".pub", pubLine, 0o644); err != nil {
		t.Fatal(err)
	}
	wantKeyError(t, checkKey(t, key, bin), "IdentityAgent none")
}
