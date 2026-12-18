package provider

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

// testProviderFactories serves the provider in-process to the tofu binary
// that terraform-plugin-testing drives.
var testProviderFactories = map[string]func() (tfprotov6.ProviderServer, error){
	"iic": providerserver.NewProtocol6WithError(New("test")()),
}

// TestMain points terraform-plugin-testing at OpenTofu instead of letting it
// download Terraform, and makes the in-process provider answer to
// registry.opentofu.org/cerulean-works/iic.
func TestMain(m *testing.M) {
	if os.Getenv("TF_ACC_TERRAFORM_PATH") == "" {
		if p := findTofu(); p != "" {
			os.Setenv("TF_ACC_TERRAFORM_PATH", p)
		}
	}
	setDefault("TF_ACC_PROVIDER_HOST", "registry.opentofu.org")
	setDefault("TF_ACC_PROVIDER_NAMESPACE", "cerulean-works")
	// Never let a developer's real credentials reach a unit test.
	os.Unsetenv(EnvAPIKey)
	os.Unsetenv(EnvProjectID)
	os.Unsetenv(EnvEndpoint)
	os.Exit(m.Run())
}

func setDefault(k, v string) {
	if os.Getenv(k) == "" {
		os.Setenv(k, v)
	}
}

func findTofu() string {
	if p, err := exec.LookPath("tofu"); err == nil {
		return p
	}
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".local", "bin", "tofu")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// requireTofu skips tests that need the tofu binary when it is absent.
func requireTofu(t *testing.T) {
	t.Helper()
	if os.Getenv("TF_ACC_TERRAFORM_PATH") == "" {
		t.Skip("tofu not found: install OpenTofu or set TF_ACC_TERRAFORM_PATH")
	}
}
