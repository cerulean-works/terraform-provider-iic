package client

import (
	"encoding/base64"
	"encoding/json"
)

// Field names follow the JSON the live API returned on 2026-12-19 (see the
// anonymised samples in testdata/). Unknown fields are ignored on decode.
// Timestamps are kept as the API's RFC 3339 strings.

// Ref is the {"id","name"} pair the API embeds for related objects.
type Ref struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// ---- servers ----

// Server is pb.ServerInfo (GET /servers/{id}, items of GET /servers).
type Server struct {
	ID           string `json:"id"`
	UUID         string `json:"uuid"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Status       string `json:"status"` // BUILD, ACTIVE, SHUTOFF, ERROR, ...
	StatusReason string `json:"status_reason"`
	CreatedAt    string `json:"createdAt"`
	UpdatedAt    string `json:"updatedAt"`
	ApprovedAt   string `json:"approvedAt"`
	ProjectID    string `json:"project_id"`
	UserID       string `json:"user_id"`
	Namespace    string `json:"namespace"`
	AZ           string `json:"az"`

	// ImageID is the VRM tag ID the server was created from.
	ImageID string       `json:"image_id"`
	Image   *ServerImage `json:"image"`

	FlavorID     string  `json:"flavor_id"`
	Flavor       Ref     `json:"flavor"`
	FlavorDetail *Flavor `json:"flavor_detail"`

	KeypairID string `json:"keypair_id"`
	Keypair   *Ref   `json:"keypair"`

	PrivateIPs []string `json:"private_ips"`
	PublicIPs  []string `json:"public_ips"`

	// BootScript is base64, exactly as the API returns it.
	BootScript string `json:"boot_script"`

	RootDiskID       string            `json:"root_disk_id"`
	RootDiskSize     int64             `json:"root_disk_size"` // GB
	SystemVolumeType string            `json:"system_volume_type"`
	Metadatas        map[string]string `json:"metadatas"`
}

// DecodedBootScript returns the boot script as plain text.
func (s *Server) DecodedBootScript() (string, error) {
	b, err := base64.StdEncoding.DecodeString(s.BootScript)
	return string(b), err
}

// ServerImage is the image summary embedded in a server.
type ServerImage struct {
	TagID          string `json:"tag_id"`
	TagName        string `json:"tag_name"`
	RepositoryID   string `json:"repository_id"`
	RepositoryName string `json:"repository_name"`
}

// ServerCreateInput is the body of POST /servers.
//
// Password and BootScript are PLAIN TEXT here; CreateServer base64-encodes
// them, as the API requires. Never log this struct.
type ServerCreateInput struct {
	Name        string
	Description string
	FlavorID    string
	ImageID     string // VRM tag ID
	NICs        []ServerNICInput
	Volumes     []ServerVolumeInput
	KeypairID   string
	Password    string
	BootScript  string
}

// ServerNICInput is one entry of "nics" on server create.
type ServerNICInput struct {
	NetworkID string   `json:"network_id"`
	SGIDs     []string `json:"sg_ids"`
	// FixedIP is undocumented on server create but works (used by
	// infra/bootstrap/iic.py). Documented on POST /servers/{id}/nics.
	FixedIP string `json:"fixed_ip,omitempty"`
}

// ServerVolumeInput attaches an existing volume (VolumeID) or creates a new
// one (Name, Type, Size) at server create.
type ServerVolumeInput struct {
	VolumeID string `json:"volume_id,omitempty"`
	Name     string `json:"name,omitempty"`
	Type     string `json:"type,omitempty"`
	Size     int64  `json:"size,omitempty"`
}

type serverCreateWire struct {
	Name        string              `json:"name"`
	Description string              `json:"description,omitempty"`
	FlavorID    string              `json:"flavor_id"`
	ImageID     string              `json:"image_id"`
	NICs        []ServerNICInput    `json:"nics"`
	Volumes     []ServerVolumeInput `json:"volumes,omitempty"`
	KeypairID   string              `json:"keypair_id,omitempty"`
	Password    string              `json:"password,omitempty"`
	BootScript  string              `json:"boot_script,omitempty"`
}

// NameDescriptionUpdate is the PUT body for servers, volumes and security
// groups. Nil fields are omitted; a non-nil pointer to "" clears the field.
type NameDescriptionUpdate struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
}

// ServerActionInput is the body of POST /servers/{id}/action.
type ServerActionInput struct {
	Action     string `json:"action"` // stop, start, reboot, resize, extend_root, ...
	RebootType string `json:"reboot_type,omitempty"`
	FlavorID   string `json:"flavor_id,omitempty"`
	RootSize   int64  `json:"root_size,omitempty"`
}

// ServerNIC is one item of GET /servers/{id}/nics ("nics").
type ServerNIC struct {
	ID                  string            `json:"id"` // port ID; use for nics/{nic}/floatingip
	NetworkID           string            `json:"network_id"`
	Network             Ref               `json:"network"`
	Addresses           []string          `json:"addresses"`
	MAC                 string            `json:"mac"`
	SGIDs               []string          `json:"sg_ids"`
	SecurityGroups      []Ref             `json:"security_groups"`
	FloatingIP          *FloatingIP       `json:"floating_ip"` // full object or null
	IsProviderNet       bool              `json:"is_provider_net"`
	AddrPairs           []json.RawMessage `json:"addr_pairs"`
	PortSecurityEnabled bool              `json:"port_security_enabled"`
}

// ServerDisk is one item of GET /servers/{id}/volumes ("disks"). This list is
// authoritative for attachments.
type ServerDisk struct {
	System   bool    `json:"system"` // true for the root disk
	VolumeID string  `json:"volume_id"`
	Device   string  `json:"device"` // e.g. /dev/vdb
	Volume   *Volume `json:"volume"` // null for the system disk
}

// ---- volumes ----

// Volume is VolumeInfo (GET /volumes/{id}).
type Volume struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Status       string `json:"status"` // creating, available, attaching, in-use, detaching, extending, error...
	StatusReason string `json:"status_reason"`
	Type         string `json:"type"` // e.g. SSD
	Size         int64  `json:"size"` // GB
	CreatedAt    string `json:"createdAt"`
	UpdatedAt    string `json:"updatedAt"`
	ProjectID    string `json:"project_id"`
	UserID       string `json:"user_id"`
	Namespace    string `json:"namespace"`
	// Attachments lists the servers ({id,name}) the volume is attached to.
	// Filled by GET /volumes/{id} and GET /volumes?detail=true; EMPTY in the
	// plain list. No device here: use ListServerVolumes for that.
	Attachments []Ref `json:"attachments"`
}

// VolumeCreateInput is the body of POST /volumes.
type VolumeCreateInput struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Type        string `json:"type"`
	Size        int64  `json:"size"`
	SnapshotID  string `json:"snapshot_id,omitempty"`
}

// VolumeActionInput is the body of POST /volumes/{id}/action.
type VolumeActionInput struct {
	Action   string `json:"action"` // attach, detach, extend, revert
	ServerID string `json:"server_id,omitempty"`
	NewSize  int64  `json:"new_size,omitempty"`
}

// ---- security groups ----

// SecurityGroup is pb.SgInfo. Rules are filled by GET /security_groups/{id}
// and GET /security_groups?detail=true; empty in the plain list.
type SecurityGroup struct {
	ID          string              `json:"id"`
	Name        string              `json:"name"`
	Description string              `json:"description"`
	CreatedAt   string              `json:"createdAt"`
	UpdatedAt   string              `json:"updatedAt"`
	ProjectID   string              `json:"project_id"`
	UserID      string              `json:"user_id"`
	Namespace   string              `json:"namespace"`
	Rules       []SecurityGroupRule `json:"rules"`
}

// SecurityGroupRule as returned inside SecurityGroup.Rules. Protocol comes
// back lowercase ("tcp", "udp", "icmp", "any").
type SecurityGroupRule struct {
	ID         string `json:"id"`
	Direction  string `json:"direction"` // ingress, egress
	Protocol   string `json:"protocol"`
	PortMin    int64  `json:"port_min"`
	PortMax    int64  `json:"port_max"`
	RemoteCIDR string `json:"remote_cidr"`
}

// SecurityGroupRuleInput is the body of POST /security_groups/{id}/rules and
// an item of SecurityGroupCreateInput.Rules.
type SecurityGroupRuleInput struct {
	Direction  string `json:"direction"`
	Protocol   string `json:"protocol"`
	PortMin    int64  `json:"port_min"`
	PortMax    int64  `json:"port_max"`
	RemoteCIDR string `json:"remote_cidr"`
}

// SecurityGroupCreateInput is the body of POST /security_groups.
type SecurityGroupCreateInput struct {
	Name        string                   `json:"name"`
	Description string                   `json:"description,omitempty"`
	Rules       []SecurityGroupRuleInput `json:"rules,omitempty"`
}

// ---- floating IPs ----

// FloatingIP is pb.FloatingIPInfo.
type FloatingIP struct {
	ID           string `json:"id"`
	UUID         string `json:"uuid"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Status       string `json:"status"` // DOWN (unassociated), ACTIVE (associated); a pending status when awaiting approval
	StatusReason string `json:"status_reason"`
	Address      string `json:"address"`
	// Reserved: the address stays allocated while unassociated. Live,
	// every IP allocated via POST /floatingips came back reserved; the
	// project's older production IPs (allocated another way) are not.
	Reserved bool `json:"reserved"`
	// DeviceType/DeviceID/DeviceName/PortID describe the association;
	// device_type "server", device_id = server ID, port_id = NIC ID.
	DeviceType string `json:"device_type"`
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name"`
	PortID     string `json:"port_id"`
	ExtnetID   string `json:"extnet_id"`
	State      bool   `json:"state"`
	CreatedAt  string `json:"createdAt"`
	UpdatedAt  string `json:"updatedAt"`
	ApprovedAt string `json:"approvedAt"`
	ProjectID  string `json:"project_id"`
	UserID     string `json:"user_id"`
	Namespace  string `json:"namespace"`
}

// FloatingIPCreateInput is the body of POST /floatingips.
type FloatingIPCreateInput struct {
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

// FloatingIPUpdateInput is the body of PUT /floatingips/{id}.
type FloatingIPUpdateInput struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
	Reserved    *bool   `json:"reserved,omitempty"`
}

// ---- flavors, networks, keypairs ----

// Flavor is pb.FlavorInfo.
type Flavor struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	VCPU        int64           `json:"vcpu"`
	Memory      int64           `json:"memory"` // MiB
	Disk        int64           `json:"disk"`   // GB
	GPU         json.RawMessage `json:"gpu"`
	Public      bool            `json:"public"`
	Global      bool            `json:"global"`
	Enabled     bool            `json:"enabled"`
	Tags        []string        `json:"tags"`
	AZ          string          `json:"az"`
	OpskName    string          `json:"opsk_name"`
}

// Network is pb.NetworkInfo.
type Network struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Status       string   `json:"status"`
	StatusReason string   `json:"status_reason"`
	CIDR         string   `json:"cidr"`
	Gateway      string   `json:"gateway"`
	Nameservers  []string `json:"nameservers"`
	RouterID     string   `json:"router_id"`
	SubnetID     string   `json:"subnet_id"`
	IsDefault    bool     `json:"is_default"`
	Bonding      bool     `json:"bonding"`
	Shared       bool     `json:"shared"`
	ProjectID    string   `json:"project_id"`
}

// Keypair is pb.KeypairInfo. The API also returns "private_key" (always ""
// on reads); it is deliberately not decoded.
type Keypair struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Fingerprint string `json:"fingerprint"`
	PublicKey   string `json:"public_key"`
	Type        string `json:"type"`
	Bits        int64  `json:"bits"`
	UserID      string `json:"user_id"`
}

// ---- VRM (images) ----

// Repository is an item of GET /repositories (VRM). The list only contains
// this project's own repositories, not the global ones (Ubuntu, Rocky, ...).
type Repository struct {
	ID              string          `json:"id"`
	Name            string          `json:"name"`
	Namespace       string          `json:"namespace"`
	OperatingSystem string          `json:"operatingSystem"`
	Description     string          `json:"description"`
	Global          bool            `json:"global"`
	Count           int64           `json:"count"`
	Tags            []RepositoryTag `json:"tags"`
	CreatedAt       string          `json:"createdAt"`
	UpdatedAt       string          `json:"updatedAt"`
}

// RepositoryTag is the tag summary embedded in a Repository.
type RepositoryTag struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Global bool   `json:"global"`
}

// Tag is a VRM image tag. Tag.ID is the value to use as a server image_id.
type Tag struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	Repository      TagRepository  `json:"repository"`
	ReferenceTarget string         `json:"referenceTarget"`
	Type            string         `json:"type"`      // common, increase
	Size            int64          `json:"size"`      // bytes
	Status          string         `json:"status"`    // active, available
	TagStatus       string         `json:"tagStatus"` // active
	Global          bool           `json:"global"`
	FirmwareType    string         `json:"firmwareType"`
	Extra           map[string]any `json:"extra"`
	CreatedAt       string         `json:"createdAt"`
	UpdatedAt       string         `json:"updatedAt"`
}

// TagRepository is the repository summary embedded in a Tag.
type TagRepository struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Namespace       string `json:"namespace"`
	OperatingSystem string `json:"operatingSystem"`
	Description     string `json:"description"`
	Global          bool   `json:"global"`
}
