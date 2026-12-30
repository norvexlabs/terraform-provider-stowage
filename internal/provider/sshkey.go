package provider

import (
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/norvexlabs/terraform-provider-stowage/internal/target"
)

// PrivateKeyFileVar is the environment variable giving the SSH private key's path of every
// connection neither its resource nor the provider's configuration names one for.
const PrivateKeyFileVar = "STOWAGE_PRIVATE_KEY_FILE"

// Where a connection's key file was given (keyFile), beside PrivateKeyFileVar.
const (
	keyOfResource = "private_key_file"
	keyOfProvider = "the provider's private_key_file"
)

// errKeyUnknown is a connection whose key file is not known yet.
var errKeyUnknown = errors.New("private_key_file is not known yet")

// sshKey is the key file of the connections that name none: file, given by from ("" for none:
// ssh's agent and default keys), or unknown while the provider's private_key_file is.
type sshKey struct {
	file, from string
	unknown    bool
}

// defaultSSHKey is the provider's private_key_file (attr), else the environment's: a path ssh would
// misread refused in diags, where it was given.
func defaultSSHKey(attr types.String, getenv func(string) string, diags *diag.Diagnostics) sshKey {
	if attr.IsUnknown() {
		return sshKey{unknown: true}
	}
	if f := attr.ValueString(); f != "" {
		if err := target.ValidateKeyFile(f); err != nil {
			diags.AddAttributeError(path.Root("private_key_file"), "private_key_file ssh would misread", err.Error())
		}
		return sshKey{file: f, from: keyOfProvider}
	}
	f := getenv(PrivateKeyFileVar)
	if f == "" {
		return sshKey{}
	}
	if err := target.ValidateKeyFile(f); err != nil {
		diags.AddError(PrivateKeyFileVar+" ssh would misread", err.Error())
	}
	return sshKey{file: f, from: PrivateKeyFileVar}
}

// keyFile is the key file a connection to host logs in with, and where it was given: own, the
// resource's private_key_file, else the provider's or the environment's (SSHKey); "" for none, and
// for this machine (no host). Every SSH connection takes its key from here. It is never written to
// a resource's plan or state, which hold own alone: a refresh on another machine uses that machine's.
func (d *Data) keyFile(host, own types.String) (file, from string, err error) {
	switch {
	case host.ValueString() == "":
		return "", "", nil
	case own.IsUnknown():
		return "", "", errKeyUnknown
	case own.ValueString() != "":
		return own.ValueString(), keyOfResource, nil
	case d.SSHKey.unknown:
		return "", "", fmt.Errorf("the provider's %w: it comes from a resource not applied yet, and the install is reached once it is known (in the apply that makes it)", errKeyUnknown)
	}
	return d.SSHKey.file, d.SSHKey.from, nil
}

// keyPending says whether m's connection waits for a key file not known yet.
func (r *installResource) keyPending(m *installModel) bool {
	if r.data == nil {
		return false
	}
	var err error
	switch {
	case m.Docker != nil:
		_, _, err = r.data.keyFile(m.Docker.Host, m.Docker.PrivateKeyFile)
	case m.VM != nil:
		_, _, err = r.data.keyFile(m.VM.Host, m.VM.PrivateKeyFile)
	}
	return errors.Is(err, errKeyUnknown)
}
