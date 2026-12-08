package installer

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestVSphereArgv(t *testing.T) {
	t.Parallel()
	const vm, uuid = "vm-42", "4231b0a6-1111-2222-3333-444455556666"
	for _, c := range []struct {
		a    VSphereArgs
		want string
	}{
		{VSphereArgs{VM: vm, UUID: uuid, Timeout: 2 * time.Minute}, "ctl vm vsphere power --vm vm-42 --uuid " + uuid + " --timeout 2m0s --json"},
		{VSphereArgs{Power: "on", VM: vm, UUID: uuid, ShutdownTimeout: "90s", Force: false}, "ctl vm vsphere power on --vm vm-42 --uuid " + uuid + " --json"},
		{VSphereArgs{Power: "off", VM: vm, UUID: uuid, ShutdownTimeout: "90s", Force: true, Timeout: time.Hour}, "ctl vm vsphere power off --vm vm-42 --uuid " + uuid + " --shutdown-timeout 90s --timeout 1h0m0s --json"},
		{VSphereArgs{Power: "off", VM: vm, UUID: uuid, Force: false}, "ctl vm vsphere power off --vm vm-42 --uuid " + uuid + " --force=false --json"},
	} {
		if got := strings.Join(c.a.Argv("ctl"), " "); got != c.want {
			t.Errorf("%+v:\n got %s\nwant %s", c.a, got, c.want)
		}
	}
}

func TestParseVSpherePower(t *testing.T) {
	t.Parallel()
	machine, err := os.ReadFile(filepath.Join("testdata", "machine", "vm-vsphere-power.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseVSpherePower(machine, nil, 0); err == nil || !strings.Contains(err.Error(), `power_state "power_state"`) {
		t.Fatalf("Stowage's object of field names: %v", err) // its fields decode; its power_state is a name
	}
	ok := `{"format":1,"vm":"vm-42","uuid":"u","power_state":"off","forced":true,"later":"a field this provider does not read"}`
	p, err := ParseVSpherePower([]byte(ok+"\n"), []byte("vm-42: forced off: the guest's shutdown ran out of time\n"), 0)
	if err != nil || p.PowerState != "off" || !*p.Forced || p.Log != "vm-42: forced off: the guest's shutdown ran out of time" {
		t.Fatalf("%+v %v", p, err)
	}
	for _, s := range []string{"on", "suspended", "absent"} {
		if p, err := ParseVSpherePower([]byte(`{"format":1,"power_state":"`+s+`","forced":false}`), nil, 0); err != nil || p.PowerState != s {
			t.Errorf("%s: %+v %v", s, p, err)
		}
	}
	for name, c := range map[string]struct {
		stdout, stderr string
		exit           int
		want           []string
	}{
		"format 2":           {stdout: `{"format":2,"power_state":"on","forced":false}`, want: []string{"format 2 is newer", "upgrade terraform-provider-stowage"}},
		"no format":          {stdout: `{"power_state":"on","forced":false}`, want: []string{"no format"}},
		"no object":          {stdout: "  \n", want: []string{"no object", "breaks the machine interface"}},
		"not json":           {stdout: "vm-42: on\n", want: []string{"vm vsphere power --json", "breaks the machine interface"}},
		"data after":         {stdout: `{"format":1,"power_state":"on","forced":false} {}`, want: []string{"data after the JSON object"}},
		"wrong type":         {stdout: `{"format":1,"power_state":"on","forced":"no"}`, want: []string{"forced"}},
		"no forced":          {stdout: `{"format":1,"power_state":"on"}`, want: []string{"no forced"}},
		"another state":      {stdout: `{"format":1,"power_state":"paused","forced":false}`, want: []string{`power_state "paused"`}},
		"refused":            {stderr: "error: VSPHERE_SERVER is not set\n", exit: 3, want: []string{"vm vsphere power refused: VSPHERE_SERVER is not set"}},
		"refused, no stderr": {exit: 3, want: []string{"refused: no message on standard error"}},
		"failed":             {stdout: `{"format":1,"power_state":"on","forced":false}`, stderr: "error: the login was refused\n", exit: 1, want: []string{"vm vsphere power failed (exit 1)", "error: the login was refused"}},
		"an older installer": {stderr: "error: unknown flag: --vm\n", exit: 1, want: []string{"has no vm vsphere power", "Stowage 0.61.0 or later"}},
		"an older, command":  {stderr: "error: unknown command \"vsphere\" for \"notes-stow vm\"\n", exit: 1, want: []string{"has no vm vsphere power"}},
	} {
		_, err := ParseVSpherePower([]byte(c.stdout), []byte(c.stderr), c.exit)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %q lacks %q", name, err, w)
			}
		}
		var r *RefusedError
		if errors.As(err, &r) != (c.exit == 3) {
			t.Errorf("%s: a refusal is exit 3 alone: %T", name, err)
		}
		var f *FormatError
		if errors.As(err, &f) != slices.Contains([]string{"format 2", "no format"}, name) {
			t.Errorf("%s: %T", name, err)
		}
	}
}
