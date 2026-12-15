package installer

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/norvexlabs/terraform-provider-stowage/internal/target"
)

// ValidShortName says whether s can be the <short> of a kept <short>-stow: one path element, as
// a project's name.
func ValidShortName(s string) bool { return projectName.MatchString(s) }

// Format is the machine interface's version this provider reads; it reads OldFormat too, whose
// documents are Format's but for the host keys (`vm seed --json`, `host-key --json`), so a VM whose
// installer is older still runs every verb its upgrade needs.
const (
	Format    = 2
	OldFormat = 1
)

// HostKeysMinStowage is the first Stowage release whose installers speak Format: host keys as the
// typed list host_keys.
const HostKeysMinStowage = "0.64.0"

// MinStowage is the first Stowage release whose installers speak Format.
const MinStowage = "0.35.0"

// FormatError is an installer speaking a format this provider does not read.
type FormatError struct {
	Doc     string // "describe --json", "status --json", "install --json"…
	Format  int
	Missing bool // the output has no format
}

func (e *FormatError) Error() string {
	switch {
	case e.Missing:
		return fmt.Sprintf("%s: the output has no format: the installer predates the machine interface; use an installer made by Stowage %s or later", e.Doc, MinStowage)
	case e.Format > Format:
		return fmt.Sprintf("%s: format %d is newer than this provider reads (format %d): upgrade terraform-provider-stowage to a release that reads format %d", e.Doc, e.Format, Format, e.Format)
	case e.Format == OldFormat:
		return fmt.Sprintf("%s: format %d gives no host_keys: its installer was made before Stowage %s; use a release built by Stowage %s or later", e.Doc, e.Format, HostKeysMinStowage, HostKeysMinStowage)
	default:
		return fmt.Sprintf("%s: format %d is unknown: this provider reads formats %d and %d, from installers made by Stowage %s or later", e.Doc, e.Format, OldFormat, Format, MinStowage)
	}
}

func checkFormat(doc string, f *int) error {
	if f == nil {
		return &FormatError{Doc: doc, Missing: true}
	}
	if *f != Format && *f != OldFormat {
		return &FormatError{Doc: doc, Format: *f}
	}
	return nil
}

// checkHostKeysFormat is checkFormat for a document that carries host keys: Format alone.
func checkHostKeysFormat(doc string, f *int) error {
	if err := checkFormat(doc, f); err != nil {
		return err
	}
	if *f != Format {
		return &FormatError{Doc: doc, Format: *f}
	}
	return nil
}

// HostKeyTypes is the order of preference of the VM's SSH host key types the provider pins: the
// first a document's host_keys holds is taken, and a document holding none of them is refused.
var HostKeyTypes = []string{"ecdsa-sha2-nistp384"}

// HostKeyEntry is one entry of a document's host_keys: a key the VM serves.
type HostKeyEntry struct {
	Type           string `json:"type"`
	PublicKey      string `json:"public_key"`
	KnownHostsLine string `json:"known_hosts_line"`
	Fingerprint    string `json:"fingerprint"`
}

// pickHostKey is the entry of keys of HostKeyTypes' first type keys holds, its public key checked
// as one of that type (`TYPE <base64>`); an error names what is missing.
func pickHostKey(doc string, keys []HostKeyEntry) (HostKeyEntry, error) {
	for _, t := range HostKeyTypes {
		for _, k := range keys {
			if k.Type != t {
				continue
			}
			f := strings.Fields(k.PublicKey)
			if len(f) != 2 || f[0] != t {
				return HostKeyEntry{}, fmt.Errorf("%s: host_keys: public_key %q is not a %s key (`%s <base64>`)", doc, k.PublicKey, t, t)
			}
			if _, err := target.ParseKnownHostsLine(k.PublicKey); err != nil {
				return HostKeyEntry{}, fmt.Errorf("%s: host_keys: public_key: %w", doc, err)
			}
			return k, nil
		}
	}
	types := make([]string, 0, len(keys))
	for _, k := range keys {
		types = append(types, k.Type)
	}
	return HostKeyEntry{}, fmt.Errorf("%s: host_keys holds no %s key (it holds %s): the provider pins the VM by that type alone", doc, strings.Join(HostKeyTypes, " or "), cmp.Or(strings.Join(types, ", "), "none"))
}

// Release is a release of the project: its version at a package revision, and on Docker and
// Kubernetes the installer image by digest that carries it.
type Release struct {
	Version   string `json:"version"`
	Revision  int64  `json:"revision"`
	Installer string `json:"installer,omitempty"`
}

// Same says whether r and o are one release: the version and the revision (never the installer
// that carries it).
func (r Release) Same(o Release) bool { return r.Version == o.Version && r.Revision == o.Revision }

func (r *Release) check(doc, field string) error {
	if r == nil {
		return nil
	}
	if r.Version == "" {
		return fmt.Errorf("%s: %s has no version", doc, field)
	}
	return nil
}

// Input is one input the release declares, as describe reports it.
type Input struct {
	Key      string          `json:"key"`
	Type     string          `json:"type,omitempty"`
	Secret   bool            `json:"secret,omitempty"`
	Required bool            `json:"required,omitempty"`
	Optional bool            `json:"optional,omitempty"`
	Shapes   []string        `json:"shapes,omitempty"`
	When     string          `json:"when,omitempty"`
	Advanced bool            `json:"advanced,omitempty"`
	Profile  string          `json:"profile,omitempty"`
	Prompt   string          `json:"prompt,omitempty"`
	Default  json.RawMessage `json:"default,omitempty"`
}

// TLSInput is an input a TLS mode adds, and the modes (--tls) that ask for it.
type TLSInput struct {
	Input
	TLSModes []string `json:"tls_modes"`
}

// Describe is `describe --json`: what the installer's release offers.
type Describe struct {
	Format *int   `json:"format"`
	Name   string `json:"name"`
	// ShortName is the <short> of <short>-stow, the installer an install keeps in its directory.
	ShortName string   `json:"short_name"`
	Release   Release  `json:"release"`
	Channel   string   `json:"channel"`
	Shapes    []string `json:"shapes"`
	Inputs    []Input  `json:"inputs"`
	// TLSInputs are the inputs Stowage adds in a TLS mode (Stowage >= 0.38.0; none before): the
	// ACME contact and the secret Cloudflare token. Declares and Secret count them as declared.
	TLSInputs        []TLSInput `json:"tls_inputs"`
	FirstInstallOnly []string   `json:"first_install_only"`
	// StowageVersion is the Stowage release that built the installer ("" when its manifest
	// records none).
	StowageVersion string `json:"stowage_version"`
	// Capabilities are what the installer offers, sorted names a reader tests rather than
	// ordering versions (none from an installer made before Stowage 0.58.0).
	Capabilities []string `json:"capabilities"`
	// Registry is the prefix the release's images are pulled from when no mirror is given.
	Registry string `json:"registry"`
	// Routes are the front's routes, the names --ports takes; L4Routes the host ports no flag
	// moves.
	Routes   []Route   `json:"routes"`
	L4Routes []L4Route `json:"l4_routes"`
	// Handoffs are the kits the release issues (Stowage >= KitMinStowage; none before).
	Handoffs []Handoff `json:"handoffs"`
	// Secrets are the release's generated secrets and how each shape changes them (Stowage >=
	// RotationsMinStowage; nil before).
	Secrets []DescribedSecret `json:"secrets"`
}

// Route is a front route as describe lists it: its name, and the loopback port it binds when
// --ports gives none (0 when the release gives none).
type Route struct {
	Name         string `json:"name"`
	LoopbackPort int64  `json:"loopback_port"`
}

// L4Route is an l4 route: a host port published as it is.
type L4Route struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Port     int64  `json:"port"`
}

// HasRoute says whether the release's front has the route name.
func (d *Describe) HasRoute(name string) bool {
	for _, r := range d.Routes {
		if r.Name == name {
			return true
		}
	}
	return false
}

// Declares says whether the release declares the input key, its TLS modes' included.
func (d *Describe) Declares(key string) bool {
	_, ok := d.input(key)
	return ok
}

// Secret says whether the release declares the input key secret, its TLS modes' included.
func (d *Describe) Secret(key string) bool {
	i, _ := d.input(key)
	return i.Secret
}

func (d *Describe) input(key string) (Input, bool) {
	for _, i := range d.Inputs {
		if i.Key == key {
			return i, true
		}
	}
	for _, i := range d.TLSInputs {
		if i.Key == key {
			return i.Input, true
		}
	}
	return Input{}, false
}

// Status is `status --json`: the fields common to every shape, and Docker's restore flags.
type Status struct {
	Format         *int     `json:"format"`
	Name           string   `json:"name"`
	Installed      *Release `json:"installed"`
	Channel        string   `json:"channel"`
	Installing     bool     `json:"installing"`
	InstallFailed  string   `json:"install_failed"`
	RestoreAwaited bool     `json:"restore_awaited"`
	// MadeAgain: the install was made by --secrets (Stowage 0.48.0 or later says it).
	MadeAgain    bool     `json:"made_again"`
	VolumesSplit bool     `json:"volumes_split"`
	Previous     *Release `json:"previous"`
	// Inputs are the recorded keys, never a value; sorted. Nil (absent, or null) is unknown: the
	// installer run does not carry the installed release, whose spec tells them — never "none".
	Inputs *Keys `json:"inputs"`
	// Helm is Kubernetes's: the release's latest revision and its status, as helm lists it.
	Helm *HelmStatus `json:"helm"`
	// What the first install recorded: the image prefix the install pulls from (Docker,
	// Kubernetes, the VM), and on Docker and the VM the kept installer's short name, the loopback
	// address and the registry CA's digest (`sha256:<hex>`, "" when the install keeps none).
	Registry   string `json:"registry"`
	ShortName  string `json:"short_name"`
	Address    string `json:"address"`
	RegistryCA string `json:"registry_ca"`
	// Values is what `status --json --values` adds (Stowage >= 0.38.0): the values the install
	// records that a configuration gives again. Nil when not asked, or unknown.
	Values *Values `json:"values"`
}

// Values are an install's recorded values, never a secret's: its inputs that are not secret (a
// file input as sha256:<hex>), the front's TLS mode ("none" for loopback), each route's domain
// in a TLS mode and loopback port in loopback mode.
type Values struct {
	Inputs  map[string]string `json:"inputs"`
	TLS     string            `json:"tls"`
	Domains map[string]string `json:"domains"`
	Ports   map[string]int64  `json:"ports"`
	// AcmeCA is the ACME directory --acme-ca gave ("" for Let's Encrypt's); AcmeCARoot the
	// root --acme-ca-root gave, `sha256:<hex>` ("" for none), AcmeCARootError why the root held
	// cannot be read.
	AcmeCA          string `json:"acme_ca"`
	AcmeCARoot      string `json:"acme_ca_root"`
	AcmeCARootError string `json:"acme_ca_root_error"`
	// PullLogin is whether the install holds a pull login (Stowage >= 0.40.0; nil from an earlier
	// installer, which does not tell), PullLoginError why the login held cannot be read.
	PullLogin      *bool  `json:"pull_login"`
	PullLoginError string `json:"pull_login_error"`
}

// noValuesFlag says whether a status run refused --values as unknown: an installer made before
// Stowage 0.38.0, whose status is read without it.
func noValuesFlag(stderr []byte, exit int) bool {
	return exit != 0 && exit != 3 && bytes.Contains(stderr, []byte("unknown flag")) && bytes.Contains(stderr, []byte("--values"))
}

// HelmStatus is a helm release's latest revision and its status (deployed, failed, …).
type HelmStatus struct {
	Revision int64  `json:"revision"`
	Status   string `json:"status"`
}

// Keys reads the recorded keys, a JSON array of strings; any other type is refused.
type Keys []string

// UnmarshalJSON implements json.Unmarshaler.
func (k *Keys) UnmarshalJSON(b []byte) error {
	var list []string
	if err := json.Unmarshal(b, &list); err != nil {
		return errors.New("inputs: want an array of keys")
	}
	*k = sortedUnique(list)
	return nil
}

// Result is the object a verb ends with under --json.
type Result struct {
	Format  *int     `json:"format"`
	Result  string   `json:"result"`
	Release *Release `json:"release"`
	Refused *Refusal `json:"refused"`
}

// Refusal is why a rule said no before anything changed, and what to run.
type Refusal struct {
	Reason string `json:"reason"`
	Fix    string `json:"fix"`
	// Absent: the refusal is that no install is there (no install in the directory, no helm
	// release in the namespace, no first install on the VM).
	Absent bool `json:"absent"`
}

// refusedDoc is the object a read (status --json, vm seed --json) prints on standard output with
// exit 3.
type refusedDoc struct {
	Format  *int     `json:"format"`
	Refused *Refusal `json:"refused"`
}

// ParseRefused reads the refusal a read prints with exit 3: doc names the read. A refusal
// without its object, or one with no reason, breaks the machine interface.
func ParseRefused(doc string, stdout, stderr []byte) (*RefusedError, error) {
	verb := strings.TrimSuffix(doc, " --json")
	breach := func(why error) error {
		return &FailedError{Verb: verb, Exit: 3, Stderr: tail(stderr),
			Cause: fmt.Errorf("%w: the installer breaks the machine interface, whose exit 3 ends with one refusal object alone on standard output", why)}
	}
	out := bytes.TrimSpace(stdout)
	if len(out) == 0 {
		return nil, breach(fmt.Errorf("%s: no refusal object", doc))
	}
	var r refusedDoc
	if err := decodeOne(doc, out, &r); err != nil {
		return nil, breach(err)
	}
	if err := checkFormat(doc, r.Format); err != nil {
		return nil, err
	}
	if r.Refused == nil || r.Refused.Reason == "" {
		return nil, breach(fmt.Errorf("%s: exit 3 without a refusal", doc))
	}
	return &RefusedError{Verb: verb, Refusal: *r.Refused}, nil
}

// decodeOne decodes exactly one JSON value from b into v: trailing data is an error, unknown
// fields are not.
func decodeOne(doc string, b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", doc, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%s: data after the JSON object", doc)
	}
	return nil
}

// ErrPreRoutes is a describe without routes: an installer of Stowage 0.34.0, whose machine
// interface lacks what this provider reads.
var ErrPreRoutes = fmt.Errorf("no routes: the installer predates the machine interface this provider reads; use one made by Stowage %s or later", MinStowage)

// ParseDescribe reads `describe --json`.
func ParseDescribe(b []byte) (*Describe, error) {
	const doc = "describe --json"
	var d Describe
	if err := decodeOne(doc, b, &d); err != nil {
		return nil, err
	}
	if err := checkFormat(doc, d.Format); err != nil {
		return nil, err
	}
	if d.Name == "" {
		return nil, fmt.Errorf("%s: no name", doc)
	}
	if !ValidShortName(d.ShortName) {
		return nil, fmt.Errorf("%s: short_name %q is not an installer's short name", doc, d.ShortName)
	}
	if err := d.Release.check(doc, "release"); err != nil {
		return nil, err
	}
	if d.Routes == nil {
		// Every installer of Stowage 0.35.0 or later lists them, [] for none.
		return nil, fmt.Errorf("%s: %w", doc, ErrPreRoutes)
	}
	return &d, nil
}

// ParseStatus reads `status --json`.
func ParseStatus(b []byte) (*Status, error) {
	const doc = "status --json"
	var s Status
	if err := decodeOne(doc, b, &s); err != nil {
		return nil, err
	}
	if err := checkFormat(doc, s.Format); err != nil {
		return nil, err
	}
	if s.Name == "" {
		return nil, fmt.Errorf("%s: no name", doc)
	}
	if err := s.Installed.check(doc, "installed"); err != nil {
		return nil, err
	}
	if err := s.Previous.check(doc, "previous"); err != nil {
		return nil, err
	}
	return &s, nil
}

// readStatus maps a `status --json` run to its status: exit 0 the status; exit 3 its refusal's
// object, nil when the refusal says no install is there (absent), else a *RefusedError; any
// other exit a *FailedError.
func readStatus(verb string, stdout, stderr []byte, exit int) (*Status, error) {
	switch exit {
	case 0:
		return ParseStatus(stdout)
	case 3:
		r, err := ParseRefused(verb+" --json", stdout, stderr)
		if err != nil {
			return nil, err
		}
		if r.Absent {
			return nil, nil
		}
		return nil, r
	}
	return nil, &FailedError{Verb: verb, Exit: exit, Stderr: tail(stderr)}
}

// RefusedError is exit 3: a rule said no before anything changed. Fix is advice for the
// operator, shown in the diagnostic and never run.
type RefusedError struct {
	Verb string
	Refusal
}

func (e *RefusedError) Error() string {
	msg := fmt.Sprintf("%s refused: %s", e.Verb, e.Reason)
	if e.Fix != "" {
		msg += "\nFix: " + e.Fix
	}
	return msg
}

// FailedError is a run that failed: any exit but 0 and a well-formed 3.
type FailedError struct {
	Verb   string
	Exit   int
	Stderr string
	Cause  error // a malformed result, when that is why
}

func (e *FailedError) Error() string {
	msg := fmt.Sprintf("%s failed (exit %d)", e.Verb, e.Exit)
	if e.Exit == 255 {
		msg += ": ssh's own failure (connection, host key) or the program's"
	}
	if e.Cause != nil {
		msg += ": " + e.Cause.Error()
	}
	if e.Stderr != "" {
		msg += "\n" + e.Stderr
	}
	return msg
}

func (e *FailedError) Unwrap() error { return e.Cause }

// tail is the end of a program's error output, at most 4 KiB, for a diagnostic.
func tail(stderr []byte) string {
	const max = 4 << 10
	s := strings.TrimSpace(string(stderr))
	if len(s) > max {
		s = "…" + s[len(s)-max:]
	}
	return s
}

// Outcome maps a verb's run to its result, by the machine interface: exit 0 and stdout the one
// result object, done or nothing, is success; exit 3 and the object with its refusal is a
// *RefusedError; any other exit is a *FailedError whatever stdout holds (a failure prints no
// object). Exit 0 or 3 without that object is a *FailedError naming the breach of the interface;
// an unknown format is a *FormatError.
func Outcome(verb string, stdout, stderr []byte, exit int) (*Result, error) {
	if exit != 0 && exit != 3 {
		return nil, &FailedError{Verb: verb, Exit: exit, Stderr: tail(stderr)}
	}
	doc := verb + " --json"
	breach := func(why error) error {
		cause := fmt.Errorf("%w: the installer breaks the machine interface, whose exit %d ends with one result object alone on standard output", why, exit)
		return &FailedError{Verb: verb, Exit: exit, Stderr: tail(stderr), Cause: cause}
	}
	out := bytes.TrimSpace(stdout)
	if len(out) == 0 {
		return nil, breach(fmt.Errorf("%s: no result object", doc))
	}
	var r Result
	if err := decodeOne(doc, out, &r); err != nil {
		return nil, breach(err)
	}
	if err := checkFormat(doc, r.Format); err != nil {
		return nil, err
	}
	if err := r.Release.check(doc, "release"); err != nil {
		return nil, breach(err)
	}
	if exit == 3 {
		switch {
		case r.Refused == nil || r.Refused.Reason == "":
			return nil, breach(fmt.Errorf("%s: exit 3 without a refusal", doc))
		case r.Result != "nothing":
			return nil, breach(fmt.Errorf("%s: a refusal whose result is %q, not nothing", doc, r.Result))
		}
		return nil, &RefusedError{Verb: verb, Refusal: *r.Refused}
	}
	switch {
	case r.Refused != nil:
		return nil, breach(fmt.Errorf("%s: a refusal with exit 0", doc))
	case r.Result != "done" && r.Result != "nothing":
		return nil, breach(fmt.Errorf("%s: result %q is neither done nor nothing", doc, r.Result))
	}
	return &r, nil
}

func sortedUnique(list []string) []string {
	seen := make(map[string]bool, len(list))
	out := make([]string, 0, len(list))
	for _, s := range list {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}
