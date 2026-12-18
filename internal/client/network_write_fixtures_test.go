package client

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The write responses captured live on 2026-12-19 decode into the client
// types with the fields the resources rely on.
func TestNetworkWriteFixtures(t *testing.T) {
	load := func(name string, v any) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	var s Server
	load("server_create.json", &s)
	if s.ID == "" || s.Status != "BUILD" || s.RootDiskID != "" || len(s.PrivateIPs) != 0 || s.Image != nil {
		t.Errorf("server create response: %+v", s)
	}

	var sg SecurityGroup
	load("security_group_create.json", &sg)
	if sg.ID == "" || len(sg.Rules) != 2 {
		t.Fatalf("security group create response: %+v", sg)
	}
	for _, r := range sg.Rules {
		if r.Direction != "egress" || r.ID == "" {
			t.Errorf("default rule: %+v", r)
		}
	}

	var f FloatingIP
	load("floatingip_create.json", &f)
	if f.ID == "" || f.Address == "" || f.Status != "DOWN" || !f.Reserved || f.ApprovedAt == "" || f.DeviceID != "" {
		t.Errorf("floating IP create response: %+v", f)
	}
}
