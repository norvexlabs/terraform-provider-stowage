package target

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/norvexlabs/terraform-provider-stowage/internal/testutil"
)

const edKey = "AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"

func TestParseKnownHostsLine(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		"host.example ssh-ed25519 " + edKey,
		"[10.0.0.5]:2222 ssh-ed25519 " + edKey + " root@vm",
		"|1|abc=|def= ssh-ed25519 " + edKey,
		"ssh-ed25519 " + edKey,
		"  host ssh-ed25519 " + edKey + "  \n",
	} {
		k, err := ParseKnownHostsLine(line)
		if err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if k.Type != "ssh-ed25519" || k.Key != edKey {
			t.Fatalf("%q: got %+v", line, k)
		}
		if got := k.KnownHostsFile(); got != HostKeyAlias+" ssh-ed25519 "+edKey+"\n" {
			t.Fatalf("%q: file %q", line, got)
		}
	}
	for line, want := range map[string]string{
		"host ecdsa-sha2-nistp384 " + edKey:      "the key is not a ecdsa-sha2-nistp384 key",
		"host ssh-ed25519 AAAAB3NzaC1yc2E=":      "the key is not a ssh-ed25519 key",
		"host ssh-ed25519 AAAA/////w==":          "the key is not a ssh-ed25519 key",
		"":                                       "empty",
		"host ssh-ed25519 " + edKey + "\nx":      "more than one line",
		"@cert-authority * ssh-ed25519 " + edKey: "marker",
		"@revoked host ssh-ed25519 " + edKey:     "marker",
		"host ssh-dss " + edKey:                  "unknown key type",
		"host ssh-ed25519":                       "want",
		"host ssh-ed25519 not*base64":            "not base64",
	} {
		_, err := ParseKnownHostsLine(line)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: got %v, want %q", line, err, want)
		}
	}
}

// The trust options are Stowage's own ssh's (its sshArgsChecking), so both reach a host the same
// way: the pinned key alone, from the private file, no other source of trust.
func TestSSHArgvIsStrict(t *testing.T) {
	t.Parallel()
	s := SSH{Host: "app.example", Port: 2222, User: "ops", KeyFile: "/keys/id"}
	argv := s.Argv("/priv/known_hosts", "sh -c 'x'")
	joined := strings.Join(argv, " ")
	var got []string
	for i, a := range argv {
		if a == "--" {
			break
		}
		if a == "-o" && i+1 < len(argv) && !strings.HasPrefix(argv[i+1], "ConnectTimeout=") {
			got = append(got, argv[i+1])
		}
	}
	want := []string{
		"BatchMode=yes",
		"StrictHostKeyChecking=yes",
		`UserKnownHostsFile="/priv/known_hosts"`,
		"GlobalKnownHostsFile=/dev/null",
		"HashKnownHosts=no",
		"KnownHostsCommand=none",
		"HostKeyAlias=" + HostKeyAlias,
		"CheckHostIP=no",
		"UpdateHostKeys=no",
		"VerifyHostKeyDNS=no",
		"ControlMaster=no",
		"ControlPath=none",
		"IdentitiesOnly=yes",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("options %q\nwant %q", got, want)
	}
	if !strings.Contains(joined, " -p 2222 ") || !strings.Contains(joined, " -l ops ") || !strings.Contains(joined, " -i /keys/id ") {
		t.Errorf("port, user or key missing: %s", joined)
	}
	if got := argv[len(argv)-3:]; !slices.Equal(got, []string{"--", "app.example", "sh -c 'x'"}) {
		t.Errorf("tail %q: want -- host command", got)
	}
	// No key file: the agent, and no IdentitiesOnly that would hide its keys.
	agent := SSH{Host: "h", User: "u"}.Argv("/k", "true")
	if slices.Contains(agent, "-i") || slices.Contains(agent, "IdentitiesOnly=yes") || !slices.Contains(agent, "22") {
		t.Errorf("agent argv %q", agent)
	}
}

// probedSSH is an ssh that, given -G, exits with gExit and gErr when its options hold
// KnownHostsCommand=none (any options otherwise, when always), else 0; run without -G, it
// prints "khc=yes" or "khc=no" for that option and writes ran in dir.
func probedSSH(t *testing.T, gExit int, gErr string, always bool) (SSH, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "ssh")
	cond := `[ "$khc" = yes ]`
	if always {
		cond = "true"
	}
	testutil.WriteExecutable(t, bin, "#!/bin/sh\ng=no khc=no\nfor a; do case $a in -G) g=yes;; KnownHostsCommand=none) khc=yes;; esac; done\n"+
		"if [ $g = yes ]; then if "+cond+"; then echo '"+gErr+"' >&2; exit "+strconv.Itoa(gExit)+"; fi; exit 0; fi\n"+
		"touch \""+dir+"/ran\"\necho khc=$khc\n")
	return SSH{Host: "h", User: "u", KnownHostsLine: "h ssh-ed25519 " + edKey, Binary: bin}, filepath.Join(dir, "ran")
}

// An ssh that does not know KnownHostsCommand (before OpenSSH 8.5), which it then never runs,
// connects without it; one that knows it keeps it.
func TestSSHProbeDropsKnownHostsCommandOnOldSSH(t *testing.T) {
	t.Parallel()
	old, _ := probedSSH(t, 255, "command-line line 0: Bad configuration option: knownhostscommand", false)
	out, _, exit, err := old.Run(context.Background(), []string{"true"}, nil)
	if err != nil || exit != 0 || string(out) != "khc=no\n" {
		t.Fatalf("old ssh: %q %d %v", out, exit, err)
	}
	current, _ := probedSSH(t, 255, "command-line line 0: Bad configuration option: controlpath", false)
	testutil.WriteExecutable(t, current.Binary, "#!/bin/sh\nfor a; do case $a in -G) exit 0;; esac; done\nfor a; do case $a in KnownHostsCommand=none) echo khc=yes; exit 0;; esac; done\necho khc=no\n")
	out, _, exit, err = current.Run(context.Background(), []string{"true"}, nil)
	if err != nil || exit != 0 || string(out) != "khc=yes\n" {
		t.Fatalf("current ssh: %q %d %v", out, exit, err)
	}
}

// Any other option ssh does not read refuses the run before it connects, naming the fix; so does
// an ssh still refusing once KnownHostsCommand is out.
func TestSSHProbeRefusesOtherOptions(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err    string
		always bool
	}{
		"another option":     {"command-line line 0: Bad configuration option: controlpath", false},
		"refused without it": {"command-line line 0: Bad configuration option: knownhostscommand", true},
	} {
		s, ran := probedSSH(t, 255, c.err, c.always)
		_, _, exit, err := s.Run(context.Background(), []string{"true"}, nil)
		if err == nil || exit != -1 || !strings.Contains(err.Error(), "ssh -G exited 255") || !strings.Contains(err.Error(), "~/.ssh/config") {
			t.Errorf("%s: %d %v", name, exit, err)
		}
		if _, err := os.Stat(ran); err == nil {
			t.Errorf("%s: ssh connected after its options were refused", name)
		}
	}
}

// No ssh: said so, naming what reaches the host.
func TestSSHMissing(t *testing.T) {
	t.Parallel()
	s := SSH{Host: "h", User: "u", KnownHostsLine: "h ssh-ed25519 " + edKey, Binary: "stowage-test-no-such-ssh"}
	if _, _, _, err := s.Run(context.Background(), []string{"true"}, nil); err == nil || !strings.Contains(err.Error(), "ssh is not installed") {
		t.Fatalf("%v", err)
	}
}

// Only ssh's options lose KnownHostsCommand: the words after "--" are kept as they are.
func TestWithoutKnownHostsCommand(t *testing.T) {
	t.Parallel()
	got := withoutKnownHostsCommand([]string{"ssh", "-o", "A=b", "-o", "KnownHostsCommand=none", "-p", "22", "--", "h", "-o", "KnownHostsCommand=none"})
	if want := []string{"ssh", "-o", "A=b", "-p", "22", "--", "h", "-o", "KnownHostsCommand=none"}; !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}

func TestSSHValidate(t *testing.T) {
	t.Parallel()
	good := SSH{Host: "h", User: "u", KnownHostsLine: "h ssh-ed25519 " + edKey}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]SSH{
		"host option": {Host: "-oProxyCommand=x", User: "u", KnownHostsLine: good.KnownHostsLine},
		"empty host":  {User: "u", KnownHostsLine: good.KnownHostsLine},
		"user option": {Host: "h", User: "-x", KnownHostsLine: good.KnownHostsLine},
		"no key":      {Host: "h", User: "u"},
		"bad port":    {Host: "h", User: "u", Port: 70000, KnownHostsLine: good.KnownHostsLine},
		"key %":       {Host: "h", User: "u", KeyFile: "/k/100%done/id", KnownHostsLine: good.KnownHostsLine},
		"key $":       {Host: "h", User: "u", KeyFile: "/k/${HOME}/id", KnownHostsLine: good.KnownHostsLine},
	} {
		if err := s.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The command line a remote shell splits must give back argv exactly.
func TestShellJoinRoundTrips(t *testing.T) {
	t.Parallel()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	argv := []string{"printf", `%s\n`, "plain", "it's", `$HOME`, "a b", "`id`", "", "A=b", "~", "*", "x;y", "-n"}
	out, err := exec.Command(sh, "-c", ShellJoin(argv)).Output()
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join(argv[2:], "\n") + "\n"
	if string(out) != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

func TestLocalRun(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	out, errOut, exit, err := Local{}.Run(context.Background(), []string{"sh", "-c", "cat; echo e >&2; exit 3"}, []byte("in"))
	if err != nil || exit != 3 || string(out) != "in" || string(errOut) != "e\n" {
		t.Fatalf("got %q %q %d %v", out, errOut, exit, err)
	}
	if _, _, exit, err := (Local{}).Run(context.Background(), []string{"/nonexistent/prog"}, nil); err == nil || exit != -1 {
		t.Fatalf("missing program: exit %d err %v", exit, err)
	}
}

// A run cut by its context returns once the program is killed, even when a program it started
// keeps the output open (it sets waitDelay: no t.Parallel).
func TestRunCutByItsContextReturns(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	defer func(d time.Duration) { waitDelay = d }(waitDelay)
	waitDelay = 50 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	// sh is killed; the sleep it started holds stdout for 3 seconds.
	_, _, exit, err := Local{}.Run(ctx, []string{"sh", "-c", "sleep 3; true"}, nil)
	if err == nil || exit != -1 {
		t.Fatalf("a run cut by its context: exit %d err %v", exit, err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("the run returned after %v, held by the output its child kept open", d)
	}
}

// A program that exits while one it started keeps the output open keeps its exit status (it
// sets waitDelay: no t.Parallel).
func TestRunExitedKeepsItsStatus(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	defer func(d time.Duration) { waitDelay = d }(waitDelay)
	waitDelay = 50 * time.Millisecond
	start := time.Now()
	out, _, exit, err := Local{}.Run(context.Background(), []string{"sh", "-c", "echo done; sleep 3 & exit 0"}, nil)
	if err != nil || exit != 0 || string(out) != "done\n" {
		t.Fatalf("got %q exit %d err %v", out, exit, err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("the run returned after %v, held by the output its child kept open", d)
	}
}

func TestCappedOutput(t *testing.T) {
	t.Parallel()
	var c capped
	c.Write(make([]byte, MaxOutput-1))
	c.Write([]byte("abc"))
	if got := c.Bytes(); len(got) != MaxOutput+len("\n[output truncated]\n") {
		t.Fatalf("len %d", len(got))
	}
}

// Run hands ssh a private known_hosts file holding the pinned key alone, under the alias, and the
// standard input; the file is gone afterwards.
func TestSSHRunWritesPinnedKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fake := filepath.Join(dir, "ssh")
	script := "#!/bin/sh\nfor a; do case $a in UserKnownHostsFile=*) f=${a#UserKnownHostsFile=}; f=${f#\\\"}; f=${f%\\\"}; echo \"$f\"; cat \"$f\"; ls -l \"$f\" | cut -c1-10;; esac; done\neval \"last=\\${$#}\"; echo \"cmd=$last\"\ncat\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	s := SSH{Host: "h", User: "u", KnownHostsLine: "h ssh-ed25519 " + edKey, Binary: fake}
	out, _, exit, err := runScript(s, []string{"echo", "a b"}, []byte("secret-on-stdin"))
	if err != nil || exit != 0 {
		t.Fatalf("exit %d err %v", exit, err)
	}
	path, rest, _ := strings.Cut(string(out), "\n")
	want := HostKeyAlias + " ssh-ed25519 " + edKey + "\n-rw-------\ncmd=echo 'a b'\nsecret-on-stdin"
	if rest != want {
		t.Fatalf("got %q\nwant %q", rest, want)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("known_hosts directory %s left behind: %v", path, err)
	}
}

// Local leaves the variables Unset names out of the program's environment, and every other in.
func TestLocalUnset(t *testing.T) {
	t.Setenv("STOWAGE_TEST_GONE", "secret")
	t.Setenv("STOWAGE_TEST_KEPT", "kept")
	out, _, exit, err := Local{Unset: []string{"STOWAGE_TEST_GONE"}}.Run(context.Background(),
		[]string{"sh", "-c", `printf '%s|%s' "${STOWAGE_TEST_GONE-unset}" "${STOWAGE_TEST_KEPT-unset}"`}, nil)
	if err != nil || exit != 0 || string(out) != "unset|kept" {
		t.Fatalf("%q %d %v", out, exit, err)
	}
	out, _, _, _ = Local{}.Run(context.Background(), []string{"sh", "-c", `printf '%s' "${STOWAGE_TEST_GONE-unset}"`}, nil)
	if string(out) != "secret" {
		t.Fatalf("without Unset: %q", out)
	}
}

// Run pins the other keys the host may serve beside the first, each under the alias, and refuses
// one that does not parse before any connection.
func TestSSHRunPinsEveryKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fake := filepath.Join(dir, "ssh")
	script := "#!/bin/sh\nfor a; do case $a in UserKnownHostsFile=*) f=${a#UserKnownHostsFile=}; f=${f#\\\"}; f=${f%\\\"}; cat \"$f\";; esac; done\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	other := "AAAAC3NzaC1lZDI1NTE5AAAAIA6m3nbmS3rbQ6jH1gm8K07n6l9Tqv9c0vY2pY6J6oTd"
	s := SSH{Host: "h", User: "u", KnownHostsLine: "h ssh-ed25519 " + edKey, AlsoKnownHostsLines: []string{"vm-seed-host-key ssh-ed25519 " + other}, Binary: fake}
	out, _, _, err := runScript(s, []string{"true"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := HostKeyAlias + " ssh-ed25519 " + edKey + "\n" + HostKeyAlias + " ssh-ed25519 " + other + "\n"; string(out) != want {
		t.Fatalf("known_hosts %q, want %q", out, want)
	}
	s.AlsoKnownHostsLines = []string{"@revoked * ssh-ed25519 " + other}
	if _, _, _, err := s.Run(context.Background(), []string{"true"}, nil); err == nil {
		t.Fatal("a marker line among the other keys is taken")
	}
}

// runScript runs s, whose Binary is a script the test just wrote, again while exec reports it busy
// (ETXTBSY): a parallel test's fork may hold the descriptor the script was written through until
// its own exec closes it.
func runScript(s SSH, argv []string, stdin []byte) ([]byte, []byte, int, error) {
	for i := 0; ; i++ {
		out, errOut, exit, err := s.Run(context.Background(), argv, stdin)
		if err == nil || !strings.Contains(err.Error(), "text file busy") || i == 50 {
			return out, errOut, exit, err
		}
		time.Sleep(time.Millisecond)
	}
}

// A temporary directory whose path ssh would read as quoting or expand is refused, naming TMPDIR,
// before ssh runs.
func TestSSHRunRefusesTempDirSSHReads(t *testing.T) {
	for _, c := range []string{`"`, "%", "$", `\`} {
		s, ran := probedSSH(t, 0, "", false)
		dir := filepath.Join(t.TempDir(), "a"+c+"b")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMPDIR", dir)
		_, _, exit, err := s.Run(context.Background(), []string{"true"}, nil)
		if err == nil || exit != -1 || !strings.Contains(err.Error(), "set TMPDIR") {
			t.Errorf("%q: %d %v", c, exit, err)
		}
		if _, err := os.Stat(ran); err == nil {
			t.Errorf("%q: ssh ran", c)
		}
	}
}

// ssh reads the options once per program and host: a later run does not probe again, and keeps
// the verdict (KnownHostsCommand left out on an old ssh).
// A temporary path is checked as ssh reads it once its separators are /: Windows' \ are taken,
// a \ left on a system whose separator is / is refused, and so are ", % and $.
func TestReadableWith(t *testing.T) {
	t.Parallel()
	for path, ok := range map[string]bool{
		`C:\Users\op\AppData\Local\Temp\stowage-ssh-1\known_hosts`: true,
		`C:\Users\op%x\Temp\known_hosts`:                           false,
		`C:\Users\op"\Temp\known_hosts`:                            false,
	} {
		if err := readableWith(path, '\\'); (err == nil) != ok {
			t.Errorf("windows %s: %v", path, err)
		}
	}
	if err := readableWith(`/tmp/a\b/known_hosts`, '/'); err == nil {
		t.Error("a \\ on unix is taken")
	}
	if err := readableWith(`/tmp/stowage-ssh-1/known_hosts`, '/'); err != nil {
		t.Error(err)
	}
}

func TestSSHProbeOnce(t *testing.T) {
	t.Parallel()
	s, _ := probedSSH(t, 255, "command-line line 0: Bad configuration option: knownhostscommand", false)
	count := filepath.Join(filepath.Dir(s.Binary), "probes")
	testutil.WriteExecutable(t, s.Binary, "#!/bin/sh\nfor a; do case $a in -G) echo >> \""+count+"\"; for b; do case $b in KnownHostsCommand=none) echo 'Bad configuration option: knownhostscommand' >&2; exit 255;; esac; done; exit 0;; esac; done\nfor a; do case $a in KnownHostsCommand=none) echo khc=yes; exit 0;; esac; done\necho khc=no\n")
	for i := range 3 {
		out, _, exit, err := s.Run(context.Background(), []string{"true"}, nil)
		if err != nil || exit != 0 || string(out) != "khc=no\n" {
			t.Fatalf("run %d: %q %d %v", i, out, exit, err)
		}
	}
	if b, _ := os.ReadFile(count); strings.Count(string(b), "\n") != 2 {
		t.Fatalf("ssh -G ran %d times, want 2 (the first run's two reads)", strings.Count(string(b), "\n"))
	}
}

// A probe cut by its context says ssh's run was cut, not that ssh refused its options; a refusal
// is not kept, so every run probes again (and connects once the configuration is fixed).
func TestSSHProbeCutAndRefusalNotKept(t *testing.T) {
	t.Parallel()
	s, _ := probedSSH(t, 0, "", false)
	testutil.WriteExecutable(t, s.Binary, "#!/bin/sh\nexec sleep 5\n")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, _, _, err := s.Run(ctx, []string{"true"}, nil); err == nil || !strings.HasPrefix(err.Error(), "ssh: ") || strings.Contains(err.Error(), "ssh -G exited") {
		t.Fatalf("cut: %v", err)
	}
	r, ran := probedSSH(t, 255, "command-line line 0: Bad configuration option: controlpath", true)
	for i := range 2 {
		if _, _, _, err := r.Run(context.Background(), []string{"true"}, nil); err == nil || !strings.Contains(err.Error(), "ssh -G exited 255") {
			t.Fatalf("run %d: refused options taken: %v", i, err)
		}
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("ssh connected with options it refused")
	}
}

// The verdict is kept per host (its configuration's Host and Match blocks decide it): another host
// on the same ssh is probed.
func TestSSHProbePerHost(t *testing.T) {
	t.Parallel()
	s, _ := probedSSH(t, 0, "", false)
	count := filepath.Join(filepath.Dir(s.Binary), "probes")
	testutil.WriteExecutable(t, s.Binary, "#!/bin/sh\nfor a; do case $a in -G) echo >> \""+count+"\"; exit 0;; esac; done\n")
	for _, c := range []SSH{s, {Host: "other", User: s.User, KnownHostsLine: s.KnownHostsLine, Binary: s.Binary}, {Host: s.Host, User: s.User, Port: 2222, KnownHostsLine: s.KnownHostsLine, Binary: s.Binary}, s} {
		if _, _, _, err := c.Run(context.Background(), []string{"true"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(count); strings.Count(string(b), "\n") != 3 {
		t.Fatalf("ssh -G ran %d times, want 3", strings.Count(string(b), "\n"))
	}
}
