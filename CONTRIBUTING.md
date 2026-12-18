# Contributing

Bug reports and pull requests are welcome. Before opening a pull request, run
`make fmt vet test docs` and commit the regenerated `docs/` if it changed.
Never commit real project IDs, API keys, passwords or other data from a real
IIC project; test fixtures must use fake values.

## Writing a resource

Conventions for adding resources to this provider. Read `internal/client`
(API surface), `internal/guard` (ownership rule) and
`internal/provider/data_source_flavor.go` (smallest complete example) first.

### Layout

One resource per file in `internal/provider`, same package:

| Resource | File | Factory |
|---|---|---|
| `iic_server` | `resource_server.go` | `NewServerResource` |
| `iic_security_group` | `resource_security_group.go` | `NewSecurityGroupResource` |
| `iic_security_group_rule` | `resource_security_group_rule.go` | `NewSecurityGroupRuleResource` |
| `iic_floating_ip` | `resource_floating_ip.go` | `NewFloatingIPResource` |
| `iic_floating_ip_association` | `resource_floating_ip_association.go` | `NewFloatingIPAssociationResource` |
| `iic_volume` | `resource_volume.go` | `NewVolumeResource` |
| `iic_volume_attachment` | `resource_volume_attachment.go` | `NewVolumeAttachmentResource` |

Tests go in `resource_<name>_test.go`. Register the resource in
`resourceFactories` in `internal/provider/registry.go`, and add
`examples/resources/<name>/resource.tf` and `import.sh` for the docs. Put new API calls in `internal/client/endpoints.go` and new
types in `internal/client/types.go`; add a GET response as a fixture
in `internal/client/testdata/` when you learn a new shape. Anonymise it first:
replace IDs, names, addresses and keys with fake values (fake UUIDs, RFC 5737
or private example addresses, `example-*` names) and keep the JSON shape and
field names exactly as the API returns them. Never save passwords, private
keys or tokens in fixtures. The server list redacts
`boot_script`.

### Getting the client

```go
type volumeResource struct{ data *ProviderData } // ProviderData{Client *client.Client; Guard *guard.Guard}

func (r *volumeResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.data = providerDataFrom(req.ProviderData, &resp.Diagnostics) // nil before provider config: just return
}
```

Start every CRUD method with `if unconfigured(r.data, &resp.Diagnostics) { return }`.

### Ownership guard (mandatory)

`managed_name_prefixes` is an opt-in safety feature for projects shared with
other teams or production. When it is unset the guard is disabled and every
check below passes; when it is set, only objects whose names start with one of
the prefixes may be changed. Every resource must call the guard either way:

| Step | Call | Name to check |
|---|---|---|
| Create | `r.data.Guard.CheckCreate("volume", plan.Name)` | planned name |
| Update | `CheckModify(kind, id, live.Name)`. On rename, also `CheckRename(kind, id, plan.Name)` | **live** name from a fresh GET, not from state |
| Delete | `CheckModify(kind, id, live.Name)` | **live** name from a fresh GET |
| ImportState | `CheckImport(kind, id, live.Name)` | live name |
| Read | never blocked | – |

Return the error as `resp.Diagnostics.AddError("Refusing to ...", err.Error())`
**before** any write call. Objects without their own name are checked through
the named parent they change:
- `security_group_rule`: the security group.
- `volume_attachment`: the server and the volume.
- `floating_ip_association`: the floating IP and the server.

Existing floating IPs have empty names, so `iic_floating_ip` must require
`name`. If Delete finds the object already gone (`client.IsNotFound`), succeed
without a guard check.

### Async operations and waits

Many writes return 202 and complete later. Wait with the client helpers. Each
helper honours the ctx deadline and polls every `poll_interval` (provider
setting, 10ms in tests):

- `WaitServer(ctx, id, []string{"ACTIVE"}, false)`: after create, start, or resize. Fails fast on `ERROR` with `status_reason`.
- `WaitServer(ctx, id, nil, true)`: after `DeleteServer`. Returns `(nil, nil)` once GET is 404 or the status is DELETED.
- `WaitVolume(ctx, id, []string{"available"})`: after create, detach or extend. Use `"in-use"` after attach. Fails fast on any `error*` status.
- `WaitVolumeDeleted(ctx, id)`: after `DeleteVolume`.
- `WaitVolumeAttached(ctx, serverID, volumeID, attached)`: uses `GET /servers/{id}/volumes`, the authoritative attachment list that includes the device.
- `WaitFor(ctx, what, func(ctx) (done bool, err error))`: for anything else, such as floating IP status.

The client never retries writes. After a failed or timed-out write, re-read
and decide. Do not call create again blindly: you could end up with two VMs.
If Create fails after the object exists (for example, the wait fails), call
`resp.State.SetAttribute(ctx, path.Root("id"), id)` before returning the
error, so the object is tracked and destroyed, not leaked.

### Timeouts

Use `github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts`:

```go
// schema
Blocks: map[string]schema.Block{
	"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Update: true, Delete: true}),
},
// model
Timeouts timeouts.Value `tfsdk:"timeouts"`
// Create
d, diags := plan.Timeouts.Create(ctx, 20*time.Minute)
resp.Diagnostics.Append(diags...)
ctx, cancel := context.WithTimeout(ctx, d)
defer cancel()
```

Suggested defaults: server create 20m and delete 10m; volume 10m; other resources 5m.

### Read and not-found

```go
s, err := r.data.Client.GetServer(ctx, state.ID.ValueString())
if client.IsNotFound(err) {
	resp.State.RemoveResource(ctx) // gone outside tofu: plan will recreate it
	return
}
if err != nil { resp.Diagnostics.AddError("Reading server failed", err.Error()); return }
```

`IsNotFound` covers the live behaviour: 404 with `errorCode` 15000001
("record not found[...]") for every VPS object, including sub-paths of
unknown servers. It also tolerates 400/500 responses whose message says
"not found". Rules have no GET; use `FindSecurityGroupRule`, which returns
a not-found error when the rule is missing. In Delete, treat not-found as
success.

### Plan modifiers

- `id` and other server-assigned computed values that never change: `stringplanmodifier.UseStateForUnknown()`.
- Fields the API cannot update use `RequiresReplace()`. The API can update only these:
  - server: `name` and `description` (PUT); `sg_ids` per NIC (PUT nics/{nic}). Flavor resize is possible via action but out of scope unless needed.
  - volume: `name` and `description` (PUT); `size` can only grow (extend action). Use RequiresReplace when the size shrinks.
  - security group: `name` and `description`. Rules are separate resources and are immutable (RequiresReplace on every field).
  - floating IP: `name`, `description` and `reserved`.
  - Attachments and associations are immutable (RequiresReplace on everything).
- Write-only inputs the API does not return (`password`, plain `boot_script`): mark them `Sensitive`. Keep the planned value in state and never read it back. `GET server` returns `boot_script` base64-encoded, so compare it decoded if you read it.

### Import

Import by ID with `resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)`.
Before that, implement `ImportState` so it GETs the object and runs
`CheckImport`. For composite resources, use `<parent>/<child>` IDs, for
example `sg_id/rule_id`, `server_id/volume_id`, or `fip_id` for an
association. Split them in `ImportState`.

### Tests

Unit tests use the fake API in `internal/fakeapi`. It serves the captured
fixtures for every GET and lets you register handlers on top. The tests run
with the real `tofu` binary through `terraform-plugin-testing`; `TestMain` in
`provider_test.go` finds `tofu` in `$PATH` or `~/.local/bin`.

```go
func TestVolume(t *testing.T) {
	requireTofu(t)
	srv := fakeapi.New(t)
	vols := fakeapi.NewCollection("Volume")
	srv.HandleVPS("POST /volumes", func(w http.ResponseWriter, r *http.Request) {
		in := fakeapi.Body(r)
		in["id"], in["status"] = vols.NewID(), "available"
		vols.Put(in)
		fakeapi.JSON(w, 201, in)
	})
	srv.HandleVPS("GET /volumes/{id}", vols.GetHandler())
	srv.HandleVPS("DELETE /volumes/{id}", vols.DeleteHandler(http.StatusNoContent))

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: srv.ProviderBlock() + `resource "iic_volume" "v" { name = "example-t" ... }`},
			{Config: srv.ProviderBlock() + `resource "iic_volume" "v" { name = "prod-t" ... }`,
				ExpectError: regexp.MustCompile("refusing")},
		},
	})
}
```

Every resource test must cover:
1. Create, read and destroy.
2. Update in place, and replacement where it applies.
3. Import.
4. Removal from state when the object disappears outside tofu (delete it from the collection between steps).
5. The guard: refused create, and refused delete/import of a non-prefixed object. `srv.ProviderBlock()` sets `managed_name_prefixes = ["example-"]` (`ProviderBlockUnguarded()` leaves the guard off). Use the non-owned fixture objects, such as server `prod-app` or security group `prod-app`.
6. No write request ever reaches a non-owned object. Check with `srv.WriteRequests()`.

Paths in handlers are relative to `/project/{id}` and use Go 1.22 mux
patterns. Fixture IDs worth knowing:
- `example-cp1` server: `8e90006e-dcb6-428e-b781-67643368439f`
- `example-cp` security group: `51d6dacc-0ada-4042-ba22-c08c67c3bc3a`
- `example-db1-pg` volume: `8ae3e7f8-6f59-4640-b51b-b0a0813387ab`

Unit tests must never reach the real API. If you try a change against a real
project, use a dedicated project or set `managed_name_prefixes` so nothing
outside your test objects can be touched.
