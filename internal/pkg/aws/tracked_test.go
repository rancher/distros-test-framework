package aws

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
)

func TestRecordAndForgetInstances(t *testing.T) {
	path := filepath.Join(t.TempDir(), "extra-instances.txt")
	c := Client{infra: &driver.Cluster{Aws: driver.AwsConfig{TrackedInstancesFile: path}}}

	c.recordInstances("i-0aaa", "i-0bbb")
	c.recordInstances("i-0ccc")
	if raw, _ := os.ReadFile(path); string(raw) != "i-0aaa\ni-0bbb\ni-0ccc\n" {
		t.Fatalf("recorded = %q", raw)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("tracked-instances file mode: %v, %v", info, err)
	}

	if err := c.ForgetInstances("i-0aaa", "i-0ccc"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != "i-0bbb\n" {
		t.Fatalf("after forget = %q", raw)
	}
	if err := c.ForgetInstances("i-0bbb"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); len(raw) != 0 {
		t.Fatalf("after forgetting all = %q", raw)
	}

	none := Client{infra: &driver.Cluster{}}
	none.recordInstances("i-0ddd") // no run state (legacy provisioner): must be a no-op
	if err := none.ForgetInstances("i-0ddd"); err != nil {
		t.Fatal(err)
	}
}
