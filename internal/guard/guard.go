// Package guard enforces the provider's optional ownership rule: when
// managed_name_prefixes is set, the provider may only create, change, delete
// or import objects whose name starts with one of those prefixes. Reads are
// always allowed. When the setting is unset the guard is disabled and every
// check passes.
//
// The guard is meant for IIC projects shared with other teams or with
// production: it is the last line of defence against a typo'd ID or an import
// pointing at someone else's VM. Every resource must call it:
//
//	Create:      g.CheckCreate("server", plannedName)
//	Update:      g.CheckModify("server", id, liveName)   // name read from the API, not from state
//	Delete:      g.CheckModify("server", id, liveName)
//	ImportState: g.CheckImport("server", id, liveName)
//
// Objects without a name of their own (rules, attachments, associations) are
// checked through the named object they modify (the security group, the
// server, the floating IP).
package guard

import (
	"errors"
	"fmt"
	"strings"
)

// ErrNotOwned is wrapped by every refusal, so callers can errors.Is it.
var ErrNotOwned = errors.New("object is not managed by this provider")

// Guard holds the allowed name prefixes. A disabled Guard (see Disabled)
// owns every name.
type Guard struct {
	enabled  bool
	prefixes []string
}

// Disabled returns a Guard that allows everything. The provider uses it when
// managed_name_prefixes is not set.
func Disabled() *Guard { return &Guard{} }

// New returns an enabled Guard that owns only names starting with one of
// prefixes. The list must not be empty (an empty list would make every
// resource unusable; leave the setting unset to disable the guard instead),
// and an empty or whitespace-only prefix is rejected because it would match
// every name.
func New(prefixes []string) (*Guard, error) {
	if len(prefixes) == 0 {
		return nil, errors.New("managed_name_prefixes must not be an empty list: it would make every object read-only. " +
			"Remove the setting to disable the ownership guard, or list at least one prefix")
	}
	for _, p := range prefixes {
		if strings.TrimSpace(p) == "" {
			return nil, errors.New("managed_name_prefixes must not contain an empty prefix (it would match every object in the project)")
		}
	}
	return &Guard{enabled: true, prefixes: append([]string(nil), prefixes...)}, nil
}

// Enabled reports whether the guard restricts anything.
func (g *Guard) Enabled() bool { return g.enabled }

// Prefixes returns a copy of the configured prefixes (nil when disabled).
func (g *Guard) Prefixes() []string { return append([]string(nil), g.prefixes...) }

// Owns reports whether name starts with a managed prefix. A disabled guard
// owns every name.
func (g *Guard) Owns(name string) bool {
	if !g.enabled {
		return true
	}
	for _, p := range g.prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// CheckCreate refuses to create an object whose planned name is not managed.
func (g *Guard) CheckCreate(kind, name string) error {
	if g.Owns(name) {
		return nil
	}
	return fmt.Errorf("%w: refusing to create %s %q: its name must start with one of %s (provider setting managed_name_prefixes)",
		ErrNotOwned, kind, name, g.list())
}

// CheckModify refuses to update or delete an object whose LIVE name (as read
// from the API just now) is not managed.
func (g *Guard) CheckModify(kind, id, liveName string) error {
	if g.Owns(liveName) {
		return nil
	}
	return fmt.Errorf("%w: refusing to modify or delete %s %s named %q: only objects whose name starts with one of %s may be changed. "+
		"It probably belongs to another team; remove it from state with `tofu state rm` instead",
		ErrNotOwned, kind, id, liveName, g.list())
}

// CheckImport refuses to import an object whose live name is not managed.
func (g *Guard) CheckImport(kind, id, liveName string) error {
	if g.Owns(liveName) {
		return nil
	}
	return fmt.Errorf("%w: refusing to import %s %s named %q: only objects whose name starts with one of %s may be managed",
		ErrNotOwned, kind, id, liveName, g.list())
}

// CheckRename refuses an update that would rename a managed object to an
// unmanaged name (which would make it unmanageable afterwards).
func (g *Guard) CheckRename(kind, id, newName string) error {
	if g.Owns(newName) {
		return nil
	}
	return fmt.Errorf("%w: refusing to rename %s %s to %q: the new name must start with one of %s",
		ErrNotOwned, kind, id, newName, g.list())
}

func (g *Guard) list() string {
	q := make([]string, len(g.prefixes))
	for i, p := range g.prefixes {
		q[i] = fmt.Sprintf("%q", p)
	}
	return "[" + strings.Join(q, ", ") + "]"
}
