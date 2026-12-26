package fetch

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/norvexlabs/terraform-provider-stowage/internal/identity"
	"github.com/norvexlabs/terraform-provider-stowage/internal/sigstoretest"
)

func workflowID(t *testing.T) []byte {
	t.Helper()
	id, err := identity.New(identity.Identity{Issuer: identity.GitHubIssuer, Repository: "acme/hello", RepositoryID: 101, OwnerID: 7, Workflow: "release.yml", Tag: "v{v}"})
	if err != nil {
		t.Fatal(err)
	}
	return id.Encode()
}

// update is the update to s's current root.
func update(s *sigstoretest.Sigstore) RootUpdate {
	r, tg, tr := s.Files()
	return RootUpdate{Roots: r, Targets: tg, TrustedRoot: tr}
}

// carry makes s the Sigstore the provider trusts.
func carry(t *testing.T, s *sigstoretest.Sigstore) {
	t.Helper()
	r, err := OpenRoot(update(s))
	if err != nil {
		t.Fatal(err)
	}
	builtin = func() (*Root, error) { return r, nil }
	t.Cleanup(func() { builtin = Builtin })
}

// signRun attaches a signature of d by run, as a publisher signing with its workflow does.
func signRun(t *testing.T, s *sigstoretest.Sigstore, d name.Digest, run sigstoretest.Claims, predicate string) {
	t.Helper()
	st, _ := json.Marshal(map[string]any{"_type": "https://in-toto.io/Statement/v1", "predicateType": predicate, "predicate": map[string]any{},
		"subject": []any{map[string]any{"digest": map[string]string{"sha256": strings.TrimPrefix(d.DigestStr(), "sha256:")}}}})
	ann := map[string]string{predicateAnnotation: predicate, createdAnnotation: time.Now().UTC().Format(time.RFC3339)}
	if predicate != SignPredicate {
		ann = nil // unannotated, it is read, and refused by what it signs
	}
	attach(t, d, BundleType, s.Bundle(run, st), ann)
}

// A workflow's identity takes its own runs' signatures alone, and a key beside it still counts.
func TestAWorkflowsSignature(t *testing.T) {
	s := sigstoretest.New(t)
	carry(t, s)
	e := newEnv(t)
	key := newSigner(t)
	trust := []Trust{{Name: "public_keys", Keys: map[string][]byte{"id": workflowID(t), "k": key.pem}}}
	for n, c := range map[string]struct {
		edit      func(*sigstoretest.Claims)
		predicate string
		ok        bool
	}{
		"its release":           {ok: true},
		"another repository":    {edit: func(c *sigstoretest.Claims) { c.RepositoryID = "102" }},
		"another owner":         {edit: func(c *sigstoretest.Claims) { c.OwnerID = "8" }},
		"another workflow":      {edit: func(c *sigstoretest.Claims) { c.Workflow = "acme/hello/.github/workflows/ci.yml@refs/tags/v1.0.0" }},
		"called from a branch":  {edit: func(c *sigstoretest.Claims) { c.Ref = "refs/heads/main" }},
		"a pull request's run":  {edit: func(c *sigstoretest.Claims) { c.Event = "pull_request" }},
		"a self-hosted runner":  {edit: func(c *sigstoretest.Claims) { c.Runner = "self-hosted" }},
		"an SBOM's attestation": {predicate: "https://spdx.dev/Document"},
	} {
		bin := payload("exe "+n, map[string]string{"keys/github-workflow.json": string(workflowID(t))})
		ref, images := e.pushIndex(t, map[string][]byte{"linux/amd64": bin})
		run := sigstoretest.Run("v1.0.0")
		if c.edit != nil {
			c.edit(&run)
		}
		if c.predicate == "" {
			c.predicate = SignPredicate
		}
		signRun(t, s, images["linux/amd64"], run, c.predicate)
		o := Options{Platform: "linux/amd64", Dir: t.TempDir(), Trust: trust}
		got, err := Get(context.Background(), ref, o)
		if c.ok && (err != nil || string(got.Keys["github-workflow.json"]) != string(workflowID(t))) || !c.ok && !errors.Is(err, ErrUnsigned) {
			t.Errorf("%s: %v", n, err)
		}
		key.sign(t, images["linux/amd64"], SignPredicate)
		if _, err := Get(context.Background(), ref, o); err != nil {
			t.Errorf("%s, and signed by the key: %v", n, err)
		}
	}
}

// Sigstore changed its keys since the provider was built: the update a release brings moves the
// provider to them; without it, or with another Sigstore's, the signature is refused.
func TestARootUpdateIsFollowed(t *testing.T) {
	s, other := sigstoretest.New(t), sigstoretest.New(t)
	carry(t, s)
	s.Rotate()
	e := newEnv(t)
	bin := payload("exe", map[string]string{"keys/github-workflow.json": string(workflowID(t))})
	ref, images := e.pushIndex(t, map[string][]byte{"linux/amd64": bin})
	o := Options{Platform: "linux/amd64", Dir: t.TempDir(), Trust: []Trust{{Name: "public_keys", Keys: map[string][]byte{"id": workflowID(t)}}}}
	signRun(t, s, images["linux/amd64"], sigstoretest.Run("v1.0.0"), SignPredicate)
	signRun(t, other, images["linux/amd64"], sigstoretest.Run("v1.0.0"), SignPredicate) // a forger's, with its own update below
	if _, err := Get(context.Background(), ref, o); !errors.Is(err, ErrUnsigned) {
		t.Fatalf("no update: %v", err)
	}
	for _, x := range []*sigstoretest.Sigstore{other, s} {
		raw, err := update(x).Encode()
		if err != nil {
			t.Fatal(err)
		}
		attach(t, images["linux/amd64"], string(RootMediaType), raw, nil)
		if _, err := Get(context.Background(), ref, o); (err == nil) != (x == s) {
			t.Fatalf("the update of its own Sigstore (%v): %v", x == s, err)
		}
	}
}

// Other tools' referrers, listed first, count for nothing against the updates read.
func TestForeignReferrersAreNoUpdate(t *testing.T) {
	s := sigstoretest.New(t)
	carry(t, s)
	s.Rotate()
	e := newEnv(t)
	_, images := e.pushIndex(t, map[string][]byte{"linux/amd64": payload("exe", nil)})
	d := images["linux/amd64"]
	raw, err := update(s).Encode()
	if err != nil {
		t.Fatal(err)
	}
	attach(t, d, string(RootMediaType), raw, nil)
	idx, err := remote.Referrers(d)
	if err != nil {
		t.Fatal(err)
	}
	im, err := idx.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewVerifier(map[string][]byte{"id": workflowID(t)})
	if err != nil {
		t.Fatal(err)
	}
	foreign := v1.Descriptor{ArtifactType: "application/vnd.example.scan", Digest: v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("a", 64)}}
	c := &check{v: v, d: d, all: append(slices.Repeat([]v1.Descriptor{foreign}, maxRootUpdates), im.Manifests...)}
	if got := c.later(); len(got) != 1 || c.updateErr != nil {
		t.Fatalf("%d updates, %v", len(got), c.updateErr)
	}
}

func TestTheRootCarriedOpens(t *testing.T) {
	t.Parallel()
	if _, err := Builtin(); err != nil {
		t.Fatal(err)
	}
}
