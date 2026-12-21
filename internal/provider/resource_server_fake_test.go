package provider

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/cerulean-works/terraform-provider-iic/internal/fakeapi"
)

// netFake installs stateful fakes for servers (+NICs), security groups
// (+rules) and floating IPs on srv. Objects created through the API live in
// the collections; GETs for anything else fall back to the captured fixtures
// (e.g. the production server "prod-app"), so guard tests can target them.
type netFake struct {
	srv     *fakeapi.Server
	servers *fakeapi.Collection
	sgs     *fakeapi.Collection
	fips    *fakeapi.Collection

	mu   sync.Mutex
	nics map[string]map[string]any // server ID -> its single NIC
	seq  int
	// ignoreFixedIP makes server create assign the next address even when
	// fixed_ip is requested, to test that a mismatch is reported.
	ignoreFixedIP bool
}

const (
	fixtureProdServerID   = "00a57c5d-7bcf-4219-bd90-c97ea895d4c1" // server "prod-app" (not owned)
	fixtureProdSGID       = "2b4ad786-4e0e-4599-824f-9bd7843e7c34" // security group "prod-app" (not owned)
	fixtureProdFIPID      = "01656501-80df-4fc9-931f-b45aa7bcaf23" // unnamed FIP on lb-6 (not owned)
	fixtureNetworkID      = "1d7b9763-e078-4356-b98e-d39f3ea6f349" // network "prod-app"
	fixtureFlavorSmallID  = "fb1c35a0-a52e-4130-92a1-8a58d17b3e4c" // Basic.small
	fixtureFlavorMediumID = "b1820794-3e63-4022-8cfe-c9303c17ba16" // Basic.medium
	fixtureImageID        = "1d66d928-928d-4d4d-adb5-765dd3cf258d" // example-debian:13.1-20260101
	fixtureKeypairID      = "e5f0901f-ca9a-4918-a709-ce8a2fdd4094" // example-key
)

func newNetFake(t *testing.T) *netFake {
	t.Helper()
	f := &netFake{
		srv:     fakeapi.New(t),
		servers: fakeapi.NewCollection("Server"),
		sgs:     fakeapi.NewCollection("SecurityGroup"),
		fips:    fakeapi.NewCollection("FloatingIP"),
		nics:    map[string]map[string]any{},
	}
	f.installServers(t)
	f.installSecurityGroups(t)
	f.installFloatingIPs(t)
	return f
}

// providerHCL is the provider block plus required_providers (an import
// step with its own config runs `tofu init` in a fresh directory and needs
// the source address).
func (f *netFake) providerHCL() string {
	return `
terraform {
  required_providers {
    iic = { source = "registry.opentofu.org/cerulean-works/iic" }
  }
}
` + f.srv.ProviderBlock()
}

// fixtureByID returns an object from a list fixture.
func fixtureByID(t *testing.T, fixture, key, id string) map[string]any {
	var doc map[string][]map[string]any
	fakeapi.DecodeFixture(t, fixture, &doc)
	for _, it := range doc[key] {
		if it["id"] == id {
			return it
		}
	}
	return nil
}

func (f *netFake) installServers(t *testing.T) {
	s := f.srv
	s.HandleVPS("POST /servers", func(w http.ResponseWriter, r *http.Request) {
		in := fakeapi.Body(r)
		id := f.servers.NewID()
		f.mu.Lock()
		f.seq++
		n := f.seq
		f.mu.Unlock()
		nicsIn, _ := in["nics"].([]any)
		if len(nicsIn) != 1 {
			fakeapi.JSON(w, 400, map[string]any{"errorCode": 13000001, "message": "invalid input[nics]"})
			return
		}
		nicIn := nicsIn[0].(map[string]any)
		ip := fmt.Sprintf("10.0.0.%d", 100+n)
		if v, ok := nicIn["fixed_ip"].(string); ok && v != "" && !f.ignoreFixedIP {
			ip = v
		}
		f.mu.Lock()
		f.nics[id] = map[string]any{
			"id": fmt.Sprintf("00000000-0000-4000-9000-%012d", n), "network_id": nicIn["network_id"],
			"addresses": []any{ip}, "sg_ids": nicIn["sg_ids"], "mac": fmt.Sprintf("02:00:00:00:00:%02x", n),
			"network": map[string]any{"id": nicIn["network_id"], "name": "prod-app"}, "floating_ip": nil,
		}
		f.mu.Unlock()
		obj := map[string]any{
			"id": id, "name": in["name"], "description": in["description"], "status": "BUILD",
			"flavor_id": in["flavor_id"], "image_id": in["image_id"], "keypair_id": in["keypair_id"],
			"boot_script": in["boot_script"], "private_ips": []any{}, "root_disk_id": "", "root_disk_size": 120,
			"_ip": ip, "_root": fmt.Sprintf("00000000-0000-4000-a000-%012d", n),
		}
		if obj["description"] == nil {
			obj["description"] = ""
		}
		if obj["keypair_id"] == nil {
			obj["keypair_id"] = ""
		}
		if obj["boot_script"] == nil {
			obj["boot_script"] = ""
		}
		f.servers.Put(obj)
		fakeapi.JSON(w, 201, obj)
	})
	s.HandleVPS("GET /servers/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		o := f.servers.Get(id)
		if o == nil {
			if fx := fixtureByID(t, "servers", "servers", id); fx != nil {
				fakeapi.JSON(w, 200, fx)
				return
			}
			fakeapi.NotFound(w, "Server", id)
			return
		}
		switch o["status"] {
		case "BUILD": // one BUILD answer, then ACTIVE
			f.servers.Update(id, func(m map[string]any) {
				m["status"], m["private_ips"], m["root_disk_id"] = "ACTIVE", []any{m["_ip"]}, m["_root"]
			})
		case "DELETING": // one DELETING answer, then gone
			f.servers.Delete(id)
		}
		fakeapi.JSON(w, 200, o)
	})
	s.HandleVPS("PUT /servers/{id}", func(w http.ResponseWriter, r *http.Request) {
		in := fakeapi.Body(r)
		ok := f.servers.Update(r.PathValue("id"), func(m map[string]any) {
			for _, k := range []string{"name", "description"} {
				if v, ok := in[k]; ok {
					m[k] = v
				}
			}
		})
		if !ok {
			fakeapi.NotFound(w, "Server", r.PathValue("id"))
			return
		}
		fakeapi.JSON(w, 200, f.servers.Get(r.PathValue("id")))
	})
	s.HandleVPS("DELETE /servers/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !f.servers.Update(r.PathValue("id"), func(m map[string]any) { m["status"] = "DELETING" }) {
			fakeapi.NotFound(w, "Server", r.PathValue("id"))
			return
		}
		fakeapi.JSON(w, 202, map[string]any{})
	})
	s.HandleVPS("GET /servers/{id}/nics", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		f.mu.Lock()
		nic, ok := f.nics[id]
		f.mu.Unlock()
		if ok && f.servers.Get(id) != nil {
			fakeapi.JSON(w, 200, map[string]any{"nics": []any{nic}})
			return
		}
		if fixtureByID(t, "servers", "servers", id) != nil {
			fakeapi.Raw(w, 200, fakeapi.Fixture(t, "server_nics"))
			return
		}
		fakeapi.NotFound(w, "Server", id)
	})
	s.HandleVPS("PUT /servers/{id}/nics/{nic}", func(w http.ResponseWriter, r *http.Request) {
		in := fakeapi.Body(r)
		f.mu.Lock()
		defer f.mu.Unlock()
		nic, ok := f.nics[r.PathValue("id")]
		if !ok || nic["id"] != r.PathValue("nic") {
			fakeapi.NotFound(w, "Port", r.PathValue("nic"))
			return
		}
		nic["sg_ids"] = in["sg_ids"]
		fakeapi.JSON(w, 200, map[string]any{})
	})
}

// seedServer adds an ACTIVE server (as if created outside tofu) with one NIC
// in security group sgID, and returns its ID.
func (f *netFake) seedServer(name, sgID string) string {
	id := f.servers.NewID()
	f.servers.Put(map[string]any{
		"id": id, "name": name, "description": "", "status": "ACTIVE", "flavor_id": fixtureFlavorSmallID,
		"image_id": fixtureImageID, "keypair_id": fixtureKeypairID, "boot_script": "", "private_ips": []any{"10.0.0.9"},
		"root_disk_id": "00000000-0000-4000-a000-999999999999", "root_disk_size": 120,
	})
	f.mu.Lock()
	f.nics[id] = map[string]any{
		"id": "00000000-0000-4000-9000-999999999999", "network_id": fixtureNetworkID, "addresses": []any{"10.0.0.9"},
		"sg_ids": []any{sgID}, "mac": "02:00:00:00:00:99", "floating_ip": nil,
	}
	f.mu.Unlock()
	return id
}

func (f *netFake) installSecurityGroups(t *testing.T) {
	s := f.srv
	ruleSeq := 0
	var mu sync.Mutex
	newRuleID := func() string {
		mu.Lock()
		defer mu.Unlock()
		ruleSeq++
		return fmt.Sprintf("00000000-0000-4000-b000-%012d", ruleSeq)
	}
	s.HandleVPS("POST /security_groups", func(w http.ResponseWriter, r *http.Request) {
		in := fakeapi.Body(r)
		if in["description"] == nil {
			in["description"] = ""
		}
		in["id"] = f.sgs.NewID()
		// The live API adds these two egress rules to every new group.
		in["rules"] = []any{
			map[string]any{"id": newRuleID(), "direction": "egress", "protocol": "tcp", "port_min": 80, "port_max": 80, "remote_cidr": "169.254.169.254/32"},
			map[string]any{"id": newRuleID(), "direction": "egress", "protocol": "udp", "port_min": 67, "port_max": 68, "remote_cidr": "0.0.0.0/0"},
		}
		f.sgs.Put(in)
		fakeapi.JSON(w, 201, in)
	})
	s.HandleVPS("GET /security_groups/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if o := f.sgs.Get(id); o != nil {
			fakeapi.JSON(w, 200, o)
			return
		}
		if fx := fixtureByID(t, "security_groups_detail", "security_groups", id); fx != nil {
			fakeapi.JSON(w, 200, fx)
			return
		}
		fakeapi.NotFound(w, "SecurityGroup", id)
	})
	s.HandleVPS("PUT /security_groups/{id}", func(w http.ResponseWriter, r *http.Request) {
		in := fakeapi.Body(r)
		if !f.sgs.Update(r.PathValue("id"), func(m map[string]any) {
			for _, k := range []string{"name", "description"} {
				if v, ok := in[k]; ok {
					m[k] = v
				}
			}
		}) {
			fakeapi.NotFound(w, "SecurityGroup", r.PathValue("id"))
			return
		}
		fakeapi.JSON(w, 200, f.sgs.Get(r.PathValue("id")))
	})
	s.HandleVPS("DELETE /security_groups/{id}", f.sgs.DeleteHandler(http.StatusNoContent))
	s.HandleVPS("POST /security_groups/{id}/rules", func(w http.ResponseWriter, r *http.Request) {
		in := fakeapi.Body(r)
		for _, k := range []string{"port_min", "port_max"} {
			if in[k] == nil {
				in[k] = float64(0)
			}
		}
		in["protocol"] = strings.ToLower(fmt.Sprint(in["protocol"]))
		conflict := ""
		ok := f.sgs.Update(r.PathValue("id"), func(m map[string]any) {
			rules, _ := m["rules"].([]any)
			for _, x := range rules {
				rr := x.(map[string]any)
				if rr["direction"] == in["direction"] && rr["protocol"] == in["protocol"] && rr["remote_cidr"] == in["remote_cidr"] &&
					fmt.Sprint(rr["port_min"]) == fmt.Sprint(in["port_min"]) && fmt.Sprint(rr["port_max"]) == fmt.Sprint(in["port_max"]) {
					conflict = rr["id"].(string)
					return
				}
			}
			in["id"] = newRuleID()
			// The live API returns rules in no particular order: prepend.
			m["rules"] = append([]any{in}, rules...)
		})
		if !ok {
			fakeapi.NotFound(w, "SecurityGroup", r.PathValue("id"))
			return
		}
		if conflict != "" {
			fakeapi.JSON(w, 409, map[string]any{"errorCode": 16660004,
				"message": "resource conflict[(neutron)Security group rule already exists. Rule id is " + conflict + ".]"})
			return
		}
		fakeapi.JSON(w, 200, f.sgs.Get(r.PathValue("id")))
	})
	s.HandleVPS("DELETE /security_groups/{id}/rules/{rule}", func(w http.ResponseWriter, r *http.Request) {
		found := false
		f.sgs.Update(r.PathValue("id"), func(m map[string]any) {
			rules, _ := m["rules"].([]any)
			var keep []any
			for _, x := range rules {
				if x.(map[string]any)["id"] == r.PathValue("rule") {
					found = true
					continue
				}
				keep = append(keep, x)
			}
			m["rules"] = keep
		})
		if !found {
			fakeapi.JSON(w, 404, map[string]any{"errorCode": 11020004, "message": "Resource Not Found[sg rule not found, id=" + r.PathValue("rule") + "]"})
			return
		}
		fakeapi.JSON(w, 200, f.sgs.Get(r.PathValue("id")))
	})
}

// removeRule deletes a rule from a fake group (out-of-band drift).
func (f *netFake) removeRule(sgID, ruleID string) {
	f.sgs.Update(sgID, func(m map[string]any) {
		rules, _ := m["rules"].([]any)
		var keep []any
		for _, x := range rules {
			if x.(map[string]any)["id"] != ruleID {
				keep = append(keep, x)
			}
		}
		m["rules"] = keep
	})
}

func (f *netFake) installFloatingIPs(t *testing.T) {
	s := f.srv
	n := 0
	s.HandleVPS("POST /floatingips", func(w http.ResponseWriter, r *http.Request) {
		in := fakeapi.Body(r)
		n++
		obj := map[string]any{
			"id": f.fips.NewID(), "name": in["name"], "description": in["description"],
			"status": "DOWN", "reserved": true, "address": fmt.Sprintf("203.0.113.%d", n),
			"extnet_id": "0038f5d2-ec7b-4e26-8fb2-492d33fc664a", "approvedAt": "2026-12-19T00:00:00Z",
			"device_type": "", "device_id": "", "device_name": "", "port_id": "", "state": true,
		}
		if obj["name"] == nil {
			obj["name"] = ""
		}
		if obj["description"] == nil {
			obj["description"] = ""
		}
		f.fips.Put(obj)
		fakeapi.JSON(w, 201, obj)
	})
	s.HandleVPS("GET /floatingips/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if o := f.fips.Get(id); o != nil {
			fakeapi.JSON(w, 200, o)
			return
		}
		if fx := fixtureByID(t, "floatingips", "floating_ips", id); fx != nil {
			fakeapi.JSON(w, 200, fx)
			return
		}
		fakeapi.NotFound(w, "FloatingIP", id)
	})
	s.HandleVPS("PUT /floatingips/{id}", func(w http.ResponseWriter, r *http.Request) {
		in := fakeapi.Body(r)
		if !f.fips.Update(r.PathValue("id"), func(m map[string]any) {
			for _, k := range []string{"name", "description", "reserved"} {
				if v, ok := in[k]; ok {
					m[k] = v
				}
			}
		}) {
			fakeapi.NotFound(w, "FloatingIP", r.PathValue("id"))
			return
		}
		fakeapi.JSON(w, 200, f.fips.Get(r.PathValue("id")))
	})
	s.HandleVPS("DELETE /floatingips/{id}", f.fips.DeleteHandler(http.StatusNoContent))
	s.HandleVPS("POST /floatingips/{id}/disassociate", func(w http.ResponseWriter, r *http.Request) {
		if !f.fips.Update(r.PathValue("id"), func(m map[string]any) {
			m["device_type"], m["device_id"], m["device_name"], m["port_id"], m["status"] = "", "", "", "", "DOWN"
		}) {
			fakeapi.NotFound(w, "FloatingIP", r.PathValue("id"))
			return
		}
		fakeapi.JSON(w, 202, map[string]any{})
	})
	s.HandleVPS("POST /servers/{svr}/nics/{nic}/floatingip", func(w http.ResponseWriter, r *http.Request) {
		in := fakeapi.Body(r)
		fid, _ := in["fip_id"].(string)
		if fid == "" {
			t.Errorf("association without fip_id would allocate a new floating IP")
			fakeapi.JSON(w, 400, map[string]any{"message": "fip_id required in this fake"})
			return
		}
		svr := f.servers.Get(r.PathValue("svr"))
		if svr == nil {
			fakeapi.NotFound(w, "Server", r.PathValue("svr"))
			return
		}
		if !f.fips.Update(fid, func(m map[string]any) {
			m["device_type"], m["device_id"], m["device_name"], m["port_id"], m["status"] = "server", svr["id"], svr["name"], r.PathValue("nic"), "ACTIVE"
		}) {
			fakeapi.NotFound(w, "FloatingIP", fid)
			return
		}
		fakeapi.JSON(w, 200, f.fips.Get(fid))
	})
}
