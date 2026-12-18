# terraform-provider-iic

An [OpenTofu](https://opentofu.org/) provider for the VPS service of
[NCHC](https://www.nchc.org.tw/)'s IIC cloud (Taiwan). It manages servers, data
volumes and their attachments, security groups and rules, and floating IPs,
and looks up flavors, networks, keypairs and images. It is built on
[terraform-plugin-framework](https://github.com/hashicorp/terraform-plugin-framework)
and published on the OpenTofu registry as `cerulean-works/iic`.

## Usage

```terraform
terraform {
  required_providers {
    iic = {
      source  = "cerulean-works/iic"
      version = "~> 0.1"
    }
  }
}

provider "iic" {
  # project_id from IIC_PROJECT_ID, api_key from AIC_API_KEY
}

data "iic_flavor" "small" {
  name = "Basic.small"
}
```

```sh
export AIC_API_KEY="..."       # API key created in the IIC portal
export IIC_PROJECT_ID="..."    # ID of the IIC project
tofu init && tofu plan
```

The full documentation (authentication, regions, the optional
`managed_name_prefixes` ownership guard, behaviour notes and every resource
and data source) is in [`docs/`](docs/index.md) and on the OpenTofu registry.
Examples are in [`examples/`](examples/).

## Development

Requirements: Go (version in `go.mod`) and OpenTofu (`tofu` on `$PATH`, or
`~/.local/bin/tofu`). The build uses `CGO_ENABLED=0`.

```sh
make build        # bin/terraform-provider-iic
make test         # unit tests against the fake API in internal/fakeapi; no network, no credentials
make fmt vet
make docs         # regenerate docs/ from the schema, templates/ and examples/
```

To try a local build with `tofu` without publishing it, use a dev override:

```sh
make install-dev                               # builds ./bin and writes dev/tofurc (gitignored)
export TF_CLI_CONFIG_FILE="$PWD/dev/tofurc"
cd /path/to/your/configuration
tofu plan                                      # no `tofu init` needed with dev_overrides
```

`dev/tofurc` contains a `dev_overrides` block that points
`registry.opentofu.org/cerulean-works/iic` at this checkout's `bin/`.

Layout:

- `internal/client`: typed API client, wait helpers, and anonymised API responses in `testdata/`.
- `internal/guard`: the optional ownership guard (`managed_name_prefixes`).
- `internal/provider`: the provider, data sources and resources.
- `internal/fakeapi`: an `httptest` fake of the API for unit tests.
- `examples/`, `templates/`: inputs for the generated `docs/`.

See [CONTRIBUTING.md](CONTRIBUTING.md) for the conventions for adding resources.

## Releasing

Releases are built by GoReleaser in the `Release` GitHub Actions workflow
(`.github/workflows/release.yml`) when a version tag is pushed:

```sh
git tag v0.1.0
git push origin v0.1.0
```

The workflow signs the checksums file with GPG and needs two repository
secrets: `GPG_PRIVATE_KEY` (the ASCII-armored private key) and `PASSPHRASE`.
The matching public key must be registered with the OpenTofu registry for the
`cerulean-works` namespace.

## License

[MPL-2.0](LICENSE)
