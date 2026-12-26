# Security policy

## Reporting a vulnerability

Report a vulnerability privately, through this repository's **Security** tab → **Report a
vulnerability**. Never report one in a public issue, discussion or pull request.

A useful report gives:

- the release you tested;
- what an attacker needs, and what they gain;
- the steps to reproduce it.

We acknowledge the report and agree a disclosure date with you. Once a fixed release is out, we
publish a security advisory that credits you, unless you ask us not to.

## Supported versions

The provider is released continuously, with no long-term support line. A security fix ships, free of
charge, in a new release; earlier releases are not patched. Use the latest release.

## Verifying a release

Each release carries a zip per platform, `terraform-provider-stowage_<x.y.z>_SHA256SUMS`, and its
GPG signature `terraform-provider-stowage_<x.y.z>_SHA256SUMS.sig`, by the release key: RSA 4096,
`Norvex Labs <norvexlabs@gmail.com>`, fingerprint `686D3351040F9F4463D9D3AC0C705E9BAA4F4981`,
public key in [`keys/norvexlabs-gpg-public.asc`](keys/norvexlabs-gpg-public.asc). OpenTofu checks
it on install; by hand:

```sh
v=<x.y.z>
gpg --dearmor < keys/norvexlabs-gpg-public.asc > release.gpg
gpgv --keyring ./release.gpg terraform-provider-stowage_${v}_SHA256SUMS.sig terraform-provider-stowage_${v}_SHA256SUMS
sha256sum --check --ignore-missing terraform-provider-stowage_${v}_SHA256SUMS
```

From 0.22.1 on, each zip also has a build provenance attestation, which names the commit and the
workflow run that built it. Check it with the GitHub CLI (2.68 or later):

```sh
gh attestation verify terraform-provider-stowage_${v}_<os>_<arch>.zip --repo norvexlabs/terraform-provider-stowage \
  --signer-workflow norvexlabs/terraform-provider-stowage/.github/workflows/release.yml --source-ref refs/tags/v${v}
```

Each binary keeps its symbol table and is refused at release when govulncheck finds a known
vulnerable function linked in it.

## Scope

This policy covers what this repository ships: the `terraform-provider-stowage` binaries. A
vulnerability in a third-party component (a base image, a dependency, the OpenTofu plugin framework)
goes to that component's maintainers; tell us too if a release of ours ships it.
