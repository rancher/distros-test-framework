package aws

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/request"
	"github.com/aws/aws-sdk-go/service/ec2"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
)

func (*fakeEC2) DescribeSecurityGroupsWithContext(
	_ aws.Context, in *ec2.DescribeSecurityGroupsInput, _ ...request.Option,
) (*ec2.DescribeSecurityGroupsOutput, error) {
	if aws.StringValue(in.GroupIds[0]) != "sg-0abc" {
		return &ec2.DescribeSecurityGroupsOutput{}, nil
	}

	return &ec2.DescribeSecurityGroupsOutput{
		SecurityGroups: []*ec2.SecurityGroup{{GroupName: aws.String("distros-qa")}},
	}, nil
}

// Rancher's node driver creates instances the suite never sees created; they are found by the run tag.
func TestTrackTaggedInstances(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "extra-instances.txt")
	fake := &fakeEC2{byFilter: map[string][]string{"tag:" + driver.RunTagKey: {"i-0tag1", "i-0tag2"}}}
	c := Client{infra: &driver.Cluster{Aws: driver.AwsConfig{TrackedInstancesFile: path}}, ec2: fake}

	ids, err := c.TrackTaggedInstances(context.Background(), "agk137-20261216-abcde")
	if err != nil || !slices.Equal(ids, []string{"i-0tag1", "i-0tag2"}) {
		t.Fatalf("TrackTaggedInstances = %v, %v", ids, err)
	}
	f := fake.gotFilters[0]
	if aws.StringValue(f[0].Values[0]) != "agk137-20261216-abcde" ||
		!slices.Equal(aws.StringValueSlice(f[1].Values), []string{"pending", "running", "stopping", "stopped"}) {
		t.Errorf("filters = %v", f)
	}
	// A second poll records nothing twice: destroy.sh reads the file line by line.
	if _, err = c.TrackTaggedInstances(context.Background(), "agk137-20261216-abcde"); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != "i-0tag1\ni-0tag2\n" {
		t.Errorf("recorded = %q", raw)
	}
	tracked := strings.Join(TrackedInstanceIDs(), " ")
	if !strings.Contains(tracked, "i-0tag1") || strings.Count(tracked, "i-0tag2") != 1 {
		t.Errorf("tracked = %s", tracked)
	}

	if err = c.MarkTaggedRun(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(dir, driver.TaggedInstancesMarker)); err != nil {
		t.Errorf("marker for destroy.sh: %v", err)
	}

	if _, err = c.TrackTaggedInstances(context.Background(), ""); err == nil {
		t.Error("an empty run ID must be refused")
	}
	fake.describeErr = errors.New("throttled")
	if _, err = c.TrackTaggedInstances(context.Background(), "r1"); err == nil {
		t.Error("describe error swallowed")
	}
}

func TestSecurityGroupName(t *testing.T) {
	c := Client{ec2: &fakeEC2{}}
	if name, err := c.SecurityGroupName(context.Background(), "sg-0abc"); err != nil || name != "distros-qa" {
		t.Fatalf("SecurityGroupName = %q, %v", name, err)
	}
	if _, err := c.SecurityGroupName(context.Background(), "sg-0nope"); err == nil {
		t.Error("missing group accepted")
	}
}
