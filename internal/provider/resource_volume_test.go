package provider

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/cerulean-works/terraform-provider-iic/internal/fakeapi"
)

// Fixture objects that belong to other teams (the guard must refuse them).
const (
	volFixtureProdServerID = "00a57c5d-7bcf-4219-bd90-c97ea895d4c1" // server "prod-app"
	volFixtureDataVolumeID = "96001380-f806-450e-b597-2b450d7947db" // volume "data", attached to prod-app
)

// volumeFake is a stateful fake of the volume and server-volume endpoints.
// Volumes go through the transitional statuses the live API shows
// (creating, attaching, detaching, extending): each GET moves a volume one
// step towards its target, so the provider's waits are exercised.
type volumeFake struct {
	t       *testing.T
	srv     *fakeapi.Server
	vols    *fakeapi.Collection
	servers *fakeapi.Collection

	mu      sync.Mutex
	devices map[string]map[string]string // server -> volume -> device
}

func newVolumeFake(t *testing.T) *volumeFake {
	f := &volumeFake{
		t:       t,
		srv:     fakeapi.New(t),
		vols:    fakeapi.NewCollection("Volume"),
		servers: fakeapi.NewCollection("Server"),
		devices: map[string]map[string]string{},
	}
	// Fixture volumes and servers stay readable (they are other teams').
	var vdoc struct {
		Volumes []map[string]any `json:"volumes"`
	}
	fakeapi.DecodeFixture(t, "volumes_detail", &vdoc)
	for _, v := range vdoc.Volumes {
		f.vols.Put(v)
	}
	var sdoc struct {
		Servers []map[string]any `json:"servers"`
	}
	fakeapi.DecodeFixture(t, "servers", &sdoc)
	for _, s := range sdoc.Servers {
		f.servers.Put(s)
	}
	f.addServer("example-test-a")
	f.addServer("example-test-b")
	f.devices[volFixtureProdServerID] = map[string]string{volFixtureDataVolumeID: "/dev/vdb"}

	s := f.srv
	s.HandleVPS("GET /servers/{id}", f.servers.GetHandler())
	s.HandleVPS("GET /volumes/{id}", f.getVolume)
	s.HandleVPS("POST /volumes", f.createVolume)
	s.HandleVPS("PUT /volumes/{id}", f.updateVolume)
	s.HandleVPS("POST /volumes/{id}/action", f.volumeAction)
	s.HandleVPS("DELETE /volumes/{id}", f.deleteVolume)
	s.HandleVPS("GET /servers/{id}/volumes", f.serverVolumes)
	s.HandleVPS("POST /servers/{sid}/volumes/{vid}", f.attach)
	s.HandleVPS("DELETE /servers/{sid}/volumes/{vid}", f.detach)
	return f
}

// fake server IDs: example-test-a -> ...0001 style IDs from the collection.
func (f *volumeFake) addServer(name string) string {
	id := f.servers.NewID()
	f.servers.Put(map[string]any{"id": id, "name": name, "status": "ACTIVE"})
	return id
}

func (f *volumeFake) serverID(name string) string {
	for _, s := range f.servers.List() {
		if s["name"] == name {
			return s["id"].(string)
		}
	}
	panic("no server " + name)
}

func volumeBadRequest(w http.ResponseWriter, msg string) {
	fakeapi.JSON(w, http.StatusBadRequest, map[string]any{"errorCode": 15000003, "message": msg})
}

func (f *volumeFake) getVolume(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v := f.vols.Get(id)
	if v == nil {
		fakeapi.NotFound(w, "Volume", id)
		return
	}
	delete(v, "_next")
	fakeapi.JSON(w, 200, v)
	// Advance one step after answering, so the caller sees every
	// transitional status at least once.
	gone := false
	f.vols.Update(id, func(o map[string]any) {
		next, _ := o["_next"].([]any)
		if len(next) == 0 {
			return
		}
		if next[0] == "_gone" {
			gone = true
			return
		}
		o["status"], o["_next"] = next[0], next[1:]
	})
	if gone {
		f.vols.Delete(id)
	}
}

// volumeSetStatus sets the current status and the statuses later GETs step through
// ("_gone" deletes the volume).
func volumeSetStatus(o map[string]any, now string, next ...any) {
	o["status"], o["_next"] = now, next
}

func (f *volumeFake) createVolume(w http.ResponseWriter, r *http.Request) {
	// Start from the live 201 response and apply the request.
	var v map[string]any
	fakeapi.DecodeFixture(f.t, "volume_create", &v)
	v["description"] = ""
	for k, val := range fakeapi.Body(r) {
		v[k] = val
	}
	v["id"] = f.vols.NewID()
	volumeSetStatus(v, "creating", "creating", "available") // live: ~7-13s
	f.vols.Put(v)
	fakeapi.JSON(w, http.StatusCreated, v)
}

func (f *volumeFake) updateVolume(w http.ResponseWriter, r *http.Request) {
	in := fakeapi.Body(r)
	id := r.PathValue("id")
	if !f.vols.Update(id, func(o map[string]any) {
		for _, k := range []string{"name", "description"} {
			if v, ok := in[k]; ok {
				o[k] = v
			}
		}
	}) {
		fakeapi.NotFound(w, "Volume", id)
		return
	}
	fakeapi.JSON(w, 200, f.vols.Get(id))
}

func (f *volumeFake) volumeAction(w http.ResponseWriter, r *http.Request) {
	in := fakeapi.Body(r)
	id := r.PathValue("id")
	v := f.vols.Get(id)
	if v == nil {
		fakeapi.NotFound(w, "Volume", id)
		return
	}
	if in["action"] != "extend" {
		volumeBadRequest(w, "unsupported action in fake")
		return
	}
	newSize := in["new_size"].(float64)
	if newSize <= v["size"].(float64) {
		// Live: 400 errorCode 11020001.
		fakeapi.JSON(w, http.StatusBadRequest, map[string]any{"errorCode": 11020001,
			"message": fmt.Sprintf("Invalid Input[new size must greater than original size, new=%v, original=%v]", newSize, v["size"])})
		return
	}
	f.vols.Update(id, func(o map[string]any) {
		volumeSetStatus(o, "extending", "extending", o["status"]) // live: ~13s, size changes at the end
		o["size"] = newSize
	})
	w.WriteHeader(http.StatusAccepted)
}

func (f *volumeFake) deleteVolume(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v := f.vols.Get(id)
	if v == nil {
		fakeapi.NotFound(w, "Volume", id)
		return
	}
	if v["status"] != "available" {
		// Live: 400 errorCode 16660002 "bad request[(cinder)Invalid volume: Volume status must be available or error ...]".
		fakeapi.JSON(w, http.StatusBadRequest, map[string]any{"errorCode": 16660002,
			"message": "bad request[(cinder)Invalid volume: Volume status must be available or error ...]"})
		return
	}
	f.vols.Update(id, func(o map[string]any) { volumeSetStatus(o, "DELETING", "_gone") }) // live: uppercase, ~12s
	w.WriteHeader(http.StatusNoContent)
}

func (f *volumeFake) serverVolumes(w http.ResponseWriter, r *http.Request) {
	sid := r.PathValue("id")
	if f.servers.Get(sid) == nil {
		fakeapi.NotFound(w, "Server", sid)
		return
	}
	disks := []any{map[string]any{"system": true, "volume_id": "root-" + sid, "device": "/dev/vda", "volume": nil}}
	f.mu.Lock()
	var ids []string
	for vid := range f.devices[sid] {
		ids = append(ids, vid)
	}
	slices.Sort(ids)
	for _, vid := range ids {
		v := f.vols.Get(vid)
		delete(v, "_next")
		disks = append(disks, map[string]any{"system": false, "volume_id": vid, "device": f.devices[sid][vid], "volume": v})
	}
	f.mu.Unlock()
	fakeapi.JSON(w, 200, map[string]any{"disks": disks})
}

func (f *volumeFake) attach(w http.ResponseWriter, r *http.Request) {
	sid, vid := r.PathValue("sid"), r.PathValue("vid")
	s, v := f.servers.Get(sid), f.vols.Get(vid)
	if s == nil {
		fakeapi.NotFound(w, "Server", sid)
		return
	}
	if v == nil {
		fakeapi.NotFound(w, "Volume", vid)
		return
	}
	if v["status"] != "available" {
		volumeBadRequest(w, "volume is not available")
		return
	}
	f.mu.Lock()
	if f.devices[sid] == nil {
		f.devices[sid] = map[string]string{}
	}
	f.devices[sid][vid] = fmt.Sprintf("/dev/vd%c", 'b'+len(f.devices[sid]))
	f.mu.Unlock()
	f.vols.Update(vid, func(o map[string]any) {
		volumeSetStatus(o, "reserved", "attaching", "in-use") // live: ~24s
		o["attachments"] = []any{map[string]any{"id": sid, "name": s["name"]}}
	})
	w.WriteHeader(http.StatusAccepted)
}

func (f *volumeFake) detach(w http.ResponseWriter, r *http.Request) {
	sid, vid := r.PathValue("sid"), r.PathValue("vid")
	f.mu.Lock()
	_, ok := f.devices[sid][vid]
	delete(f.devices[sid], vid)
	f.mu.Unlock()
	if !ok {
		// Live: 404 errorCode 11020004 "Resource Not Found[volume not found, id=...]".
		fakeapi.JSON(w, http.StatusNotFound, map[string]any{"errorCode": 11020004,
			"message": "Resource Not Found[volume not found, id=" + vid + "]"})
		return
	}
	f.vols.Update(vid, func(o map[string]any) {
		volumeSetStatus(o, "detaching", "detaching", "available") // live: ~11s
		o["attachments"] = []any{}
	})
	w.WriteHeader(http.StatusAccepted)
}

// detachOutOfBand removes an attachment as if someone detached it by hand.
func (f *volumeFake) detachOutOfBand(sid, vid string) {
	f.mu.Lock()
	delete(f.devices[sid], vid)
	f.mu.Unlock()
	f.vols.Update(vid, func(o map[string]any) {
		volumeSetStatus(o, "available")
		o["attachments"] = []any{}
	})
}

// volumeWritesTo returns the write requests whose path mentions id.
func volumeWritesTo(srv *fakeapi.Server, id string) []fakeapi.Request {
	var out []fakeapi.Request
	for _, r := range srv.WriteRequests() {
		if strings.Contains(r.Path, id) {
			out = append(out, r)
		}
	}
	return out
}

// volumeRequiredProviders maps "iic" to this provider's source address. Import
// steps run in a fresh working directory and need it explicitly.
const volumeRequiredProviders = `
terraform {
  required_providers {
    iic = { source = "registry.opentofu.org/cerulean-works/iic" }
  }
}
`

func volumeConfig(f *volumeFake, name, size, extra string) string {
	return volumeRequiredProviders + f.srv.ProviderBlock() + fmt.Sprintf(`
resource "iic_volume" "v" {
  name = %q
  size = %s
  %s
}
`, name, size, extra)
}

func volumeCaptureAttr(addr, key string, out *string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[addr]
		if !ok {
			return fmt.Errorf("%s not in state", addr)
		}
		*out = rs.Primary.Attributes[key]
		return nil
	}
}

func TestVolumeLifecycle(t *testing.T) {
	requireTofu(t)
	f := newVolumeFake(t)
	var id string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: volumeConfig(f, "example-test-v", "10", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					volumeCaptureAttr("iic_volume.v", "id", &id),
					resource.TestCheckResourceAttr("iic_volume.v", "status", "available"),
					resource.TestCheckResourceAttr("iic_volume.v", "type", "SSD"),
					resource.TestCheckResourceAttr("iic_volume.v", "description", ""),
					resource.TestCheckResourceAttr("iic_volume.v", "attached_server_ids.#", "0"),
				),
			},
			// Rename + description + extend in place.
			{
				Config: volumeConfig(f, "example-test-v2", "20", `description = "data"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_volume.v", plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPtr("iic_volume.v", "id", &id),
					resource.TestCheckResourceAttr("iic_volume.v", "name", "example-test-v2"),
					resource.TestCheckResourceAttr("iic_volume.v", "description", "data"),
					resource.TestCheckResourceAttr("iic_volume.v", "size", "20"),
					resource.TestCheckResourceAttr("iic_volume.v", "status", "available"),
				),
			},
			// Import by ID.
			{
				ResourceName:            "iic_volume.v",
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"timeouts"},
			},
			// Shrink plans a replacement (with a data-loss warning).
			{
				Config: volumeConfig(f, "example-test-v2", "5", `description = "data"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_volume.v", plancheck.ResourceActionDestroyBeforeCreate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("iic_volume.v", "size", "5"),
					func(s *terraform.State) error {
						if s.RootModule().Resources["iic_volume.v"].Primary.ID == id {
							return fmt.Errorf("expected a new volume after shrink")
						}
						if f.vols.Get(id) != nil {
							return fmt.Errorf("old volume %s still exists", id)
						}
						return nil
					},
				),
			},
			// Type change replaces too.
			{
				Config: volumeConfig(f, "example-test-v2", "5", `description = "data"`+"\n"+`type = "HDD"`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_volume.v", plancheck.ResourceActionDestroyBeforeCreate),
				}},
			},
		},
	})
	// Extend request carried the right body.
	var extends int
	for _, r := range f.srv.WriteRequests() {
		if strings.HasSuffix(r.Path, "/action") {
			extends++
			if !strings.Contains(string(r.Body), `"action":"extend"`) || !strings.Contains(string(r.Body), `"new_size":20`) {
				t.Fatalf("unexpected action body %s", r.Body)
			}
		}
	}
	if extends != 1 {
		t.Fatalf("want 1 extend, got %d", extends)
	}
	if w := volumeWritesTo(f.srv, volFixtureDataVolumeID); len(w) != 0 {
		t.Fatalf("writes to a non-owned volume: %+v", w)
	}
}

func TestVolumeShrinkWarning(t *testing.T) {
	requireTofu(t)
	f := newVolumeFake(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: volumeConfig(f, "example-test-v", "10", "")},
			{
				// prevent_destroy turns the planned replacement into an
				// error, which proves a replace (not an in-place shrink) is
				// planned.
				Config:      volumeConfig(f, "example-test-v", "9", "lifecycle {\n prevent_destroy = true\n}"),
				ExpectError: regexp.MustCompile(`(?s)prevent_destroy`),
			},
			{Config: volumeConfig(f, "example-test-v", "10", "")},
		},
	})
}

func TestVolumeDisappears(t *testing.T) {
	requireTofu(t)
	f := newVolumeFake(t)
	var id string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: volumeConfig(f, "example-test-v", "1", ""),
				Check:  volumeCaptureAttr("iic_volume.v", "id", &id),
			},
			{
				PreConfig: func() { f.vols.Delete(id) },
				Config:    volumeConfig(f, "example-test-v", "1", ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_volume.v", plancheck.ResourceActionCreate),
				}},
				Check: func(s *terraform.State) error {
					if s.RootModule().Resources["iic_volume.v"].Primary.ID == id {
						return fmt.Errorf("expected a recreated volume")
					}
					return nil
				},
			},
		},
	})
}

func TestVolumeGuard(t *testing.T) {
	requireTofu(t)
	f := newVolumeFake(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config:      volumeConfig(f, "prod-v", "1", ""),
				ExpectError: regexp.MustCompile(`(?is)refusing to create volume.*prod-v`),
			},
			{
				Config:        volumeConfig(f, "data", "2048", ""),
				ResourceName:  "iic_volume.v",
				ImportState:   true,
				ImportStateId: volFixtureDataVolumeID,
				ExpectError:   regexp.MustCompile(`(?s)Refusing to import volume.*"data"`),
			},
			{
				Config: volumeConfig(f, "example-test-v", "1", ""),
			},
			{
				// Renaming to an unmanaged name is refused.
				Config:      volumeConfig(f, "prod-v", "1", ""),
				ExpectError: regexp.MustCompile(`(?is)refusing to rename volume`),
			},
		},
	})
	// The refused rename must not have reached the API.
	for _, r := range f.srv.WriteRequests() {
		if r.Method == http.MethodPut {
			t.Fatalf("rename reached the API: %+v", r)
		}
	}
	if w := volumeWritesTo(f.srv, volFixtureDataVolumeID); len(w) != 0 {
		t.Fatalf("writes to a non-owned volume: %+v", w)
	}
}

// A volume renamed out of band to an unmanaged name can no longer be changed
// or deleted.
func TestVolumeGuardLiveName(t *testing.T) {
	requireTofu(t)
	f := newVolumeFake(t)
	var id string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: volumeConfig(f, "example-test-v", "1", ""),
				Check:  volumeCaptureAttr("iic_volume.v", "id", &id),
			},
			{
				PreConfig:   func() { f.vols.Update(id, func(o map[string]any) { o["name"] = "someone-elses" }) },
				Config:      volumeConfig(f, "example-test-v", "1", ""),
				ExpectError: regexp.MustCompile(`(?s)Refusing to modify volume.*someone-elses`),
			},
			{
				Config:      f.srv.ProviderBlock(),
				ExpectError: regexp.MustCompile(`(?s)Refusing to delete volume.*someone-elses`),
			},
			{
				// Give it back so the test can clean up.
				PreConfig: func() { f.vols.Update(id, func(o map[string]any) { o["name"] = "example-test-v" }) },
				Config:    f.srv.ProviderBlock(),
			},
		},
	})
}

func TestVolumeDeleteAttachedRefused(t *testing.T) {
	requireTofu(t)
	f := newVolumeFake(t)
	sid := f.serverID("example-test-a")
	var id string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: volumeConfig(f, "example-test-v", "1", ""),
				Check:  volumeCaptureAttr("iic_volume.v", "id", &id),
			},
			{
				// Attached outside this configuration: destroying the volume
				// must fail and must not detach it.
				PreConfig: func() {
					f.mu.Lock()
					f.devices[sid] = map[string]string{id: "/dev/vdb"}
					f.mu.Unlock()
					f.vols.Update(id, func(o map[string]any) {
						o["status"] = "in-use"
						o["attachments"] = []any{map[string]any{"id": sid, "name": "example-test-a"}}
					})
				},
				Config:      f.srv.ProviderBlock(),
				ExpectError: regexp.MustCompile(`(?s)Refusing to delete an attached volume.*example-test-a`),
			},
			{
				PreConfig: func() { f.detachOutOfBand(sid, id) },
				Config:    f.srv.ProviderBlock(),
			},
		},
	})
	for _, r := range f.srv.WriteRequests() {
		if strings.Contains(r.Path, "/servers/") {
			t.Fatalf("volume delete must never detach: %+v", r)
		}
	}
}

func volumeAttachmentConfig(f *volumeFake, server string, extra string) string {
	return volumeRequiredProviders + f.srv.ProviderBlock() + fmt.Sprintf(`
resource "iic_volume" "v" {
  name = "example-test-v"
  size = 10
}

resource "iic_volume_attachment" "a" {
  server_id = %q
  volume_id = iic_volume.v.id
}
%s
`, f.serverID(server), extra)
}

func TestVolumeAttachmentLifecycle(t *testing.T) {
	requireTofu(t)
	f := newVolumeFake(t)
	sa, sb := f.serverID("example-test-a"), f.serverID("example-test-b")
	var vid string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: volumeAttachmentConfig(f, "example-test-a", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					volumeCaptureAttr("iic_volume.v", "id", &vid),
					resource.TestCheckResourceAttr("iic_volume_attachment.a", "device", "/dev/vdb"),
					resource.TestCheckResourceAttr("iic_volume_attachment.a", "server_id", sa),
					resource.TestCheckResourceAttrPair("iic_volume_attachment.a", "volume_id", "iic_volume.v", "id"),
					func(s *terraform.State) error {
						want := sa + "/" + vid
						if got := s.RootModule().Resources["iic_volume_attachment.a"].Primary.ID; got != want {
							return fmt.Errorf("id %q, want %q", got, want)
						}
						return nil
					},
				),
			},
			// Refresh picks up in-use status on the volume; plan is clean.
			{
				Config: volumeAttachmentConfig(f, "example-test-a", ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("iic_volume.v", "status", "in-use"),
					resource.TestCheckResourceAttr("iic_volume.v", "attached_server_ids.#", "1"),
					resource.TestCheckResourceAttr("iic_volume.v", "attached_server_ids.0", sa),
				),
			},
			// Extend while attached.
			{
				Config: strings.Replace(volumeAttachmentConfig(f, "example-test-a", ""), "size = 10", "size = 12", 1),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("iic_volume.v", "size", "12"),
					resource.TestCheckResourceAttr("iic_volume.v", "status", "in-use"),
				),
			},
			{
				ResourceName:            "iic_volume_attachment.a",
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"timeouts"},
			},
			// Moving the attachment to another server (what a server
			// replacement does) replaces only the attachment; the volume is
			// kept.
			{
				Config: strings.Replace(volumeAttachmentConfig(f, "example-test-b", ""), "size = 10", "size = 12", 1),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_volume_attachment.a", plancheck.ResourceActionDestroyBeforeCreate),
					plancheck.ExpectResourceAction("iic_volume.v", plancheck.ResourceActionNoop),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPtr("iic_volume.v", "id", &vid),
					resource.TestCheckResourceAttr("iic_volume_attachment.a", "server_id", sb),
					resource.TestCheckResourceAttr("iic_volume_attachment.a", "device", "/dev/vdb"),
				),
			},
			// Detached out of band: the attachment is recreated.
			{
				PreConfig: func() { f.detachOutOfBand(sb, vid) },
				Config:    strings.Replace(volumeAttachmentConfig(f, "example-test-b", ""), "size = 10", "size = 12", 1),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_volume_attachment.a", plancheck.ResourceActionCreate),
					plancheck.ExpectResourceAction("iic_volume.v", plancheck.ResourceActionNoop),
				}},
			},
			// Removing the attachment from config detaches, keeps the volume.
			{
				Config: volumeConfig(f, "example-test-v", "12", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttrPtr("iic_volume.v", "id", &vid),
					func(*terraform.State) error {
						if st := f.vols.Get(vid)["status"]; st != "available" {
							return fmt.Errorf("volume status %v after detach", st)
						}
						return nil
					},
				),
			},
			// The next refresh shows it available and unattached.
			{
				Config: volumeConfig(f, "example-test-v", "12", ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectEmptyPlan(),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("iic_volume.v", "status", "available"),
					resource.TestCheckResourceAttr("iic_volume.v", "attached_server_ids.#", "0"),
				),
			},
			// Attach again, then destroy everything: OpenTofu detaches before
			// deleting the volume.
			{Config: strings.Replace(volumeAttachmentConfig(f, "example-test-a", ""), "size = 10", "size = 12", 1)},
		},
	})
	var volDeletes int
	for _, r := range f.srv.WriteRequests() {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.Path, "/volumes/") {
			volDeletes++
		}
	}
	if volDeletes != 1 {
		t.Fatalf("the volume must be deleted exactly once (final destroy), got %d", volDeletes)
	}
	if f.vols.Get(vid) != nil {
		t.Fatalf("volume not destroyed at the end")
	}
}

// A replaced server (simulated: the server the attachment points at is
// deleted and a new one takes its place) keeps the volume.
func TestVolumeAttachmentServerGone(t *testing.T) {
	requireTofu(t)
	f := newVolumeFake(t)
	sa := f.serverID("example-test-a")
	var vid string
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: volumeAttachmentConfig(f, "example-test-a", ""),
				Check:  volumeCaptureAttr("iic_volume.v", "id", &vid),
			},
			{
				PreConfig: func() {
					f.servers.Delete(sa)
					f.detachOutOfBand(sa, vid)
				},
				Config: volumeAttachmentConfig(f, "example-test-b", ""),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction("iic_volume_attachment.a", plancheck.ResourceActionCreate),
					plancheck.ExpectResourceAction("iic_volume.v", plancheck.ResourceActionNoop),
				}},
				Check: resource.TestCheckResourceAttrPtr("iic_volume.v", "id", &vid),
			},
		},
	})
}

func TestVolumeAttachmentGuard(t *testing.T) {
	requireTofu(t)
	f := newVolumeFake(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			// Attaching an owned volume to someone else's server.
			{
				Config: volumeAttachmentConfig(f, "example-test-a", "") + fmt.Sprintf(`
resource "iic_volume_attachment" "bad" {
  server_id = %q
  volume_id = iic_volume.v.id
}
`, volFixtureProdServerID),
				ExpectError: regexp.MustCompile(`(?s)Refusing to attach volume.*"prod-app"`),
			},
			// Attaching someone else's volume to an owned server.
			{
				Config: volumeAttachmentConfig(f, "example-test-a", "") + fmt.Sprintf(`
resource "iic_volume_attachment" "bad" {
  server_id = %q
  volume_id = %q
}
`, f.serverID("example-test-b"), volFixtureDataVolumeID),
				ExpectError: regexp.MustCompile(`(?s)Refusing to attach volume.*"data"`),
			},
			// Importing someone else's attachment.
			{
				Config: volumeAttachmentConfig(f, "example-test-a", "") + `
resource "iic_volume_attachment" "imp" {
  server_id = "x"
  volume_id = "y"
}
`,
				ResourceName:  "iic_volume_attachment.imp",
				ImportState:   true,
				ImportStateId: volFixtureProdServerID + "/" + volFixtureDataVolumeID,
				ExpectError:   regexp.MustCompile(`(?s)Refusing to import volume attachment.*"prod-app"`),
			},
			{
				Config:        volumeAttachmentConfig(f, "example-test-a", ""),
				ResourceName:  "iic_volume_attachment.a",
				ImportState:   true,
				ImportStateId: "not-a-composite-id",
				ExpectError:   regexp.MustCompile(`Invalid import ID`),
			},
		},
	})
	if w := volumeWritesTo(f.srv, volFixtureProdServerID); len(w) != 0 {
		t.Fatalf("writes to a non-owned server: %+v", w)
	}
	if w := volumeWritesTo(f.srv, volFixtureDataVolumeID); len(w) != 0 {
		t.Fatalf("writes to a non-owned volume: %+v", w)
	}
}

// An attachment whose server is renamed out of band to an unmanaged name
// cannot be detached by the provider.
func TestVolumeAttachmentGuardDelete(t *testing.T) {
	requireTofu(t)
	f := newVolumeFake(t)
	sa := f.serverID("example-test-a")
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: testProviderFactories,
		Steps: []resource.TestStep{
			{Config: volumeAttachmentConfig(f, "example-test-a", "")},
			{
				PreConfig:   func() { f.servers.Update(sa, func(o map[string]any) { o["name"] = "prod-x" }) },
				Config:      volumeConfig(f, "example-test-v", "10", ""),
				ExpectError: regexp.MustCompile(`(?s)Refusing to detach volume.*prod-x`),
			},
			{
				PreConfig: func() { f.servers.Update(sa, func(o map[string]any) { o["name"] = "example-test-a" }) },
				Config:    volumeAttachmentConfig(f, "example-test-a", ""),
			},
		},
	})
}
