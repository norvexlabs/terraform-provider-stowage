package provider

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The TrueNAS guide stops its VM before its devices go: stowage_truenas_vm_stop depends on every
// truenas_vm_device the guide declares (OpenTofu destroys a resource before those it depends on),
// is made again with a new disk image (the old devices go then), and truenas_vm_power depends on
// it; no destroy-time provisioner runs an installer. A mock cannot show a destroy's order
// (tests/plan.tftest.hcl).
func TestTrueNASGuideStopsBeforeTheDevices(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../../examples/guides/truenas-vm/main.tf")
	if err != nil {
		t.Fatal(err)
	}
	tf := uncommented(string(b))
	stop := tfBlock(t, tf, `resource "stowage_truenas_vm_stop" "vm" {`)
	deps := regexp.MustCompile(`(?m)^\s*depends_on\s*=\s*\[([^\]]*)\]`).FindStringSubmatch(stop)
	if deps == nil {
		t.Fatal("stowage_truenas_vm_stop has no depends_on")
	}
	var named []string
	for _, d := range strings.Split(deps[1], ",") {
		named = append(named, strings.TrimSpace(d))
	}
	devices := regexp.MustCompile(`(?m)^resource "truenas_vm_device" "([^"]+)"`).FindAllStringSubmatch(tf, -1)
	if len(devices) == 0 {
		t.Fatal("no truenas_vm_device in the guide")
	}
	for _, d := range devices {
		if !slices.Contains(named, "truenas_vm_device."+d[1]) {
			t.Errorf("stowage_truenas_vm_stop does not depend on truenas_vm_device.%s: its destroy may come after that device's", d[1])
		}
	}
	if !regexp.MustCompile(`replace_triggered_by\s*=\s*\[terraform_data\.image_digest\]`).MatchString(stop) {
		t.Error("stowage_truenas_vm_stop is not made again with a new disk image: the old disk device would go with the VM running")
	}
	if !strings.Contains(tfBlock(t, tf, `resource "truenas_vm_power" "vm" {`), "depends_on = [stowage_truenas_vm_stop.vm]") {
		t.Error("truenas_vm_power does not depend on stowage_truenas_vm_stop")
	}
	if regexp.MustCompile(`when\s*=\s*destroy`).MatchString(tf) {
		t.Error("a destroy-time provisioner in the TrueNAS guide")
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
