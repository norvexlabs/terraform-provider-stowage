package installer

import (
	"encoding"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// machineFiles are Stowage's machine objects as files (its internal/install/testdata/machine, every
// field set, copied here byte-identical: test/stack-sync.sh compares them), each with the type this
// provider decodes it into and the keys that type reads which this file may lack: a key another
// shape's status prints (Status reads every shape's; VMStatus embeds it), or a release's installer,
// which status prints and describe, a result, an event or a VM's status do not; host-key's keys of
// format 1, which an installer built before Stowage 0.64.0 prints in place of host_keys.
var machineFiles = map[string]struct {
	typ    any
	absent []string
}{
	"describe":        {typ: Describe{}, absent: []string{".release.installer"}},
	"status-docker":   {typ: Status{}, absent: []string{".helm"}},
	"status-k8s":      {typ: Status{}, absent: []string{".restore_awaited", ".made_again", ".volumes_split", ".short_name", ".address", ".registry_ca"}},
	"status-vm":       {typ: VMStatus{}, absent: []string{".helm", ".installed.installer", ".os.installer", ".failed_boot.release.installer"}},
	"status-refused":  {typ: refusedDoc{}},
	"result":          {typ: Result{}, absent: []string{".release.installer"}},
	"kit-create":      {typ: IssuedKit{}},
	"vm-seed":         {typ: Seed{}},
	"vm-host-key":     {typ: hostKeyResult{}, absent: []string{".public_key", ".public_key_p384"}},
	"vm-ssh-allow":    {typ: SSHAllow{}},
	"backup-settings": {typ: BackupSettings{}},
	"updates":         {typ: updatesDoc{}},
	"vm-network":      {typ: networkDoc{}},
	"vm-event":        {typ: Event{}, absent: []string{".release.installer"}},
}

// Every key the provider reads is one Stowage prints, with a value of the type it reads: a field
// renamed or retyped on either side fails here, not on an operator's apply. A key listed absent
// for a file must be absent from it (else the list says more than it should).
func TestMachineObjectsAsStowagePrintsThem(t *testing.T) {
	t.Parallel()
	for name, m := range machineFiles {
		b, err := os.ReadFile(filepath.Join("testdata", "machine", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		v := reflect.New(reflect.TypeOf(m.typ))
		if err := json.Unmarshal(b, v.Interface()); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var doc any
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		var missing []string
		unprinted(t, reflect.TypeOf(m.typ), doc, "", &missing)
		for _, k := range missing {
			if !slices.Contains(m.absent, k) {
				t.Errorf("%s: the provider reads %s, which Stowage does not print", name, k)
			}
		}
		for _, k := range m.absent {
			if !slices.Contains(missing, k) {
				t.Errorf("%s: %s is listed absent and is printed (or not read): take it out of the list", name, k)
			}
		}
	}
	files, err := filepath.Glob(filepath.Join("testdata", "machine", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if _, ok := machineFiles[strings.TrimSuffix(filepath.Base(f), ".json")]; !ok {
			t.Errorf("%s is read by no test: remove it, or name its type in machineFiles", f)
		}
	}
}

// unprinted adds to missing the JSON keys typ reads that doc does not hold, at path: through
// structs (an embedded one's fields as its own), the pointers to them, each element of a list and
// each value of a map. An empty list or map fails the test: the files set every field.
func unprinted(t *testing.T, typ reflect.Type, doc any, path string, missing *[]string) {
	t.Helper()
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	// A type decoding itself (json.RawMessage, time.Time, a custom one) or []byte (base64) reads
	// one JSON value as it wants: its key's presence is all there is to check.
	if typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.Uint8 || reflect.PointerTo(typ).Implements(reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()) ||
		reflect.PointerTo(typ).Implements(reflect.TypeOf((*encoding.TextUnmarshaler)(nil)).Elem()) {
		return
	}
	switch typ.Kind() {
	case reflect.Struct:
		obj, ok := doc.(map[string]any)
		if !ok {
			t.Errorf("%s: not an object", path)
			return
		}
		for i := range typ.NumField() {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if f.Anonymous && name == "" {
				unprinted(t, f.Type, doc, path, missing)
				continue
			}
			if !f.IsExported() || name == "-" {
				continue
			}
			if name == "" {
				name = f.Name
			}
			v, ok := obj[name]
			if !ok {
				*missing = append(*missing, path+"."+name)
				continue
			}
			unprinted(t, f.Type, v, path+"."+name, missing)
		}
	case reflect.Slice:
		list, _ := doc.([]any)
		if len(list) == 0 {
			t.Errorf("%s: an empty list, where the file sets every field", path)
		}
		for i, e := range list {
			unprinted(t, typ.Elem(), e, path+"["+strconv.Itoa(i)+"]", missing)
		}
	case reflect.Map:
		m, _ := doc.(map[string]any)
		if len(m) == 0 {
			t.Errorf("%s: an empty map, where the file sets every field", path)
		}
		for k, v := range m {
			unprinted(t, typ.Elem(), v, path+"."+k, missing)
		}
	}
}
