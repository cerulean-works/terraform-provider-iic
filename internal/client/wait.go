package client

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-log/tflog"
)

// Server statuses after which a deleted server counts as gone even if GET
// still answers 200.
var serverGoneStatuses = []string{"DELETED", "SOFT_DELETED"}

// WaitFor calls check every c.PollInterval until it reports done, returns an
// error, or ctx ends. check is called once immediately. Use it for polls the
// typed helpers below do not cover. Set the deadline on ctx (resources take it
// from their configured timeouts).
func (c *Client) WaitFor(ctx context.Context, what string, check func(ctx context.Context) (done bool, err error)) error {
	for {
		done, err := check(ctx)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for %s: %w", what, ctx.Err())
		case <-time.After(c.PollInterval):
		}
	}
}

// WaitServer polls a server until its status is one of targets.
//
// With gone=true it instead (also) succeeds when the server no longer exists
// (IsNotFound, or status DELETED/SOFT_DELETED), returning (nil, nil); use it
// after DeleteServer with targets nil.
//
// Status ERROR fails immediately with status_reason, unless "ERROR" is in
// targets. The ctx deadline bounds the wait.
func (c *Client) WaitServer(ctx context.Context, id string, targets []string, gone bool) (*Server, error) {
	var result *Server
	last := ""
	err := c.WaitFor(ctx, fmt.Sprintf("server %s to reach %v (gone=%v)", id, targets, gone), func(ctx context.Context) (bool, error) {
		s, err := c.GetServer(ctx, id)
		if err != nil {
			if gone && IsNotFound(err) {
				return true, nil
			}
			return false, err
		}
		if s.Status != last {
			tflog.Debug(ctx, "iic: server status", map[string]any{"id": id, "status": s.Status, "reason": s.StatusReason})
			last = s.Status
		}
		if gone && slices.Contains(serverGoneStatuses, strings.ToUpper(s.Status)) {
			return true, nil
		}
		if slices.Contains(targets, s.Status) {
			result = s
			return true, nil
		}
		if strings.EqualFold(s.Status, "ERROR") {
			return false, fmt.Errorf("server %s (%s) entered ERROR: %s", s.Name, id, reasonOrUnknown(s.StatusReason))
		}
		return false, nil
	})
	return result, err
}

// WaitVolume polls a volume until its status is one of targets
// (e.g. "available", "in-use"). Any status starting with "error" (error,
// error_deleting, error_extending, ...) fails immediately unless listed in
// targets.
func (c *Client) WaitVolume(ctx context.Context, id string, targets []string) (*Volume, error) {
	var result *Volume
	last := ""
	err := c.WaitFor(ctx, fmt.Sprintf("volume %s to reach %v", id, targets), func(ctx context.Context) (bool, error) {
		v, err := c.GetVolume(ctx, id)
		if err != nil {
			return false, err
		}
		if v.Status != last {
			tflog.Debug(ctx, "iic: volume status", map[string]any{"id": id, "status": v.Status, "reason": v.StatusReason})
			last = v.Status
		}
		if slices.Contains(targets, v.Status) {
			result = v
			return true, nil
		}
		if strings.HasPrefix(strings.ToLower(v.Status), "error") {
			return false, fmt.Errorf("volume %s (%s) entered %s: %s", v.Name, id, v.Status, reasonOrUnknown(v.StatusReason))
		}
		return false, nil
	})
	return result, err
}

// WaitVolumeDeleted polls until GET /volumes/{id} reports not found (or the
// status is "deleted"). An error* status fails immediately.
func (c *Client) WaitVolumeDeleted(ctx context.Context, id string) error {
	return c.WaitFor(ctx, fmt.Sprintf("volume %s to be deleted", id), func(ctx context.Context) (bool, error) {
		v, err := c.GetVolume(ctx, id)
		if err != nil {
			if IsNotFound(err) {
				return true, nil
			}
			return false, err
		}
		if strings.EqualFold(v.Status, "deleted") {
			return true, nil
		}
		if strings.HasPrefix(strings.ToLower(v.Status), "error") {
			return false, fmt.Errorf("volume %s (%s) entered %s while deleting: %s", v.Name, id, v.Status, reasonOrUnknown(v.StatusReason))
		}
		return false, nil
	})
}

// WaitVolumeAttached polls GET /servers/{id}/volumes (the authoritative
// list) until volumeID is attached (attached=true) or no longer attached
// (attached=false). It returns the disk entry when attached.
func (c *Client) WaitVolumeAttached(ctx context.Context, serverID, volumeID string, attached bool) (*ServerDisk, error) {
	var result *ServerDisk
	err := c.WaitFor(ctx, fmt.Sprintf("volume %s attached=%v on server %s", volumeID, attached, serverID), func(ctx context.Context) (bool, error) {
		disks, err := c.ListServerVolumes(ctx, serverID)
		if err != nil {
			if !attached && IsNotFound(err) {
				return true, nil // server gone: nothing attached
			}
			return false, err
		}
		for i := range disks {
			if disks[i].VolumeID == volumeID {
				if attached {
					result = &disks[i]
					return true, nil
				}
				return false, nil
			}
		}
		return !attached, nil
	})
	return result, err
}

func reasonOrUnknown(s string) string {
	if s == "" {
		return "(no status_reason given)"
	}
	return s
}
