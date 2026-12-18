---
page_title: "Provider: IIC"
description: |-
  Manage virtual machines, volumes, security groups and floating IPs on the IIC VPS service of NCHC (Taiwan).
---

# IIC Provider

IIC is the cloud platform of Taiwan's National Center for
High-performance Computing (NCHC). This provider manages resources of its VPS
(virtual private server) service through the public VPS and VRM (image
registry) APIs:

- servers (`iic_server`), data volumes (`iic_volume`, `iic_volume_attachment`),
- security groups and their rules (`iic_security_group`, `iic_security_group_rule`),
- floating IPs (`iic_floating_ip`, `iic_floating_ip_association`),
- lookups for flavors, networks, keypairs and images.

The upstream API documentation is at <https://docs.central.iic.nchc.org.tw/>.

## Example Usage

```terraform
terraform {
  required_providers {
    iic = {
      source  = "cerulean-works/iic"
      version = "~> 0.1"
    }
  }
}

variable "project_id" {
  description = "IIC project ID. Alternatively leave project_id unset and export IIC_PROJECT_ID."
  type        = string
}

# The API key is read from the AIC_API_KEY environment variable.
provider "iic" {
  project_id = var.project_id

  # Optional: only let this configuration create, change, delete or import
  # objects whose names start with one of these prefixes. Useful when the
  # project is shared with other people or with production.
  managed_name_prefixes = ["example-"]
}

# AI-Trust region instead of the default AI-Cloud region:
#
# provider "iic" {
#   endpoint = "https://api.ai-trust.iic.nchc.org.tw/vps/api/v1"
# }
```

## Authentication

1. Create an API key in the IIC portal and export it as `AIC_API_KEY`
   (or set `api_key`, which is sensitive; prefer the environment variable).
2. Find the ID of the project the resources belong to in the portal and export
   it as `IIC_PROJECT_ID` (or set `project_id`).

```sh
export AIC_API_KEY="..."
export IIC_PROJECT_ID="00000000-0000-0000-0000-000000000000"
tofu plan
```

## Regions

`endpoint` selects the region. The VRM (image registry) endpoint is derived
from it by replacing `/vps/` with `/vrm/`, so it rarely needs to be set.

| Region | `endpoint` |
|---|---|
| AI-Cloud (default) | `https://api.ai-cloud.iic.nchc.org.tw/vps/api/v1` |
| AI-Trust | `https://api.ai-trust.iic.nchc.org.tw/vps/api/v1` |

The `IIC_ENDPOINT` environment variable is used when `endpoint` is unset.

## Ownership guard

IIC projects are often shared by several people, teams or environments. The
optional `managed_name_prefixes` setting turns the provider into a careful
tenant of such a project:

```terraform
provider "iic" {
  managed_name_prefixes = ["staging-", "ci-"]
}
```

When it is set, the provider only creates, modifies, deletes or imports
objects whose names start with one of the prefixes. Everything else in the
project stays read-only to it:

- `tofu plan` fails for a resource whose name (new or renamed) is outside the
  prefixes, so an apply never stops halfway because of it;
- before every update, delete or import, the provider re-reads the object and
  checks its **current** name, so a wrong ID in state or in an import command
  cannot touch someone else's server;
- objects without a name of their own are checked through the objects they
  change: a rule through its security group, a volume attachment through both
  the server and the volume, a floating IP association through both the
  floating IP and the server.

When `managed_name_prefixes` is unset (the default) the guard is disabled and
every object can be managed. An empty list or an empty prefix is a
configuration error, because it would either block everything or match
everything.

## Behaviour notes

- **Security groups start almost closed.** A new security group only has two
  egress rules, DHCP (udp 67-68) and the metadata service
  (tcp 80 to 169.254.169.254/32). There is no general egress rule: add one
  (for example `protocol = "any"`, `remote_cidr = "0.0.0.0/0"`) if the server
  needs outbound access. The API refuses a rule identical to an existing one.
- **Deleting a server keeps its data volumes.** Destroying an `iic_server`
  detaches its data volumes (they become `available`) and deletes only the
  root disk and the NIC. Attach data disks with `iic_volume_attachment`, so
  that replacing a server never deletes them.
- **Use stable device names in the guest.** The device path the API reports
  (for example `/dev/vdb`) may differ from the name the guest kernel picks.
  Inside the VM use
  `/dev/disk/by-id/virtio-<first 20 characters of the volume ID>`.
- **Volumes grow in place, never shrink.** Increasing `size` extends the
  volume, also while it is attached; grow the partition or filesystem inside
  the guest afterwards. A smaller `size` (or a different `type`) replaces the
  volume, which **deletes all its data**. Use
  `lifecycle { prevent_destroy = true }` on volumes that hold data.
- **Passwords are write-only.** The API never returns a server's password, so
  the provider keeps the configured value in state and cannot detect changes
  made outside OpenTofu; changing it replaces the server. Prefer SSH keys
  (`keypair_id`).
- **Asynchronous operations.** Most writes complete asynchronously; the
  provider polls every `poll_interval` (default 5s) until the object is ready.
  Resources support `timeouts` blocks for slow operations.

<!-- schema generated by tfplugindocs -->
## Schema

### Optional

- `api_key` (String, Sensitive) AI-Cloud API key (env AIC_API_KEY).
- `endpoint` (String) VPS API base URL, without /project/{id}. Default https://api.ai-cloud.iic.nchc.org.tw/vps/api/v1 (env IIC_ENDPOINT).
- `managed_name_prefixes` (List of String) Optional ownership guard for shared projects. When set, the provider only creates, modifies, deletes or imports objects whose names start with one of these prefixes; every other object in the project stays read-only to it, and plans that would create or rename an object outside the prefixes fail. When unset (the default), the guard is disabled and all objects can be managed. An empty list and empty prefixes are rejected.
- `poll_interval` (String) Delay between status polls for asynchronous operations, as a Go duration (e.g. "5s"). Default 5s.
- `project_id` (String) IIC project ID (env IIC_PROJECT_ID).
- `vrm_endpoint` (String) VRM (image registry) API base URL. Default: endpoint with /vps/ replaced by /vrm/, i.e. https://api.ai-cloud.iic.nchc.org.tw/vrm/api/v1.
