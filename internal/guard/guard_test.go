package guard

import (
	"errors"
	"strings"
	"testing"
)

func TestGuard(t *testing.T) {
	g, err := New([]string{"example-", "test-"})
	if err != nil {
		t.Fatal(err)
	}
	if !g.Enabled() {
		t.Fatal("a guard with prefixes must be enabled")
	}
	for _, name := range []string{"example-web1", "example-", "test-", "test-2"} {
		if !g.Owns(name) || g.CheckCreate("server", name) != nil || g.CheckModify("server", "id", name) != nil || g.CheckImport("server", "id", name) != nil {
			t.Errorf("%q should be owned", name)
		}
	}
	for _, name := range []string{"prod-db", "legacy-vm", "example", "Example-web1", "", " example-x", "my-example-x", "test"} {
		if g.Owns(name) {
			t.Errorf("%q should not be owned", name)
		}
		for _, err := range []error{g.CheckCreate("server", name), g.CheckModify("server", "id", name), g.CheckImport("server", "id", name), g.CheckRename("server", "id", name)} {
			if !errors.Is(err, ErrNotOwned) {
				t.Errorf("%q: want ErrNotOwned, got %v", name, err)
			}
		}
	}
	err = g.CheckModify("security group", "abc", "prod-db")
	if !strings.Contains(err.Error(), `"prod-db"`) || !strings.Contains(err.Error(), `"example-"`) || !strings.Contains(err.Error(), "abc") {
		t.Errorf("message lacks context: %v", err)
	}
}

func TestGuardDisabled(t *testing.T) {
	g := Disabled()
	if g.Enabled() || g.Prefixes() != nil {
		t.Fatal("Disabled() must be disabled and have no prefixes")
	}
	for _, name := range []string{"prod-db", "legacy-vm", "", "example-x"} {
		if !g.Owns(name) {
			t.Errorf("disabled guard must own %q", name)
		}
		for _, err := range []error{g.CheckCreate("server", name), g.CheckModify("server", "id", name), g.CheckImport("server", "id", name), g.CheckRename("server", "id", name)} {
			if err != nil {
				t.Errorf("disabled guard refused %q: %v", name, err)
			}
		}
	}
}

func TestGuardConfig(t *testing.T) {
	if _, err := New([]string{"example-", ""}); err == nil {
		t.Error("empty prefix must be rejected")
	}
	if _, err := New([]string{"  "}); err == nil {
		t.Error("blank prefix must be rejected")
	}
	for _, empty := range [][]string{nil, {}} {
		if _, err := New(empty); err == nil || !strings.Contains(err.Error(), "must not be an empty list") {
			t.Errorf("empty list must be rejected, got %v", err)
		}
	}
	p := []string{"a-"}
	g, _ := New(p)
	p[0] = "b-"
	if !g.Owns("a-1") {
		t.Error("guard must copy its prefixes")
	}
}
