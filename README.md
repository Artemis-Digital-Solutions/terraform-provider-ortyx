# terraform-provider-ortyx

Terraform provider for an Ortyx organisation: credentials, integrations (and their versions), roles, API clients and
flows (as code).
Registry address: `registry.ortyx.cloud/artemis-digital-solutions/ortyx` (self-hosted; see Releasing). Generated reference docs are in [docs/](docs/). The design is
in the Ortyx repo at `docs/terraform-provider.md`.

```hcl
terraform {
  required_version = ">= 1.11" # write-only credential secrets
  required_providers {
    ortyx = { source = "registry.ortyx.cloud/artemis-digital-solutions/ortyx" }
  }
}
```

## Starting point

Two things are made by hand, once per organisation: the organisation itself, and an API client for Terraform whose
role can manage credentials, integrations, roles, API clients and flows. Everything else is Terraform. See
[examples/complete/main.tf](examples/complete/main.tf).

## Resources and data sources

| Name | What it does |
| --- | --- |
| `ortyx_credential` | Encrypted credential. `secret_wo` is write-only (Terraform 1.11+): never in plan or state. A SHA-256 of the last secret sent is kept in private state, so changing the variable re-sends it and an unchanged one is never re-sent. `secret_wo_version` forces a re-send. |
| `ortyx_integration` | Integration plus the settings of its current version. Changed settings publish the next version (`POST …/versions?ifChanged=true`) with a note; old versions are kept. A version published outside Terraform shows as drift and is replaced on the next apply, with a warning. |
| `ortyx_integration_version_status` | Enable or disable one version (rollback). Removing it re-enables the version. A disabled Terraform-published version isn't treated as drift by `ortyx_integration`. |
| `ortyx_role` | Role from ability keys (`flows:read`, …); unknown keys fail at plan time. |
| `ortyx_api_client` | API client; `client_secret` is kept in state (Ortyx shows it only on create and rotation). Bump `rotation` to rotate. |
| `ortyx_flow` | Flow identified by `key`, written with one idempotent `PUT /flows/by-key/{key}` from a `spec` (compiled by Ortyx) or a builder `graph`. Validated against the organisation during **plan** (`POST /flows/validate`): errors name the step, e.g. `steps[2].onTrue`. `managed = true` (default) makes it read-only in the builder; a version published outside Terraform or a Detach shows as drift and is undone on the next apply. `publish = false` saves a draft. Destroy archives (`delete_on_destroy = true` purges). Import `key:<key>`, or `id:<n>` to adopt a builder flow in place (same trigger URL). |
| `data.ortyx_flow_spec` | Typed HCL that builds a spec locally (no API call): flat `step` blocks, with `loop = "<each step>"` for loop bodies. Checks keys, jumps, step kinds and loop nesting. Outputs `json` and `step_keys`. |
| `data.ortyx_organisation` / `ortyx_credential` / `ortyx_integration` / `ortyx_role` | Look-ups by provider organisation / name / key / name. |

**Adopt by name.** `ortyx_credential`, `ortyx_integration` and `ortyx_role` find an existing object with exactly the
same name on create and take it over (with a warning) instead of making a duplicate. Several with that name is an
error that lists their ids. An integration that already has a *different* key is an error too, since flows reference
it by key.

## Behaviour

- Authenticates with client credentials; the token is cached until 30 s before expiry and refreshed once on a 401.
- `429` and `503` are retried for every method, honouring `Retry-After` (capped at a minute). Other `5xx` and network
  errors are retried three times with back-off for `GET`, `PUT` and `DELETE` only: a `POST` may already have been
  applied.
- Errors show Ortyx's `detail` message. A `404` on refresh removes the resource from state.
- `TF_LOG=DEBUG` logs requests and responses with `secret`, `clientSecret`, tokens and passwords replaced by `***`.

## Development

```bash
make build        # ./terraform-provider-ortyx
make test         # client, JSON and flow-spec unit tests
make testacc      # real plans/applies against an in-memory fake Ortyx (internal/fakeortyx); never a real API
make install-local VERSION=0.1.0
go generate ./... # regenerate docs/ from the schemas and examples/ (needs terraform on PATH); CI checks it's current
```

`make testacc` uses `terraform` on `PATH`, or `TF_ACC_TERRAFORM_PATH`. The credential test needs Terraform 1.11+ and
is skipped on older versions.

## Releasing

Push a tag `vX.Y.Z`. [.github/workflows/release.yml](.github/workflows/release.yml) runs goreleaser, which builds the
archives for each platform, a `SHA256SUMS` signed with the release GPG key (repository secrets `GPG_PRIVATE_KEY` and
`PASSPHRASE`) and the registry manifest, and creates the GitHub release. It then runs
[registry.yml](.github/workflows/registry.yml), which regenerates the registry and deploys it to GitHub Pages.

### The registry

`registry.ortyx.cloud` is a static [provider registry](https://developer.hashicorp.com/terraform/internals/provider-registry-protocol)
on GitHub Pages (custom domain, DNS `CNAME registry → artemis-digital-solutions.github.io`). [registry/build.py](registry/build.py)
writes the discovery document, the version list and one download document per build, all pointing at the signed
files on GitHub Releases, so the builds themselves are never copied. `terraform init` checks each zip against the
signed `SHA256SUMS` with the public keys in [registry/keys/](registry/keys/) (`<KEY ID>.asc`).

To rotate the signing key: add the new public key to `registry/keys/` (keep the old one, so older releases still
verify), then replace the `GPG_PRIVATE_KEY` and `PASSPHRASE` secrets.
