package installer

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"

	"github.com/norvexlabs/terraform-provider-stowage/internal/target"
)

// VSphereMinStowage is the first Stowage release whose installers have `vm vsphere power`.
const VSphereMinStowage = "0.61.0"

// vspherePowerVerb names the command in errors.
const vspherePowerVerb = "vm vsphere power"

// VSpherePower is `<short>-stow vm vsphere power --json`: the VM's power state once the run is
// done (on, off, suspended; absent when its moid names no VM of its UUID, read alone), and whether
// the run forced it off. Log is the run's standard error (why it forced the VM off), not printed in
// the object.
type VSpherePower struct {
	Format     *int   `json:"format"`
	VM         string `json:"vm"`
	UUID       string `json:"uuid"`
	PowerState string `json:"power_state"`
	Forced     *bool  `json:"forced"`
	Log        string `json:"-"`
}

// VSphereArgs is one run of `vm vsphere power`: Power "on" or "off", or "" to read the state.
type VSphereArgs struct {
	Power string
	VM    string
	UUID  string
	// ShutdownTimeout ("" for the installer's default) and Force are off's alone.
	ShutdownTimeout string
	Force           bool
	// Timeout bounds the whole run (--timeout); 0 is the installer's default.
	Timeout time.Duration
}

// Argv is the command line of a run of ctl.
func (a VSphereArgs) Argv(ctl string) []string {
	argv := []string{ctl, "vm", "vsphere", "power"}
	if a.Power != "" {
		argv = append(argv, a.Power)
	}
	argv = append(argv, "--vm", a.VM, "--uuid", a.UUID)
	if a.Power == "off" {
		if a.ShutdownTimeout != "" {
			argv = append(argv, "--shutdown-timeout", a.ShutdownTimeout)
		}
		if !a.Force {
			argv = append(argv, "--force=false")
		}
	}
	if a.Timeout > 0 {
		argv = append(argv, "--timeout", a.Timeout.String())
	}
	return append(argv, "--json")
}

// RunVSpherePower runs a on r with the installer ctl and reads its outcome (ParseVSpherePower).
func RunVSpherePower(ctx context.Context, r target.Runner, ctl string, a VSphereArgs) (*VSpherePower, error) {
	argv := a.Argv(ctl)
	stdout, stderr, exit, err := r.Run(ctx, argv, nil)
	fields := map[string]any{"argv": strings.Join(argv, " "), "exit": exit, "stdout": head(stdout), "stderr": tail(stderr)}
	if err != nil {
		fields["error"] = err.Error()
	}
	tflog.Debug(ctx, "ran on this machine", fields)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", vspherePowerVerb, err)
	}
	return ParseVSpherePower(stdout, stderr, exit)
}

// ParseVSpherePower maps a run of `vm vsphere power --json` to its object: exit 0 and the one
// object (format, power_state one of on, off, suspended or absent, forced) is success; exit 3 is a
// refusal, its message the run's standard error (the command prints no refusal object), a
// *RefusedError; any other exit a *FailedError — naming the Stowage release that first has the
// command when the installer does not know it. Exit 0 without that object is a *FailedError
// naming the breach of the machine interface; an unknown format is a *FormatError.
func ParseVSpherePower(stdout, stderr []byte, exit int) (*VSpherePower, error) {
	const doc = vspherePowerVerb + " --json"
	switch {
	case exit == 3:
		// The installer prints its refusal as "error: <reason>" (its last line).
		lines := strings.Split(tail(stderr), "\n")
		for i, l := range lines {
			lines[i] = strings.TrimPrefix(l, "error: ")
		}
		reason := strings.Join(lines, "\n")
		if reason == "" {
			reason = "no message on standard error"
		}
		return nil, &RefusedError{Verb: vspherePowerVerb, Refusal: Refusal{Reason: reason}}
	case exit != 0 && (unknownFlag(stderr, exit, "--vm", "--uuid") || bytes.Contains(stderr, []byte(`unknown command "vsphere"`))):
		return nil, &FailedError{Verb: vspherePowerVerb, Exit: exit, Stderr: tail(stderr),
			Cause: fmt.Errorf("the installer has no %s (a release built before Stowage %s): give ctl_path the installer of a release built by Stowage %s or later — any such release's, as the command does not depend on the release: the ctl_path of a stowage_vm_seed of a newer release (a seed is made once, and keeps its first release's installer), or a path of your own", vspherePowerVerb, VSphereMinStowage, VSphereMinStowage)}
	case exit != 0:
		return nil, &FailedError{Verb: vspherePowerVerb, Exit: exit, Stderr: tail(stderr)}
	}
	breach := func(why error) error {
		return &FailedError{Verb: vspherePowerVerb, Exit: exit, Stderr: tail(stderr),
			Cause: fmt.Errorf("%w: the installer breaks the machine interface, whose exit 0 ends with one object alone on standard output", why)}
	}
	out := bytes.TrimSpace(stdout)
	if len(out) == 0 {
		return nil, breach(fmt.Errorf("%s: no object", doc))
	}
	var p VSpherePower
	if err := decodeOne(doc, out, &p); err != nil {
		return nil, breach(err)
	}
	if err := checkFormat(doc, p.Format); err != nil {
		return nil, err
	}
	switch p.PowerState {
	case "on", "off", "suspended", "absent":
	default:
		return nil, breach(fmt.Errorf("%s: power_state %q is none of on, off, suspended or absent", doc, p.PowerState))
	}
	if p.Forced == nil {
		return nil, breach(fmt.Errorf("%s: no forced", doc))
	}
	p.Log = tail(stderr)
	return &p, nil
}
