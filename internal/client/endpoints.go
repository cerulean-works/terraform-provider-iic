package client

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

func esc(id string) string { return url.PathEscape(id) }

func withQuery(path string, q url.Values) string {
	if len(q) == 0 {
		return path
	}
	return path + "?" + q.Encode()
}

// ---------------------------------------------------------------- servers

// ListServers lists servers. If name is non-empty the API filters by exact
// name (the result is also filtered client-side to be safe).
func (c *Client) ListServers(ctx context.Context, name string) ([]Server, error) {
	q := url.Values{}
	if name != "" {
		q.Set("name", name)
	}
	var out struct {
		Servers []Server `json:"servers"`
	}
	if err := c.do(ctx, vps, http.MethodGet, withQuery("/servers", q), nil, &out); err != nil {
		return nil, err
	}
	if name == "" {
		return out.Servers, nil
	}
	res := out.Servers[:0]
	for _, s := range out.Servers {
		if s.Name == name {
			res = append(res, s)
		}
	}
	return res, nil
}

// GetServer returns one server. A missing server gives an error for which
// IsNotFound is true.
func (c *Client) GetServer(ctx context.Context, id string) (*Server, error) {
	var out Server
	if err := c.do(ctx, vps, http.MethodGet, "/servers/"+esc(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateServer creates a server (201). The server starts in BUILD; use
// WaitServer for ACTIVE. in.Password and in.BootScript are plain text and are
// base64-encoded here.
//
// Live (2026-12-19, Basic.small, example-debian): the 201 body is the server
// in BUILD with image null, private_ips [] and root_disk_id "" (see
// testdata/server_create.json); BUILD -> ACTIVE took ~110-120s with no other
// intermediate status, and private_ips/root_disk_id are filled at ACTIVE.
// approvedAt is set at once (no approval step for servers).
func (c *Client) CreateServer(ctx context.Context, in ServerCreateInput) (*Server, error) {
	w := serverCreateWire{
		Name:        in.Name,
		Description: in.Description,
		FlavorID:    in.FlavorID,
		ImageID:     in.ImageID,
		NICs:        in.NICs,
		Volumes:     in.Volumes,
		KeypairID:   in.KeypairID,
	}
	if in.Password != "" {
		w.Password = base64.StdEncoding.EncodeToString([]byte(in.Password))
	}
	if in.BootScript != "" {
		w.BootScript = base64.StdEncoding.EncodeToString([]byte(in.BootScript))
	}
	var out Server
	if err := c.do(ctx, vps, http.MethodPost, "/servers", w, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateServer changes a server's name and/or description (PUT, 200).
func (c *Client) UpdateServer(ctx context.Context, id string, in NameDescriptionUpdate) (*Server, error) {
	var out Server
	if err := c.do(ctx, vps, http.MethodPut, "/servers/"+esc(id), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteServer deletes a server (202, body "{}"). Its ports are deleted with
// it. Use WaitServer(ctx, id, nil, true) to wait until it is gone.
//
// Live (2026-12-19): status DELETING for ~40-46s, then GET gives 404. Attached
// data volumes are NOT deleted: they are detached during DELETING (in-use ->
// available after ~10s, attachments emptied) and survive. The root disk goes
// with the server.
func (c *Client) DeleteServer(ctx context.Context, id string) error {
	return c.do(ctx, vps, http.MethodDelete, "/servers/"+esc(id), nil, nil)
}

// ServerAction runs stop/start/reboot/resize/extend_root/... (202).
func (c *Client) ServerAction(ctx context.Context, id string, in ServerActionInput) error {
	return c.do(ctx, vps, http.MethodPost, "/servers/"+esc(id)+"/action", in, nil)
}

// ListServerNICs lists a server's vNICs (id, mac, addresses, sg_ids,
// floating_ip).
func (c *Client) ListServerNICs(ctx context.Context, serverID string) ([]ServerNIC, error) {
	var out struct {
		NICs []ServerNIC `json:"nics"`
	}
	if err := c.do(ctx, vps, http.MethodGet, "/servers/"+esc(serverID)+"/nics", nil, &out); err != nil {
		return nil, err
	}
	return out.NICs, nil
}

// UpdateServerNICSecurityGroups replaces the security groups on a vNIC (PUT, 200).
func (c *Client) UpdateServerNICSecurityGroups(ctx context.Context, serverID, nicID string, sgIDs []string) error {
	if sgIDs == nil {
		sgIDs = []string{}
	}
	body := struct {
		SGIDs []string `json:"sg_ids"`
	}{sgIDs}
	return c.do(ctx, vps, http.MethodPut, "/servers/"+esc(serverID)+"/nics/"+esc(nicID), body, nil)
}

// ListServerVolumes lists a server's disks, including the system disk. This
// is the authoritative attachment list (device names included).
func (c *Client) ListServerVolumes(ctx context.Context, serverID string) ([]ServerDisk, error) {
	var out struct {
		Disks []ServerDisk `json:"disks"`
	}
	if err := c.do(ctx, vps, http.MethodGet, "/servers/"+esc(serverID)+"/volumes", nil, &out); err != nil {
		return nil, err
	}
	return out.Disks, nil
}

// AttachVolume attaches a volume to a server (202, body "{}"). Wait with
// WaitVolume(ctx, volumeID, []string{"in-use"}).
//
// Live (2026-12-19): the volume goes reserved (~10s) -> attaching -> in-use,
// ~24s in all. GET /servers/{id}/volumes lists it (with its device, e.g.
// /dev/vdb) immediately, while still "reserved", so WaitVolumeAttached alone
// does not mean the attach finished.
func (c *Client) AttachVolume(ctx context.Context, serverID, volumeID string) error {
	return c.do(ctx, vps, http.MethodPost, "/servers/"+esc(serverID)+"/volumes/"+esc(volumeID), nil, nil)
}

// DetachVolume detaches a volume from a server (202, body "{}"). Wait with
// WaitVolume(ctx, volumeID, []string{"available"}).
//
// Live (2026-12-19): the volume is "detaching" for ~11s; its attachments and
// the server's disk list drop it after ~6s, before it is "available".
// Detaching a volume that is not attached gives 404 errorCode 11020004
// ("Resource Not Found[volume not found, id=...]"), so IsNotFound is true.
func (c *Client) DetachVolume(ctx context.Context, serverID, volumeID string) error {
	return c.do(ctx, vps, http.MethodDelete, "/servers/"+esc(serverID)+"/volumes/"+esc(volumeID), nil, nil)
}

// ---------------------------------------------------------------- volumes

// ListVolumes lists volumes with detail=true, so Attachments is filled.
// If name is non-empty, the list is filtered by exact name.
func (c *Client) ListVolumes(ctx context.Context, name string) ([]Volume, error) {
	q := url.Values{"detail": {"true"}}
	if name != "" {
		q.Set("name", name)
	}
	var out struct {
		Volumes []Volume `json:"volumes"`
	}
	if err := c.do(ctx, vps, http.MethodGet, withQuery("/volumes", q), nil, &out); err != nil {
		return nil, err
	}
	if name == "" {
		return out.Volumes, nil
	}
	res := out.Volumes[:0]
	for _, v := range out.Volumes {
		if v.Name == name {
			res = append(res, v)
		}
	}
	return res, nil
}

// GetVolume returns one volume.
func (c *Client) GetVolume(ctx context.Context, id string) (*Volume, error) {
	var out Volume
	if err := c.do(ctx, vps, http.MethodGet, "/volumes/"+esc(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateVolume creates a volume (201, status "creating"; createdAt is the
// zero time in this response, see testdata/volume_create.json). Wait with
// WaitVolume(ctx, id, []string{"available"}); live this took ~7-13s for 1 GB.
func (c *Client) CreateVolume(ctx context.Context, in VolumeCreateInput) (*Volume, error) {
	var out Volume
	if err := c.do(ctx, vps, http.MethodPost, "/volumes", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateVolume changes a volume's name and/or description (PUT, 200, full
// volume in the response). A pointer to "" clears the description (live).
func (c *Client) UpdateVolume(ctx context.Context, id string, in NameDescriptionUpdate) (*Volume, error) {
	var out Volume
	if err := c.do(ctx, vps, http.MethodPut, "/volumes/"+esc(id), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteVolume deletes a volume (204). Wait with WaitVolumeDeleted.
//
// Live (2026-12-19): the status becomes "DELETING" (upper case) and GET
// answers 404 after ~12s. Deleting an attached volume gives 400 errorCode
// 16660002 ("(cinder)Invalid volume: Volume status must be available or
// error ...") and leaves the volume untouched.
func (c *Client) DeleteVolume(ctx context.Context, id string) error {
	return c.do(ctx, vps, http.MethodDelete, "/volumes/"+esc(id), nil, nil)
}

// VolumeAction runs attach/detach/extend/revert on a volume (202).
func (c *Client) VolumeAction(ctx context.Context, id string, in VolumeActionInput) error {
	return c.do(ctx, vps, http.MethodPost, "/volumes/"+esc(id)+"/action", in, nil)
}

// ExtendVolume grows a volume to newSize GB (202, body "{}").
//
// Live (2026-12-19): works while the volume is attached (in-use): the status
// goes extending -> in-use (or available -> extending -> available), ~6-13s,
// and size changes only at the end. A new_size that is not larger gives 400
// errorCode 11020001 ("Invalid Input[new size must greater than original
// size, new=1, original=2]").
func (c *Client) ExtendVolume(ctx context.Context, id string, newSize int64) error {
	return c.VolumeAction(ctx, id, VolumeActionInput{Action: "extend", NewSize: newSize})
}

// -------------------------------------------------------- security groups

// ListSecurityGroups lists security groups with detail=true (rules included).
// If name is non-empty, the list is filtered by exact name.
func (c *Client) ListSecurityGroups(ctx context.Context, name string) ([]SecurityGroup, error) {
	q := url.Values{"detail": {"true"}}
	if name != "" {
		q.Set("name", name)
	}
	var out struct {
		SecurityGroups []SecurityGroup `json:"security_groups"`
	}
	if err := c.do(ctx, vps, http.MethodGet, withQuery("/security_groups", q), nil, &out); err != nil {
		return nil, err
	}
	if name == "" {
		return out.SecurityGroups, nil
	}
	res := out.SecurityGroups[:0]
	for _, s := range out.SecurityGroups {
		if s.Name == name {
			res = append(res, s)
		}
	}
	return res, nil
}

// GetSecurityGroup returns one security group with its rules.
func (c *Client) GetSecurityGroup(ctx context.Context, id string) (*SecurityGroup, error) {
	var out SecurityGroup
	if err := c.do(ctx, vps, http.MethodGet, "/security_groups/"+esc(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateSecurityGroup creates a security group (201).
//
// Live (2026-12-19): a new group comes with exactly two egress rules, udp
// 67-68 to 0.0.0.0/0 (DHCP) and tcp 80 to 169.254.169.254/32 (metadata), and
// NO general egress rule (see testdata/security_group_create.json). The call
// took between 2s and 40s.
func (c *Client) CreateSecurityGroup(ctx context.Context, in SecurityGroupCreateInput) (*SecurityGroup, error) {
	var out SecurityGroup
	if err := c.do(ctx, vps, http.MethodPost, "/security_groups", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateSecurityGroup changes name and/or description (PUT, 200, returns the
// group with its rules). A pointer to "" clears the description (live).
func (c *Client) UpdateSecurityGroup(ctx context.Context, id string, in NameDescriptionUpdate) (*SecurityGroup, error) {
	var out SecurityGroup
	if err := c.do(ctx, vps, http.MethodPut, "/security_groups/"+esc(id), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteSecurityGroup deletes a security group (204).
func (c *Client) DeleteSecurityGroup(ctx context.Context, id string) error {
	return c.do(ctx, vps, http.MethodDelete, "/security_groups/"+esc(id), nil, nil)
}

// CreateSecurityGroupRule adds a rule and returns the new rule.
//
// Live (2026-12-19): protocol may be sent in any case and is stored
// lowercase; omitted ports are stored as 0 (0/0 = all ports, also for icmp);
// port_max < port_min gives 400 errorCode 13000001; an identical rule gives
// 409 errorCode 16660004 "... already exists. Rule id is <id>.".
//
// The API answers with the whole security group, not the rule, so this reads
// the group first and returns the one rule in the response that was not there
// before and matches in. If it cannot identify exactly one such rule it
// re-reads the group once; if still ambiguous it returns an error (the rule
// may nevertheless have been created).
func (c *Client) CreateSecurityGroupRule(ctx context.Context, sgID string, in SecurityGroupRuleInput) (*SecurityGroupRule, error) {
	before, err := c.GetSecurityGroup(ctx, sgID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(before.Rules))
	for _, r := range before.Rules {
		seen[r.ID] = true
	}
	var after SecurityGroup
	if err := c.do(ctx, vps, http.MethodPost, "/security_groups/"+esc(sgID)+"/rules", in, &after); err != nil {
		return nil, err
	}
	if r := newMatchingRule(after.Rules, seen, in); r != nil {
		return r, nil
	}
	again, err := c.GetSecurityGroup(ctx, sgID)
	if err != nil {
		return nil, fmt.Errorf("rule created but re-reading security group %s failed: %w", sgID, err)
	}
	if r := newMatchingRule(again.Rules, seen, in); r != nil {
		return r, nil
	}
	return nil, fmt.Errorf("rule created in security group %s but could not identify its ID (%s %s %d-%d %s)",
		sgID, in.Direction, in.Protocol, in.PortMin, in.PortMax, in.RemoteCIDR)
}

func newMatchingRule(rules []SecurityGroupRule, seen map[string]bool, in SecurityGroupRuleInput) *SecurityGroupRule {
	var found *SecurityGroupRule
	for i := range rules {
		r := rules[i]
		if seen[r.ID] || !RuleMatches(r, in) {
			continue
		}
		if found != nil {
			return nil // ambiguous
		}
		found = &rules[i]
	}
	return found
}

// RuleMatches compares a live rule with an input, case-insensitively on
// direction and protocol. Port fields are compared as given.
func RuleMatches(r SecurityGroupRule, in SecurityGroupRuleInput) bool {
	return strings.EqualFold(r.Direction, in.Direction) &&
		strings.EqualFold(r.Protocol, in.Protocol) &&
		r.PortMin == in.PortMin && r.PortMax == in.PortMax &&
		r.RemoteCIDR == in.RemoteCIDR
}

// FindSecurityGroupRule returns the rule with ruleID in the group, or an error
// for which IsNotFound is true if the group or the rule does not exist.
func (c *Client) FindSecurityGroupRule(ctx context.Context, sgID, ruleID string) (*SecurityGroup, *SecurityGroupRule, error) {
	sg, err := c.GetSecurityGroup(ctx, sgID)
	if err != nil {
		return nil, nil, err
	}
	for i := range sg.Rules {
		if sg.Rules[i].ID == ruleID {
			return sg, &sg.Rules[i], nil
		}
	}
	return sg, nil, &APIError{StatusCode: http.StatusNotFound, Method: http.MethodGet,
		Path: "/security_groups/" + sgID + "/rules/" + ruleID, Message: "rule not found in security group"}
}

// DeleteSecurityGroupRule removes a rule (200, returns the group). A missing
// rule gives 404 errorCode 11020004 (live), so IsNotFound is true.
func (c *Client) DeleteSecurityGroupRule(ctx context.Context, sgID, ruleID string) error {
	return c.do(ctx, vps, http.MethodDelete, "/security_groups/"+esc(sgID)+"/rules/"+esc(ruleID), nil, nil)
}

// ------------------------------------------------------------ floating IPs

// ListFloatingIPs lists floating IPs. (The documented path "/floatingips/"
// answers 301; this uses "/floatingips".)
func (c *Client) ListFloatingIPs(ctx context.Context) ([]FloatingIP, error) {
	var out struct {
		FloatingIPs []FloatingIP `json:"floating_ips"`
	}
	if err := c.do(ctx, vps, http.MethodGet, "/floatingips", nil, &out); err != nil {
		return nil, err
	}
	return out.FloatingIPs, nil
}

// GetFloatingIP returns one floating IP.
func (c *Client) GetFloatingIP(ctx context.Context, id string) (*FloatingIP, error) {
	var out FloatingIP
	if err := c.do(ctx, vps, http.MethodGet, "/floatingips/"+esc(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateFloatingIP allocates a floating IP (201). For tenant members the IP
// may need tenant-admin approval and start in a pending status.
//
// Live (2026-12-19): the 201 body already has an address,
// approvedAt set, status "DOWN" (unassociated) and reserved true (see
// testdata/floatingip_create.json); it is usable at once. It turns ACTIVE when
// associated (~4s) and back to DOWN when disassociated. The call took 1-20s.
func (c *Client) CreateFloatingIP(ctx context.Context, in FloatingIPCreateInput) (*FloatingIP, error) {
	var out FloatingIP
	if err := c.do(ctx, vps, http.MethodPost, "/floatingips", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateFloatingIP changes name/description/reserved (PUT, 200).
// reserved=false on an unassociated IP gives 409 errorCode 11020002
// ("unable to unreserve an unused floatingIP") (live).
func (c *Client) UpdateFloatingIP(ctx context.Context, id string, in FloatingIPUpdateInput) (*FloatingIP, error) {
	var out FloatingIP
	if err := c.do(ctx, vps, http.MethodPut, "/floatingips/"+esc(id), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteFloatingIP releases a floating IP (204).
func (c *Client) DeleteFloatingIP(ctx context.Context, id string) error {
	return c.do(ctx, vps, http.MethodDelete, "/floatingips/"+esc(id), nil, nil)
}

// AssociateFloatingIP attaches an existing floating IP to a server vNIC
// (POST /servers/{svr}/nics/{nic}/floatingip, 200). fipID must be non-empty:
// an empty fip_id would make the API allocate a NEW floating IP.
func (c *Client) AssociateFloatingIP(ctx context.Context, serverID, nicID, fipID string) (*FloatingIP, error) {
	if fipID == "" {
		return nil, fmt.Errorf("AssociateFloatingIP: fipID is required")
	}
	body := struct {
		FIPID string `json:"fip_id"`
	}{fipID}
	var out FloatingIP
	if err := c.do(ctx, vps, http.MethodPost, "/servers/"+esc(serverID)+"/nics/"+esc(nicID)+"/floatingip", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DisassociateFloatingIP detaches a floating IP from its device (202, body
// "{}"; also 202 when it is not associated) (live).
func (c *Client) DisassociateFloatingIP(ctx context.Context, fipID string) error {
	return c.do(ctx, vps, http.MethodPost, "/floatingips/"+esc(fipID)+"/disassociate", nil, nil)
}

// ------------------------------------------- flavors, networks, keypairs

// ListFlavors lists flavors; name (optional) is an exact-match filter.
func (c *Client) ListFlavors(ctx context.Context, name string) ([]Flavor, error) {
	q := url.Values{}
	if name != "" {
		q.Set("name", name)
	}
	var out struct {
		Flavors []Flavor `json:"flavors"`
	}
	if err := c.do(ctx, vps, http.MethodGet, withQuery("/flavors", q), nil, &out); err != nil {
		return nil, err
	}
	if name == "" {
		return out.Flavors, nil
	}
	res := out.Flavors[:0]
	for _, f := range out.Flavors {
		if f.Name == name {
			res = append(res, f)
		}
	}
	return res, nil
}

// GetFlavor returns one flavor.
func (c *Client) GetFlavor(ctx context.Context, id string) (*Flavor, error) {
	var out Flavor
	if err := c.do(ctx, vps, http.MethodGet, "/flavors/"+esc(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListNetworks lists networks; name (optional) is an exact-match filter.
func (c *Client) ListNetworks(ctx context.Context, name string) ([]Network, error) {
	q := url.Values{}
	if name != "" {
		q.Set("name", name)
	}
	var out struct {
		Networks []Network `json:"networks"`
	}
	if err := c.do(ctx, vps, http.MethodGet, withQuery("/networks", q), nil, &out); err != nil {
		return nil, err
	}
	if name == "" {
		return out.Networks, nil
	}
	res := out.Networks[:0]
	for _, n := range out.Networks {
		if n.Name == name {
			res = append(res, n)
		}
	}
	return res, nil
}

// GetNetwork returns one network.
func (c *Client) GetNetwork(ctx context.Context, id string) (*Network, error) {
	var out Network
	if err := c.do(ctx, vps, http.MethodGet, "/networks/"+esc(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListKeypairs lists keypairs; name (optional) is an exact-match filter.
func (c *Client) ListKeypairs(ctx context.Context, name string) ([]Keypair, error) {
	q := url.Values{}
	if name != "" {
		q.Set("name", name)
	}
	var out struct {
		Keypairs []Keypair `json:"keypairs"`
	}
	if err := c.do(ctx, vps, http.MethodGet, withQuery("/keypairs", q), nil, &out); err != nil {
		return nil, err
	}
	if name == "" {
		return out.Keypairs, nil
	}
	res := out.Keypairs[:0]
	for _, k := range out.Keypairs {
		if k.Name == name {
			res = append(res, k)
		}
	}
	return res, nil
}

// GetKeypair returns one keypair.
func (c *Client) GetKeypair(ctx context.Context, id string) (*Keypair, error) {
	var out Keypair
	if err := c.do(ctx, vps, http.MethodGet, "/keypairs/"+esc(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ------------------------------------------------------------------- VRM

// ListRepositories lists this project's own image repositories (VRM,
// limit=-1). Global repositories (Ubuntu, Rocky, Windows) are NOT included;
// use ListTags to see every usable image.
func (c *Client) ListRepositories(ctx context.Context) ([]Repository, error) {
	var out struct {
		Repositories []Repository `json:"repositories"`
		Total        int64        `json:"total"`
	}
	if err := c.do(ctx, vrm, http.MethodGet, "/repositories?limit=-1", nil, &out); err != nil {
		return nil, err
	}
	return out.Repositories, nil
}

// GetRepository returns one repository (VRM).
func (c *Client) GetRepository(ctx context.Context, id string) (*Repository, error) {
	var out Repository
	if err := c.do(ctx, vrm, http.MethodGet, "/repository/"+esc(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListRepositoryTags lists the tags of one repository (VRM).
func (c *Client) ListRepositoryTags(ctx context.Context, repositoryID string) ([]Tag, error) {
	var out struct {
		Tags []Tag `json:"tags"`
	}
	if err := c.do(ctx, vrm, http.MethodGet, "/repository/"+esc(repositoryID)+"/tags?limit=-1", nil, &out); err != nil {
		return nil, err
	}
	return out.Tags, nil
}

// ListTags lists every image tag usable by the project: its own and the
// global ones (VRM GET /tags, limit=-1).
func (c *Client) ListTags(ctx context.Context) ([]Tag, error) {
	var out struct {
		Tags  []Tag `json:"tags"`
		Total int64 `json:"total"`
	}
	if err := c.do(ctx, vrm, http.MethodGet, "/tags?limit=-1", nil, &out); err != nil {
		return nil, err
	}
	return out.Tags, nil
}

// GetTag returns one tag (VRM). Note: an unknown tag ID gives HTTP 403
// (errorCode 12000009), not 404.
func (c *Client) GetTag(ctx context.Context, id string) (*Tag, error) {
	var out Tag
	if err := c.do(ctx, vrm, http.MethodGet, "/tag/"+esc(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FindImage returns the tag whose repository name and tag name match exactly.
// Its ID is the value to pass as a server's image_id. It errors when there is
// no match or more than one.
func (c *Client) FindImage(ctx context.Context, repository, tag string) (*Tag, error) {
	tags, err := c.ListTags(ctx)
	if err != nil {
		return nil, err
	}
	var found []Tag
	for _, t := range tags {
		if t.Repository.Name == repository && t.Name == tag {
			found = append(found, t)
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("no image %q:%q found (%d tags visible to the project)", repository, tag, len(tags))
	case 1:
		return &found[0], nil
	default:
		ids := make([]string, len(found))
		for i, t := range found {
			ids[i] = t.ID
		}
		return nil, fmt.Errorf("image %q:%q is ambiguous: %d tags match (%s)", repository, tag, len(found), strings.Join(ids, ", "))
	}
}
