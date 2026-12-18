package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cerulean-works/terraform-provider-iic/internal/fakeapi"
)

func newTestClient(t *testing.T, srv *fakeapi.Server) *Client {
	t.Helper()
	c, err := New(Config{
		Endpoint:       srv.Endpoint(),
		ProjectID:      fakeapi.ProjectID,
		APIKey:         fakeapi.APIKey,
		PollInterval:   5 * time.Millisecond,
		RetryBaseDelay: time.Millisecond,
		Version:        "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const (
	cp1ID   = "8e90006e-dcb6-428e-b781-67643368439f"
	db1ID   = "b60c3dcc-b34c-4ae8-b4f0-2f58775ee10e"
	sgCPID  = "51d6dacc-0ada-4042-ba22-c08c67c3bc3a"
	volDB1  = "8ae3e7f8-6f59-4640-b51b-b0a0813387ab"
	tagID   = "1d66d928-928d-4d4d-adb5-765dd3cf258d"
	unknown = "00000000-0000-4000-8000-000000000000"
)

func TestNewDefaults(t *testing.T) {
	c, err := New(Config{ProjectID: "p", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	if c.vpsBase != DefaultEndpoint+"/project/p" || c.vrmBase != DefaultVRMEndpoint+"/project/p" {
		t.Fatalf("bases: %s %s", c.vpsBase, c.vrmBase)
	}
	if c.PollInterval != DefaultPollInterval || c.userAgent != "terraform-provider-iic/dev" {
		t.Fatalf("defaults: %v %s", c.PollInterval, c.userAgent)
	}
	c, _ = New(Config{ProjectID: "p", APIKey: "k", Endpoint: "http://x/vps/api/v1/"})
	if c.vrmBase != "http://x/vrm/api/v1/project/p" {
		t.Fatalf("derived vrm: %s", c.vrmBase)
	}
	if _, err := New(Config{APIKey: "k"}); err == nil {
		t.Fatal("want error without project")
	}
	if _, err := New(Config{ProjectID: "p"}); err == nil {
		t.Fatal("want error without key")
	}
}

func TestHeaders(t *testing.T) {
	srv := fakeapi.New(t)
	var ua, accept string
	srv.HandleVPS("GET /flavors", func(w http.ResponseWriter, r *http.Request) {
		ua, accept = r.Header.Get("User-Agent"), r.Header.Get("Accept")
		fakeapi.JSON(w, 200, map[string]any{"flavors": []any{}})
	})
	if _, err := newTestClient(t, srv).ListFlavors(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if ua != "terraform-provider-iic/test" || accept != "application/json" {
		t.Fatalf("ua=%q accept=%q", ua, accept)
	}

	bad, _ := New(Config{Endpoint: srv.Endpoint(), ProjectID: fakeapi.ProjectID, APIKey: "wrong-secret-value", MaxRetries: -1})
	_, err := bad.ListFlavors(context.Background(), "")
	if StatusCode(err) != 401 {
		t.Fatalf("want 401, got %v", err)
	}
	if strings.Contains(err.Error(), "wrong-secret-value") {
		t.Fatal("API key leaked into error")
	}
}

func TestServers(t *testing.T) {
	c := newTestClient(t, fakeapi.New(t))
	ctx := context.Background()

	all, err := c.ListServers(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 29 {
		t.Fatalf("servers: %d", len(all))
	}
	byName, err := c.ListServers(ctx, "example-cp1")
	if err != nil || len(byName) != 1 || byName[0].ID != cp1ID {
		t.Fatalf("by name: %v %+v", err, byName)
	}

	s, err := c.GetServer(ctx, cp1ID)
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "example-cp1" || s.Status != "ACTIVE" || s.ImageID != tagID ||
		s.Flavor.Name != "Basic.medium" || s.FlavorDetail == nil || s.FlavorDetail.VCPU != 4 ||
		s.Keypair == nil || s.Keypair.Name != "example-key" || len(s.PrivateIPs) != 1 ||
		s.Image == nil || s.Image.RepositoryName != "example-debian" || s.RootDiskID == "" || s.RootDiskSize != 120 {
		t.Fatalf("server decode: %+v", s)
	}
	if script, err := s.DecodedBootScript(); err != nil || !strings.HasPrefix(script, "#!/bin/bash") {
		t.Fatalf("boot script: %q %v", script, err)
	}

	_, err = c.GetServer(ctx, unknown)
	if !IsNotFound(err) || StatusCode(err) != 404 {
		t.Fatalf("want not found, got %v", err)
	}
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != 15000001 || !strings.Contains(ae.Message, "Server not found") || ae.Path != "/servers/"+unknown {
		t.Fatalf("api error: %+v", ae)
	}
}

func TestServerSubresources(t *testing.T) {
	srv := fakeapi.New(t)
	c := newTestClient(t, srv)
	ctx := context.Background()

	nics, err := c.ListServerNICs(ctx, cp1ID)
	if err != nil || len(nics) != 1 {
		t.Fatalf("nics: %v %+v", err, nics)
	}
	n := nics[0]
	if n.ID == "" || n.MAC == "" || n.NetworkID == "" || len(n.Addresses) != 1 || len(n.SGIDs) != 1 || n.SecurityGroups[0].Name != "example-cp" || n.FloatingIP != nil {
		t.Fatalf("nic decode: %+v", n)
	}

	srv.HandleVPS("GET /servers/{id}/nics", func(w http.ResponseWriter, r *http.Request) {
		fakeapi.Raw(w, 200, fakeapi.Fixture(t, "server_nics_floatingip"))
	})
	nics, err = c.ListServerNICs(ctx, "any")
	if err != nil || nics[0].FloatingIP == nil || nics[0].FloatingIP.Address != "192.0.2.11" || nics[0].FloatingIP.PortID != nics[0].ID {
		t.Fatalf("nic with fip: %v %+v", err, nics)
	}

	disks, err := c.ListServerVolumes(ctx, db1ID)
	if err != nil || len(disks) != 2 {
		t.Fatalf("disks: %v %+v", err, disks)
	}
	if !disks[0].System || disks[0].Volume != nil || disks[1].System || disks[1].Device != "/dev/vdb" || disks[1].Volume.Name != "example-db1-pg" {
		t.Fatalf("disk decode: %+v", disks)
	}
}

func TestVolumesSGsFIPsLookups(t *testing.T) {
	c := newTestClient(t, fakeapi.New(t))
	ctx := context.Background()

	v, err := c.GetVolume(ctx, volDB1)
	if err != nil || v.Status != "in-use" || v.Size != 1056 || v.Type != "SSD" || len(v.Attachments) != 1 || v.Attachments[0].ID != db1ID {
		t.Fatalf("volume: %v %+v", err, v)
	}
	vols, err := c.ListVolumes(ctx, "example-db1-pg")
	if err != nil || len(vols) != 1 || vols[0].ID != volDB1 {
		t.Fatalf("volumes by name: %v %+v", err, vols)
	}
	if _, err := c.GetVolume(ctx, unknown); !IsNotFound(err) {
		t.Fatalf("volume not found: %v", err)
	}

	sg, err := c.GetSecurityGroup(ctx, sgCPID)
	if err != nil || sg.Name != "example-cp" || len(sg.Rules) == 0 {
		t.Fatalf("sg: %v %+v", err, sg)
	}
	r := sg.Rules[0]
	if r.ID == "" || r.Direction == "" || r.Protocol != strings.ToLower(r.Protocol) || r.RemoteCIDR == "" {
		t.Fatalf("rule decode: %+v", r)
	}
	if _, rule, err := c.FindSecurityGroupRule(ctx, sgCPID, r.ID); err != nil || rule.ID != r.ID {
		t.Fatalf("find rule: %v", err)
	}
	if _, _, err := c.FindSecurityGroupRule(ctx, sgCPID, unknown); !IsNotFound(err) {
		t.Fatalf("missing rule should be not found: %v", err)
	}

	fips, err := c.ListFloatingIPs(ctx)
	if err != nil || len(fips) == 0 || fips[0].Address == "" || fips[0].DeviceType != "server" || fips[0].PortID == "" {
		t.Fatalf("fips: %v %+v", err, fips)
	}

	fl, err := c.ListFlavors(ctx, "Basic.medium")
	if err != nil || len(fl) != 1 || fl[0].VCPU != 4 || fl[0].Memory != 16384 || fl[0].Disk != 120 {
		t.Fatalf("flavor: %v %+v", err, fl)
	}
	nets, err := c.ListNetworks(ctx, "prod-app")
	if err != nil || len(nets) != 1 || nets[0].CIDR != "10.0.0.0/24" {
		t.Fatalf("network: %v %+v", err, nets)
	}
	kps, err := c.ListKeypairs(ctx, "example-key")
	if err != nil || len(kps) != 1 || !strings.HasPrefix(kps[0].PublicKey, "ssh-ed25519 ") {
		t.Fatalf("keypair: %v %+v", err, kps)
	}
}

func TestImages(t *testing.T) {
	srv := fakeapi.New(t)
	c := newTestClient(t, srv)
	ctx := context.Background()

	repos, err := c.ListRepositories(ctx)
	if err != nil || len(repos) != 3 {
		t.Fatalf("repos: %v %d", err, len(repos))
	}
	tag, err := c.FindImage(ctx, "example-debian", "13.1-20260101")
	if err != nil || tag.ID != tagID || tag.Repository.Name != "example-debian" {
		t.Fatalf("find own image: %v %+v", err, tag)
	}
	tag, err = c.FindImage(ctx, "Ubuntu", "24.04")
	if err != nil || tag.ID != "1f22e43c-aece-4299-952c-b735a05223b8" || !tag.Global {
		t.Fatalf("find global image: %v %+v", err, tag)
	}
	if _, err := c.FindImage(ctx, "Ubuntu", "99.99"); err == nil || !strings.Contains(err.Error(), "no image") {
		t.Fatalf("missing image: %v", err)
	}
	if _, err := c.GetTag(ctx, unknown); err == nil || StatusCode(err) != 403 || IsNotFound(err) {
		t.Fatalf("unknown tag quirk: %v", err)
	}
	if _, err := c.GetRepository(ctx, unknown); !IsNotFound(err) {
		t.Fatalf("unknown repo: %v", err)
	}

	srv.HandleVRM("GET /tags", func(w http.ResponseWriter, r *http.Request) {
		one := map[string]any{"id": "a", "name": "1", "repository": map[string]any{"name": "dup"}}
		two := map[string]any{"id": "b", "name": "1", "repository": map[string]any{"name": "dup"}}
		fakeapi.JSON(w, 200, map[string]any{"tags": []any{one, two}, "total": 2})
	})
	if _, err := c.FindImage(ctx, "dup", "1"); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("ambiguous: %v", err)
	}
}

func TestIsNotFound(t *testing.T) {
	cases := []struct {
		e    *APIError
		want bool
	}{
		{&APIError{StatusCode: 404}, true},
		{&APIError{StatusCode: 400, Code: 15000001}, true},
		{&APIError{StatusCode: 500, Message: "record not found[Server not found]"}, true},
		{&APIError{StatusCode: 400, Body: `{"message":"volume does not exist"}`}, true},
		{&APIError{StatusCode: 400, Message: "invalid cidr"}, false},
		{&APIError{StatusCode: 500, Message: "internal error"}, false},
		{&APIError{StatusCode: 403, Message: "tag (x) is read only for users of other projects"}, false},
		{&APIError{StatusCode: 409, Message: "not found"}, false},
	}
	for _, tc := range cases {
		if got := tc.e.IsNotFound(); got != tc.want {
			t.Errorf("%+v: got %v", tc.e, got)
		}
	}
	if IsNotFound(errors.New("not found")) {
		t.Error("plain errors are never not-found")
	}
}

func TestRetries(t *testing.T) {
	srv := fakeapi.New(t)
	c := newTestClient(t, srv)
	ctx := context.Background()

	var n atomic.Int32
	srv.HandleVPS("GET /flavors", func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) < 3 {
			fakeapi.JSON(w, 502, map[string]any{"message": "bad gateway"})
			return
		}
		fakeapi.JSON(w, 200, map[string]any{"flavors": []any{}})
	})
	if _, err := c.ListFlavors(ctx, ""); err != nil || n.Load() != 3 {
		t.Fatalf("GET retry: err=%v calls=%d", err, n.Load())
	}

	var posts atomic.Int32
	srv.HandleVPS("POST /volumes", func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		fakeapi.JSON(w, 500, map[string]any{"message": "boom"})
	})
	if _, err := c.CreateVolume(ctx, VolumeCreateInput{Name: "x", Type: "SSD", Size: 1}); StatusCode(err) != 500 || posts.Load() != 1 {
		t.Fatalf("POST must not retry: err=%v calls=%d", err, posts.Load())
	}

	var gets atomic.Int32
	srv.HandleVPS("GET /servers/{id}", func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		fakeapi.NotFound(w, "Server", r.PathValue("id"))
	})
	if _, err := c.GetServer(ctx, "x"); !IsNotFound(err) || gets.Load() != 1 {
		t.Fatalf("404 must not retry: calls=%d", gets.Load())
	}

	var always atomic.Int32
	srv.HandleVPS("GET /networks", func(w http.ResponseWriter, r *http.Request) {
		always.Add(1)
		fakeapi.JSON(w, 503, map[string]any{"message": "down"})
	})
	if _, err := c.ListNetworks(ctx, ""); StatusCode(err) != 503 || always.Load() != int32(DefaultMaxRetries+1) {
		t.Fatalf("exhausted retries: err=%v calls=%d", err, always.Load())
	}
}

func TestPostRedirectNotFollowed(t *testing.T) {
	srv := fakeapi.New(t)
	c := newTestClient(t, srv)
	var gets atomic.Int32
	srv.HandleVPS("POST /floatingips", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.Endpoint()+"/project/"+fakeapi.ProjectID+"/floatingips/", http.StatusMovedPermanently)
	})
	srv.HandleVPS("GET /floatingips/", func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		fakeapi.JSON(w, 200, map[string]any{})
	})
	_, err := c.CreateFloatingIP(context.Background(), FloatingIPCreateInput{Name: "example-x"})
	if StatusCode(err) != 301 || gets.Load() != 0 {
		t.Fatalf("redirected POST: err=%v gets=%d", err, gets.Load())
	}
}

func TestCreateServerEncodesSecrets(t *testing.T) {
	srv := fakeapi.New(t)
	c := newTestClient(t, srv)
	var body map[string]any
	srv.HandleVPS("POST /servers", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		fakeapi.JSON(w, 201, map[string]any{"id": "new", "name": "example-x", "status": "BUILD"})
	})
	s, err := c.CreateServer(context.Background(), ServerCreateInput{
		Name: "example-x", FlavorID: "f", ImageID: "i", KeypairID: "k",
		NICs:       []ServerNICInput{{NetworkID: "n", SGIDs: []string{"sg"}, FixedIP: "10.0.0.9"}},
		Volumes:    []ServerVolumeInput{{VolumeID: "v"}},
		Password:   "pw",
		BootScript: "#!/bin/sh\n",
	})
	if err != nil || s.Status != "BUILD" {
		t.Fatal(err)
	}
	if body["password"] != base64.StdEncoding.EncodeToString([]byte("pw")) ||
		body["boot_script"] != base64.StdEncoding.EncodeToString([]byte("#!/bin/sh\n")) {
		t.Fatalf("not base64: %v", body)
	}
	nic := body["nics"].([]any)[0].(map[string]any)
	if nic["fixed_ip"] != "10.0.0.9" || body["volumes"].([]any)[0].(map[string]any)["volume_id"] != "v" {
		t.Fatalf("body: %v", body)
	}
	if _, ok := body["description"]; ok {
		t.Fatal("empty description should be omitted")
	}
}

func TestCreateSecurityGroupRule(t *testing.T) {
	srv := fakeapi.New(t)
	c := newTestClient(t, srv)
	rules := []map[string]any{{"id": "r1", "direction": "ingress", "protocol": "tcp", "port_min": 22, "port_max": 22, "remote_cidr": "10.0.0.0/8"}}
	sg := func() map[string]any { return map[string]any{"id": "sg", "name": "example-x", "rules": rules} }
	srv.HandleVPS("GET /security_groups/{id}", func(w http.ResponseWriter, r *http.Request) { fakeapi.JSON(w, 200, sg()) })
	srv.HandleVPS("POST /security_groups/{id}/rules", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		in["id"] = "r2"
		in["protocol"] = strings.ToLower(in["protocol"].(string))
		rules = append(rules, in)
		fakeapi.JSON(w, 200, sg())
	})
	// Same tuple as r1 except protocol case; r1 existed before, so r2 is new.
	rule, err := c.CreateSecurityGroupRule(context.Background(), "sg", SecurityGroupRuleInput{Direction: "ingress", Protocol: "TCP", PortMin: 22, PortMax: 22, RemoteCIDR: "10.0.0.0/8"})
	if err != nil || rule.ID != "r2" {
		t.Fatalf("rule: %v %+v", err, rule)
	}
}

func TestWaitServer(t *testing.T) {
	srv := fakeapi.New(t)
	c := newTestClient(t, srv)
	ctx := context.Background()

	var polls atomic.Int32
	srv.HandleVPS("GET /servers/{id}", func(w http.ResponseWriter, r *http.Request) {
		st := "BUILD"
		if polls.Add(1) >= 3 {
			st = "ACTIVE"
		}
		fakeapi.JSON(w, 200, map[string]any{"id": r.PathValue("id"), "name": "example-x", "status": st})
	})
	s, err := c.WaitServer(ctx, "a", []string{"ACTIVE"}, false)
	if err != nil || s.Status != "ACTIVE" || polls.Load() != 3 {
		t.Fatalf("wait active: %v %+v polls=%d", err, s, polls.Load())
	}

	srv.HandleVPS("GET /servers/{id}", func(w http.ResponseWriter, r *http.Request) {
		fakeapi.JSON(w, 200, map[string]any{"id": "a", "name": "example-x", "status": "ERROR", "status_reason": "No valid host was found"})
	})
	if _, err := c.WaitServer(ctx, "a", []string{"ACTIVE"}, false); err == nil || !strings.Contains(err.Error(), "No valid host") {
		t.Fatalf("wait error: %v", err)
	}

	var del atomic.Int32
	srv.HandleVPS("GET /servers/{id}", func(w http.ResponseWriter, r *http.Request) {
		if del.Add(1) < 2 {
			fakeapi.JSON(w, 200, map[string]any{"id": "a", "status": "ACTIVE"})
			return
		}
		fakeapi.NotFound(w, "Server", "a")
	})
	if s, err := c.WaitServer(ctx, "a", nil, true); err != nil || s != nil {
		t.Fatalf("wait gone: %v %+v", err, s)
	}

	srv.HandleVPS("GET /servers/{id}", func(w http.ResponseWriter, r *http.Request) {
		fakeapi.JSON(w, 200, map[string]any{"id": "a", "status": "BUILD"})
	})
	tctx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	if _, err := c.WaitServer(tctx, "a", []string{"ACTIVE"}, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wait deadline: %v", err)
	}
}

func TestWaitVolume(t *testing.T) {
	srv := fakeapi.New(t)
	c := newTestClient(t, srv)
	ctx := context.Background()

	var polls atomic.Int32
	srv.HandleVPS("GET /volumes/{id}", func(w http.ResponseWriter, r *http.Request) {
		st := "creating"
		if polls.Add(1) >= 2 {
			st = "available"
		}
		fakeapi.JSON(w, 200, map[string]any{"id": "v", "name": "example-v", "status": st})
	})
	if v, err := c.WaitVolume(ctx, "v", []string{"available"}); err != nil || v.Status != "available" {
		t.Fatalf("wait available: %v", err)
	}

	srv.HandleVPS("GET /volumes/{id}", func(w http.ResponseWriter, r *http.Request) {
		fakeapi.JSON(w, 200, map[string]any{"id": "v", "status": "error_extending", "status_reason": "backend full"})
	})
	if _, err := c.WaitVolume(ctx, "v", []string{"available"}); err == nil || !strings.Contains(err.Error(), "backend full") {
		t.Fatalf("wait error: %v", err)
	}

	srv.HandleVPS("GET /volumes/{id}", func(w http.ResponseWriter, r *http.Request) { fakeapi.NotFound(w, "Volume", "v") })
	if err := c.WaitVolumeDeleted(ctx, "v"); err != nil {
		t.Fatalf("wait deleted: %v", err)
	}

	srv.HandleVPS("GET /servers/{id}/volumes", func(w http.ResponseWriter, r *http.Request) {
		fakeapi.Raw(w, 200, fakeapi.Fixture(t, "server_volumes"))
	})
	if d, err := c.WaitVolumeAttached(ctx, db1ID, volDB1, true); err != nil || d.Device != "/dev/vdb" {
		t.Fatalf("wait attached: %v %+v", err, d)
	}
	if _, err := c.WaitVolumeAttached(ctx, db1ID, unknown, false); err != nil {
		t.Fatalf("wait detached: %v", err)
	}
}
