package provider

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/norvexlabs/terraform-provider-stowage/internal/testutil"
)

// destroyStep is the TrueNAS guide's destroy-time step: the command of its `when = destroy`
// provisioner, the heredoc's indentation taken off.
func destroyStep(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../examples/guides/truenas-vm/main.tf")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)when\s+=\s+destroy\s+command\s+=\s+<<-EOT\n(.*?)\n\s*EOT`).FindStringSubmatch(string(b))
	if m == nil {
		t.Fatal("no destroy-time heredoc in the TrueNAS guide")
	}
	lines := strings.Split(m[1], "\n")
	indent := len(lines[0]) - len(strings.TrimLeft(lines[0], " "))
	for i, l := range lines {
		lines[i] = strings.TrimPrefix(l, strings.Repeat(" ", indent))
	}
	return strings.Join(lines, "\n")
}

// The TrueNAS guide's destroy step refuses, naming how to fetch it again, an installer that is
// not on this machine; one that is, it runs.
func TestTrueNASDestroyStepNeedsItsInstaller(t *testing.T) {
	t.Parallel()
	step := destroyStep(t)
	dir := t.TempDir()
	run := func(ctl string) (string, error) {
		cmd := exec.Command("sh", "-c", step)
		cmd.Env = append(os.Environ(), "CTL="+ctl, "VM_ID=7")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := run(filepath.Join(dir, "gone-stow"))
	if err == nil || !strings.Contains(out, "is not on this machine") || !strings.Contains(out, "tofu apply -refresh-only") {
		t.Fatalf("a missing installer: %v %q", err, out)
	}
	ctl := filepath.Join(dir, "notes-stow")
	testutil.WriteExecutable(t, ctl, "#!/bin/sh\necho \"ran $* for $VM_ID\"\n")
	if out, err := run(ctl); err != nil || strings.TrimSpace(out) != "ran vm truenas stop for 7" {
		t.Fatalf("the installer there: %v %q", err, out)
	}
}

// tfBlocks are the bodies of the blocks of tf that open with header (`resource "x" "y" {`) at the
// start of a line, the file's first included, each up to the closing brace at the start of a line.
func tfBlocks(t *testing.T, tf, header string) []string {
	t.Helper()
	var out []string
	rest := "\n" + tf
	for {
		i := strings.Index(rest, "\n"+header+"\n")
		if i < 0 {
			return out
		}
		body := rest[i+len(header)+2:]
		end := strings.Index(body, "\n}\n")
		if end < 0 {
			t.Fatalf("%s is not closed", header)
		}
		out = append(out, body[:end])
		rest = body[end:]
	}
}

// tfBlock is the body of tf's one block that opens with header.
func tfBlock(t *testing.T, tf, header string) string {
	t.Helper()
	b := tfBlocks(t, tf, header)
	if len(b) != 1 {
		t.Fatalf("%d blocks %s", len(b), header)
	}
	return b[0]
}

// uncommented is tf without its comments: from a # or // outside a string to the end of its line.
func uncommented(tf string) string {
	var b strings.Builder
	for _, line := range strings.Split(tf, "\n") {
		quoted, escaped := false, false
		for i := 0; i < len(line); i++ {
			c := line[i]
			switch {
			case escaped:
				escaped = false
			case quoted && c == '\\':
				escaped = true
			case c == '"':
				quoted = !quoted
			case !quoted && (c == '#' || c == '/' && strings.HasPrefix(line[i:], "//")):
				line = line[:i]
			}
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

// The VMware guide's power follows the VM: any planned update or replacement of the VM (whose
// update vSphere powers on) makes stowage_vm_power again in the same apply, which sets the power
// asked; and the VM's own arguments read no power — var.power, stowage_vm_power, or a local
// reading either, at any depth — so a power plan changes no VM and makes nothing again. A mock
// cannot show either (tests/plan.tftest.hcl).
func TestVMwareGuidePowerFollowsTheVM(t *testing.T) {
	t.Parallel()
	if b := tfBlock(t, "locals {\n  a = 1 # \"#\" \n}\n", "locals {"); uncommented(b) != "  a = 1 \n" {
		t.Fatalf("a block on the first line: %q", b)
	}
	dir := "../../examples/guides/vmware-vm/"
	files, err := filepath.Glob(dir + "*.tf")
	if err != nil || len(files) == 0 {
		t.Fatalf("%v %v", files, err)
	}
	all := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		all[filepath.Base(f)] = uncommented(string(b))
	}
	power := tfBlock(t, all["stowage.tf"], `resource "stowage_vm_power" "vm" {`)
	if !regexp.MustCompile(`(?m)^    replace_triggered_by = \[vsphere_virtual_machine\.vm\]\s*$`).MatchString(power) {
		t.Errorf("stowage_vm_power is not made again by a change of the VM:\n%s", power)
	}
	// Each local's expression: from its name, at the block's first indentation, to the next.
	locals := map[string]string{}
	attr := regexp.MustCompile(`(?m)^  ([A-Za-z_][A-Za-z0-9_-]*)\s*=`)
	for _, tf := range all {
		for _, body := range tfBlocks(t, tf, "locals {") {
			at := attr.FindAllStringSubmatchIndex(body, -1)
			for i, m := range at {
				end := len(body)
				if i+1 < len(at) {
					end = at[i+1][0]
				}
				locals[body[m[2]:m[3]]] = body[m[1]:end]
			}
		}
	}
	reads := []string{`\bvar\.power\b`, `\bstowage_vm_power\b`}
	for changed := true; changed; {
		changed = false
		re := regexp.MustCompile(strings.Join(reads, "|"))
		for name, expr := range locals {
			if re.MatchString(expr) {
				reads = append(reads, `\blocal\.`+regexp.QuoteMeta(name)+`\b`)
				delete(locals, name)
				changed = true
			}
		}
	}
	vm := tfBlock(t, all["vm.tf"], `resource "vsphere_virtual_machine" "vm" {`)
	if m := regexp.MustCompile(strings.Join(reads, "|")).FindString(vm); m != "" {
		t.Errorf("the VM's arguments read the power (%s), which a power plan would change", m)
	}
}
