package aws

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/service/ec2"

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

// slowCreateEC2 launches one instance and then never gets past the status wait.
type slowCreateEC2 struct{ fakeEC2 }

func (*slowCreateEC2) RunInstances(*ec2.RunInstancesInput) (*ec2.Reservation, error) {
	return &ec2.Reservation{Instances: []*ec2.Instance{{InstanceId: aws.String("i-0new")}}}, nil
}

func (*slowCreateEC2) DescribeInstanceStatus(*ec2.DescribeInstanceStatusInput) (*ec2.DescribeInstanceStatusOutput, error) {
	return nil, errors.New("status unavailable")
}

func TestCreateRecordsIDBeforeStatusWait(t *testing.T) {
	path := filepath.Join(t.TempDir(), "extra-instances.txt")
	infra := &driver.Cluster{Aws: driver.AwsConfig{TrackedInstancesFile: path}}
	infra.Aws.EC2.VolumeSize = "20"
	c := Client{infra: infra, ec2: &slowCreateEC2{}}

	// The first status poll is 15s away; a kill during that wait must still leave the ID for destroy.sh.
	go func() { _, _, _, _ = c.CreateInstances("node") }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if raw, _ := os.ReadFile(path); string(raw) == "i-0new\n" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	raw, _ := os.ReadFile(path)
	t.Fatalf("instance not recorded during the status wait; file = %q", raw)
}
