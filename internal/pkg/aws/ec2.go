package aws

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/awserr"
	"github.com/aws/aws-sdk-go/service/ec2"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/resources"
)

type response struct {
	nodeId     string
	externalIp string
	privateIp  string
}

// UseInstanceSSHKey selects the source node's EC2 key for subsequent creates.
// Call before stopping nodes or starting concurrent instance creation.
func (c *Client) UseInstanceSSHKey(ctx context.Context, ip string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	instance, err := c.instanceByIP(ctx, ip)
	if err != nil {
		return fmt.Errorf("resolve SSH key for node %s: %w", ip, err)
	}

	keyName := aws.StringValue(instance.KeyName)
	if strings.TrimSpace(keyName) == "" {
		return fmt.Errorf("instance %s has no EC2 SSH key", aws.StringValue(instance.InstanceId))
	}
	c.sshKeyName = keyName
	resources.LogLevel("info", "Using EC2 key %s from instance %s for additional nodes",
		keyName, aws.StringValue(instance.InstanceId))

	return nil
}

func (c Client) instanceByIP(ctx context.Context, ip string) (*ec2.Instance, error) {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return nil, fmt.Errorf("parse node IP: %w", err)
	}

	addr = addr.Unmap()
	filter := "ip-address"
	if addr.Is6() {
		filter = "network-interface.ipv6-address"
	} else if addr.IsPrivate() {
		filter = "private-ip-address"
	}
	if addr.IsPrivate() && c.infra.Aws.VPCID == "" {
		return nil, errors.New("VPC ID is required to resolve a private node IP")
	}

	input := &ec2.DescribeInstancesInput{Filters: []*ec2.Filter{
		{Name: aws.String(filter), Values: aws.StringSlice([]string{addr.String()})},
		{Name: aws.String("instance-state-name"), Values: aws.StringSlice([]string{"running"})},
	}}
	if c.infra.Aws.VPCID != "" {
		input.Filters = append(input.Filters, &ec2.Filter{
			Name: aws.String("vpc-id"), Values: aws.StringSlice([]string{c.infra.Aws.VPCID}),
		})
	}

	var instances []*ec2.Instance
	err = c.ec2.DescribeInstancesPagesWithContext(ctx, input, func(page *ec2.DescribeInstancesOutput, _ bool) bool {
		for _, reservation := range page.Reservations {
			instances = append(instances, reservation.Instances...)
		}

		return len(instances) < 2
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("describe EC2 instances: %w", ctx.Err())
		}

		return nil, fmt.Errorf("describe EC2 instances: %w", err)
	}

	if len(instances) != 1 {
		return nil, fmt.Errorf("expected one running instance for node %s, found %d", ip, len(instances))
	}

	return instances[0], nil
}

func (c Client) CreateInstances(names ...string) (externalIPs, privateIPs, ids []string, err error) {
	if len(names) == 0 {
		return nil, nil, nil, resources.ReturnLogError("must sent name for the instance")
	}
	errChan := make(chan error, len(names))
	resChan := make(chan response, len(names))
	var wg sync.WaitGroup

	for _, n := range names {
		wg.Add(1)
		go func(n string) {
			defer wg.Done()
			c.createOne(n, resChan, errChan)
		}(n)
	}
	go func() {
		wg.Wait()
		close(resChan)
		close(errChan)
	}()

	var externalIps, privateIps, nodeIds []string
	for i := range resChan {
		nodeIds = append(nodeIds, i.nodeId)
		if i.externalIp != "" {
			externalIps = append(externalIps, i.externalIp)
			privateIps = append(privateIps, i.privateIp)
		}
	}

	// Track before the rollback: if its termination call fails, the end-of-suite
	// cleanup can still retry these exact IDs (TerminateInstances is idempotent).
	trackInstances(nodeIds...)

	if rollbackErr := c.rollbackOnCreateErr(errChan, nodeIds); rollbackErr != nil {
		return nil, nil, nil, rollbackErr
	}

	return externalIps, privateIps, nodeIds, nil
}

// createOne launches instance n and sends its ID and IPs, or an error, to the CreateInstances channels.
func (c Client) createOne(n string, resChan chan<- response, errChan chan<- error) {
	res, err := c.create(n)
	if err != nil {
		errChan <- resources.ReturnLogError("error creating instance: %w\n", err)
		return
	}
	nodeID, err := extractID(res)
	if err != nil {
		errChan <- resources.ReturnLogError("error extracting instance id: %w\n", err)
		return
	}
	// Record before the status/IP waits, so a process killed during them can't leak the instance.
	c.recordInstances(nodeID)
	externalIp, privateIp, err := c.fetchIP(nodeID)
	if err != nil {
		// Preserve the ID so the successful RunInstances call can be rolled
		// back even when a later status/IP lookup fails.
		resChan <- response{nodeId: nodeID}
		errChan <- resources.ReturnLogError("error fetching ip: %w\n", err)
		return
	}
	resources.LogLevel("info", "Created instance-> {id: %s, name: %s, ip: %s}",
		nodeID, n, externalIp)

	resChan <- response{nodeId: nodeID, externalIp: externalIp, privateIp: privateIp}
}

// rollbackOnCreateErr drains create errors and, when any occurred, terminates
// every instance already launched so a partial create never leaks outside Tofu.
func (c Client) rollbackOnCreateErr(errChan <-chan error, nodeIds []string) error {
	var createErrs []error
	for e := range errChan {
		if e != nil {
			createErrs = append(createErrs, e)
		}
	}
	if len(createErrs) == 0 {
		return nil
	}

	createErr := resources.ReturnLogError("one or more instances failed to create: %w\n",
		errors.Join(createErrs...))
	if cleanupErr := c.DeleteInstances(nodeIds...); cleanupErr != nil {
		return errors.Join(createErr, cleanupErr)
	}

	return createErr
}

// Instances created via the AWS SDK live outside the Tofu state; track their
// exact IDs so end-of-suite cleanup can terminate them without name matching.
var (
	trackedMu          sync.Mutex
	trackedInstanceIDs []string
	// trackedFileMu serializes the parallel creates' appends with ForgetInstances' rewrite.
	trackedFileMu sync.Mutex
)

func trackInstances(ids ...string) {
	trackedMu.Lock()
	defer trackedMu.Unlock()
	trackedInstanceIDs = append(trackedInstanceIDs, ids...)
}

// recordInstances appends ids to the run's tracked-instances file, which destroy.sh reads when
// the test process dies before its own cleanup. A write failure only loses that safety net.
func (c Client) recordInstances(ids ...string) {
	path := c.infra.Aws.TrackedInstancesFile
	if path == "" || len(ids) == 0 {
		return
	}
	trackedFileMu.Lock()
	defer trackedFileMu.Unlock()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.WriteString(strings.Join(ids, "\n") + "\n")
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		resources.LogLevel("warn", "record instances %v in %s for destroy.sh: %v", ids, path, err)
	}
}

// TrackTaggedInstances finds the live instances tagged driver.RunTagKey=runID (created by Rancher's node
// driver) and tracks and records the ones not seen yet, so cleanup and destroy.sh terminate them too.
func (c Client) TrackTaggedInstances(ctx context.Context, runID string) ([]string, error) {
	if runID == "" {
		return nil, errors.New("no run ID to find tagged instances by")
	}
	out, err := c.ec2.DescribeInstancesWithContext(ctx, &ec2.DescribeInstancesInput{
		Filters: []*ec2.Filter{
			{Name: aws.String("tag:" + driver.RunTagKey), Values: aws.StringSlice([]string{runID})},
			{Name: aws.String("instance-state-name"), Values: aws.StringSlice(liveStates)},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("list instances tagged %s=%s: %w", driver.RunTagKey, runID, err)
	}
	var ids, fresh []string
	known := map[string]bool{}
	for _, id := range TrackedInstanceIDs() {
		known[id] = true
	}
	for _, r := range out.Reservations {
		for _, in := range r.Instances {
			id := aws.StringValue(in.InstanceId)
			ids = append(ids, id)
			if !known[id] {
				known[id] = true
				fresh = append(fresh, id)
			}
		}
	}
	if len(fresh) > 0 {
		trackInstances(fresh...)
		c.recordInstances(fresh...)
	}

	return ids, nil
}

// liveStates are the instance states a run's cleanup still has to terminate.
var liveStates = []string{"pending", "running", "stopping", "stopped"}

// MarkTaggedRun tells the run's destroy.sh to also sweep instances tagged with its run ID.
func (c Client) MarkTaggedRun() error {
	path := c.infra.Aws.TrackedInstancesFile
	if path == "" {
		return nil // no qainfra run directory, e.g. a local run without state
	}

	return os.WriteFile(filepath.Join(filepath.Dir(path), driver.TaggedInstancesMarker), nil, 0o600)
}

// SecurityGroupName returns a security group's name; Rancher's EC2 machine config takes names, not IDs.
func (c Client) SecurityGroupName(ctx context.Context, id string) (string, error) {
	out, err := c.ec2.DescribeSecurityGroupsWithContext(ctx, &ec2.DescribeSecurityGroupsInput{
		GroupIds: aws.StringSlice([]string{id}),
	})
	if err != nil {
		return "", fmt.Errorf("describe security group %s: %w", id, err)
	}
	if len(out.SecurityGroups) != 1 {
		return "", fmt.Errorf("security group %s: found %d", id, len(out.SecurityGroups))
	}

	return aws.StringValue(out.SecurityGroups[0].GroupName), nil
}

// ForgetInstances drops terminated ids from the tracked-instances file, so destroy.sh skips them.
func (c Client) ForgetInstances(ids ...string) error {
	path := c.infra.Aws.TrackedInstancesFile
	if path == "" {
		return nil
	}
	trackedFileMu.Lock()
	defer trackedFileMu.Unlock()
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	gone := map[string]bool{}
	for _, id := range ids {
		gone[id] = true
	}
	var keep []string
	for _, id := range strings.Fields(string(raw)) {
		if !gone[id] {
			keep = append(keep, id)
		}
	}
	out := ""
	if len(keep) > 0 {
		out = strings.Join(keep, "\n") + "\n"
	}

	// The path is qainfra's own run-state file (driver.AwsConfig), never user input.
	return os.WriteFile(path, []byte(out), 0o600) //nolint:gosec // G703: trusted run-state path
}

// TrackedInstanceIDs returns the instance IDs created outside Tofu this run.
func TrackedInstanceIDs() []string {
	trackedMu.Lock()
	defer trackedMu.Unlock()

	return append([]string{}, trackedInstanceIDs...)
}

// DeleteInstances terminates instances by ID. It is used for resources created
// directly through the AWS SDK, which are not tracked by the Tofu state.
func (c Client) DeleteInstances(instanceIDs ...string) error {
	var ids []string
	for _, id := range instanceIDs {
		if id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}

	_, err := c.ec2.TerminateInstances(&ec2.TerminateInstancesInput{
		InstanceIds: aws.StringSlice(ids),
	})
	if err != nil {
		return resources.ReturnLogError("error terminating instances %v: %w\n", ids, err)
	}

	resources.LogLevel("info", "Terminated instances created outside Tofu state: %v", ids)

	return nil
}

func (c Client) DeleteInstance(ip string) error {
	if ip == "" {
		return resources.ReturnLogError("must sent a ip")
	}

	data := &ec2.DescribeInstancesInput{
		Filters: []*ec2.Filter{
			{
				Name:   aws.String("ip-address"),
				Values: aws.StringSlice([]string{ip}),
			},
		},
	}

	res, err := c.ec2.DescribeInstances(data)
	if err != nil {
		return resources.ReturnLogError("error describing instances: %w\n", err)
	}

	found := false
	for _, r := range res.Reservations {
		for _, node := range r.Instances {
			if *node.State.Name != "running" {
				continue
			}

			found = true
			terminateInput := &ec2.TerminateInstancesInput{
				InstanceIds: aws.StringSlice([]string{*node.InstanceId}),
			}

			_, err := c.ec2.TerminateInstances(terminateInput)
			if err != nil {
				return fmt.Errorf("error terminating instance: %w", err)
			}
			instanceName := "Unknown"
			if len(node.Tags) > 0 {
				for _, tag := range node.Tags {
					if *tag.Key == "Name" {
						instanceName = *tag.Value
					}
				}
			}
			resources.LogLevel("info", "Terminated instance-> {id: %s, name: %s, ip: %s}",
				*node.InstanceId, instanceName, *node.PublicIpAddress)
		}
	}

	if !found {
		return resources.ReturnLogError("no running instances found for ip: %s\n", ip)
	}

	return nil
}

func (c Client) GetInstanceIDByIP(ipAddress string) (string, error) {
	if ipAddress == "" {
		return "", resources.ReturnLogError("calling GetInstanceIDByIP with empty ip address, must send a valid ip address")
	}

	ipAddrType := "ip-address"
	if strings.Contains(ipAddress, ":") {
		ipAddrType = "ipv6-address"
	}

	input := &ec2.DescribeInstancesInput{
		Filters: []*ec2.Filter{
			{
				Name:   aws.String(ipAddrType),
				Values: []*string{aws.String(ipAddress)},
			},
		},
	}

	result, err := c.ec2.DescribeInstances(input)
	if err != nil {
		return "", resources.ReturnLogError("failed to describe instances: %v", err)
	}

	// Check if any instances were found.
	if len(result.Reservations) == 0 {
		return "", resources.ReturnLogError("no instances found with the public IP address: %s", ipAddress)
	}

	// Extract and return the instance ID.
	for _, reservation := range result.Reservations {
		for _, instance := range reservation.Instances {
			return *instance.InstanceId, nil
		}
	}

	return "", resources.ReturnLogError("no instances found with the public IP address: ")
}

func (c Client) StopInstance(instanceID string) error {
	if instanceID == "" {
		return resources.ReturnLogError("calling StopInstance with empty instance ID, must send a valid instance ID")
	}

	input := &ec2.StopInstancesInput{
		InstanceIds: []*string{aws.String(instanceID)},
	}

	_, err := c.ec2.StopInstances(input)
	if err != nil {
		return resources.ReturnLogError("failed to stop instance %s: %v", instanceID, err)
	}

	stopErr := c.waitInstanceStop(instanceID)
	if stopErr != nil {
		return resources.ReturnLogError("timed out on stop instance %s: %v", instanceID, stopErr)
	}

	return nil
}

func (c Client) StartInstance(instanceID string) error {
	if instanceID == "" {
		return resources.ReturnLogError("calling StartInstance with empty instance ID, must send a valid instance ID")
	}

	input := &ec2.StartInstancesInput{
		InstanceIds: []*string{aws.String(instanceID)},
	}

	_, err := c.ec2.StartInstances(input)
	if err != nil {
		return resources.ReturnLogError("failed to start instance %s: %v", instanceID, err)
	}

	startErr := c.waitForInstanceRunning(instanceID)
	if startErr != nil {
		return resources.ReturnLogError("timed out on start instance %s: %v", instanceID, startErr)
	}

	return nil
}

func (c Client) RebootInstance(instanceID string) error {
	if instanceID == "" {
		return resources.ReturnLogError("calling RebootInstance with empty instance ID, must send a valid instance ID")
	}

	input := &ec2.RebootInstancesInput{
		InstanceIds: []*string{aws.String(instanceID)},
	}

	_, err := c.ec2.RebootInstances(input)
	if err != nil {
		return resources.ReturnLogError("failed to reboot instance %s: %v", instanceID, err)
	}

	startErr := c.waitForInstanceRunning(instanceID)
	if startErr != nil {
		return resources.ReturnLogError("timed out on reboot instance %s: %v", instanceID, startErr)
	}

	return nil
}

func (c Client) ReleaseElasticIps(ipAddress string) error {
	if ipAddress == "" {
		return resources.ReturnLogError("calling ReleaseElasticIps with empty ip address, must send a valid ip address")
	}

	input := &ec2.DescribeInstancesInput{
		Filters: []*ec2.Filter{
			{
				Name:   aws.String("ip-address"),
				Values: aws.StringSlice([]string{ipAddress}),
			},
		},
	}

	result, err := c.ec2.DescribeInstances(input)
	if err != nil {
		return resources.ReturnLogError("error describing instances: %w\n", err)
	}

	for _, r := range result.Reservations {
		for _, i := range r.Instances {
			if i.PublicIpAddress != nil {
				addressesInput := &ec2.DescribeAddressesInput{
					Filters: []*ec2.Filter{
						{
							Name:   aws.String("domain"),
							Values: []*string{aws.String("vpc")},
						},
						{
							Name:   aws.String("public-ip"),
							Values: []*string{i.PublicIpAddress},
						},
					},
				}

				addressesOutput, addrErr := c.ec2.DescribeAddresses(addressesInput)
				if addrErr != nil {
					return resources.ReturnLogError("error describing elastic ip: %w\n", addrErr)
				}

				if len(addressesOutput.Addresses) > 0 {
					allocationID := addressesOutput.Addresses[0].AllocationId
					_, addrErr = c.ec2.ReleaseAddress(&ec2.ReleaseAddressInput{AllocationId: allocationID})
					if addrErr != nil {
						return resources.ReturnLogError("error releasing elastic ip: %w\n", addrErr)
					}

					resources.LogLevel("info", "released eips %s from intances: %v", *i.PublicIpAddress, *i.InstanceId)
				}
			}
		}
	}

	return nil
}

// runKeyName prefers the key resolved from a running node over the configured one.
func (c Client) runKeyName() string {
	if c.sshKeyName != "" {
		return c.sshKeyName
	}

	return c.infra.SSH.KeyName
}

func (c Client) create(name string) (*ec2.Reservation, error) {
	volume, err := strconv.ParseInt(c.infra.Aws.EC2.VolumeSize, 10, 64)
	if err != nil {
		return nil, resources.ReturnLogError("error converting volume size to int64: %w\n", err)
	}

	input := &ec2.RunInstancesInput{
		ImageId:      aws.String(c.infra.Aws.EC2.Ami),
		InstanceType: aws.String(c.infra.Aws.EC2.InstanceClass),
		MinCount:     aws.Int64(1),
		MaxCount:     aws.Int64(1),
		KeyName:      aws.String(c.runKeyName()),
		NetworkInterfaces: []*ec2.InstanceNetworkInterfaceSpecification{
			{
				AssociatePublicIpAddress: aws.Bool(true),
				DeviceIndex:              aws.Int64(0),
				SubnetId:                 aws.String(c.infra.Aws.Subnets),
				Groups:                   aws.StringSlice([]string{c.infra.Aws.SgId}),
			},
		},
		BlockDeviceMappings: []*ec2.BlockDeviceMapping{
			{
				DeviceName: aws.String("/dev/sda1"),
				Ebs: &ec2.EbsBlockDevice{
					VolumeSize: aws.Int64(volume),
					VolumeType: aws.String("gp2"),
				},
			},
		},
		Placement: &ec2.Placement{
			AvailabilityZone: aws.String(c.infra.Aws.AvailabilityZone),
		},
		TagSpecifications: []*ec2.TagSpecification{
			{
				ResourceType: aws.String("instance"),
				Tags: []*ec2.Tag{
					{
						Key:   aws.String("Name"),
						Value: aws.String(name + "-distros-qa"),
					},
					{
						Key:   aws.String("Team"),
						Value: aws.String("distros-qa"),
					},
				},
			},
		},
	}

	return c.ec2.RunInstances(input)
}

func (c Client) waitForInstanceRunning(instanceId string) error {
	input := &ec2.DescribeInstanceStatusInput{
		InstanceIds:         aws.StringSlice([]string{instanceId}),
		IncludeAllInstances: aws.Bool(true),
	}

	ticker := time.NewTicker(15 * time.Second)
	timeout := time.After(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-timeout:
			return errors.New("timed out waiting for instance to be in running state and pass status checks")
		case <-ticker.C:
			statusRes, err := c.ec2.DescribeInstanceStatus(input)
			if err != nil {
				return fmt.Errorf("error describing instance status: %w", err)
			}

			if len(statusRes.InstanceStatuses) == 0 {
				continue
			}

			status := statusRes.InstanceStatuses[0]
			if *status.InstanceStatus.Status == "ok" && *status.SystemStatus.Status == "ok" {
				resources.LogLevel("info", "Instance %s is running and passed status checks", instanceId)

				return nil
			}
		}
	}
}

func (c Client) waitInstanceStop(instanceID string) error {
	input := &ec2.DescribeInstanceStatusInput{
		InstanceIds:         aws.StringSlice([]string{instanceID}),
		IncludeAllInstances: aws.Bool(true),
	}

	ticker := time.NewTicker(10 * time.Second)
	timeout := time.After(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-timeout:
			return resources.ReturnLogError("timed out waiting for instance to stop")
		case <-ticker.C:
			statusRes, err := c.ec2.DescribeInstanceStatus(input)
			if err != nil {
				return resources.ReturnLogError("error describing instance status: %w\n", err)
			}

			status := statusRes.InstanceStatuses[0]
			if *status.InstanceState.Name == "stopped" {
				resources.LogLevel("info", "Instance %s is stopped", instanceID)

				return nil
			}
		}
	}
}

func (c Client) fetchIP(nodeID string) (publicIP, privateIP string, err error) {
	waitErr := c.waitForInstanceRunning(nodeID)
	if waitErr != nil {
		return "", "", resources.ReturnLogError("error waiting for instance to be running: %w\n", waitErr)
	}

	id := &ec2.DescribeInstancesInput{
		InstanceIds: aws.StringSlice([]string{nodeID}),
	}
	result, err := c.ec2.DescribeInstances(id)
	if err != nil {
		return "", "", resources.ReturnLogError("error describing instances: %w\n", err)
	}

	for _, r := range result.Reservations {
		for _, i := range r.Instances {
			if i.PublicIpAddress != nil && i.PrivateIpAddress != nil {
				return *i.PublicIpAddress, *i.PrivateIpAddress, nil
			}
		}
	}

	return "", "", resources.ReturnLogError("no ip found for instance: %s\n", nodeID)
}

func extractID(reservation *ec2.Reservation) (string, error) {
	if len(reservation.Instances) == 0 || reservation.Instances[0].InstanceId == nil {
		return "", errors.New("no instance ID found")
	}

	return *reservation.Instances[0].InstanceId, nil
}

// terminateTimeout covers the terminate call and the wait together; a var so tests can shrink it.
var (
	terminateTimeout = 5 * time.Minute
	describeTimeout  = 1 * time.Minute
)

// liveInstanceStates excludes "terminated" so recycled IPs never match dead instances.
var liveInstanceStates = []string{"pending", "running", "stopping", "stopped", "shutting-down"}

// InstanceIDByIP returns the ID of the single live instance owning ip, or "" when none exists.
// It errors on ambiguous matches so callers never terminate the wrong instance.
func (c Client) InstanceIDByIP(ip string) (string, error) {
	if ip == "" {
		return "", resources.ReturnLogError("must send an ip")
	}

	filterNames := []string{"ip-address", "private-ip-address"}
	if strings.Contains(ip, ":") {
		filterNames = []string{"ipv6-address"}
	}

	ids := map[string]struct{}{}
	for _, filterName := range filterNames {
		filters := []*ec2.Filter{
			{Name: aws.String(filterName), Values: aws.StringSlice([]string{ip})},
			{Name: aws.String("instance-state-name"), Values: aws.StringSlice(liveInstanceStates)},
		}
		// Public and IPv6 addresses are unique across live instances, so only private
		// addresses (unique per VPC, not per subnet) are scoped to the VPC.
		if filterName == "private-ip-address" {
			vpcID, vpcErr := c.scopeVPCID()
			if vpcErr != nil {
				return "", vpcErr
			}
			if vpcID != "" {
				filters = append(filters, &ec2.Filter{
					Name:   aws.String("vpc-id"),
					Values: aws.StringSlice([]string{vpcID}),
				})
			}
		}

		ctx, cancel := context.WithTimeout(context.Background(), describeTimeout)
		res, err := c.ec2.DescribeInstancesWithContext(ctx, &ec2.DescribeInstancesInput{Filters: filters})
		cancel()
		if err != nil {
			return "", resources.ReturnLogError("error describing instances using %s: %w\n", filterName, err)
		}
		for _, reservation := range res.Reservations {
			for _, instance := range reservation.Instances {
				if instance.InstanceId != nil {
					ids[*instance.InstanceId] = struct{}{}
				}
			}
		}
	}

	switch len(ids) {
	case 0:
		return "", nil
	case 1:
		for id := range ids {
			return id, nil
		}
	}

	return "", resources.ReturnLogError("ip %s matches multiple live instances: %v\n", ip, ids)
}

// scopeVPCID prefers the configured VPC, avoiding ec2:DescribeSubnets, and falls back to the subnet's VPC.
func (c Client) scopeVPCID() (string, error) {
	if c.infra == nil {
		return "", nil
	}
	if c.infra.Aws.VPCID != "" {
		return c.infra.Aws.VPCID, nil
	}
	if c.infra.Aws.Subnets == "" {
		return "", nil
	}

	return c.vpcIDOfSubnet(c.infra.Aws.Subnets)
}

// vpcIDOfSubnet resolves the VPC so private IPs are checked across all its subnets.
func (c Client) vpcIDOfSubnet(subnetID string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), describeTimeout)
	defer cancel()

	res, err := c.ec2.DescribeSubnetsWithContext(ctx, &ec2.DescribeSubnetsInput{
		SubnetIds: aws.StringSlice([]string{subnetID}),
	})
	if err != nil {
		return "", resources.ReturnLogError("error resolving vpc of subnet %s: %w\n", subnetID, err)
	}
	if len(res.Subnets) != 1 || aws.StringValue(res.Subnets[0].VpcId) == "" {
		return "", resources.ReturnLogError("subnet %s did not resolve to exactly one vpc\n", subnetID)
	}

	return aws.StringValue(res.Subnets[0].VpcId), nil
}

// TerminateInstanceByIDAndWait terminates the instance and blocks until EC2 reports it terminated.
// An unknown or already terminated instance is success, so reruns converge.
func (c Client) TerminateInstanceByIDAndWait(instanceID string) error {
	if instanceID == "" {
		return resources.ReturnLogError("must send an instance id")
	}

	ctx, cancel := context.WithTimeout(context.Background(), terminateTimeout)
	defer cancel()

	ids := []*string{aws.String(instanceID)}
	if _, err := c.ec2.TerminateInstancesWithContext(ctx, &ec2.TerminateInstancesInput{InstanceIds: ids}); err != nil {
		if isInstanceNotFound(err) {
			resources.LogLevel("info", "instance %s not found, treating as terminated", instanceID)

			return nil
		}

		return resources.ReturnLogError("error terminating instance %s: %w\n", instanceID, err)
	}

	if err := c.ec2.WaitUntilInstanceTerminatedWithContext(ctx, &ec2.DescribeInstancesInput{InstanceIds: ids}); err != nil {
		return resources.ReturnLogError("error waiting for termination of %s: %w\n", instanceID, err)
	}
	resources.LogLevel("info", "instance %s terminated", instanceID)

	return nil
}

func isInstanceNotFound(err error) bool {
	var aerr awserr.Error

	return errors.As(err, &aerr) && strings.HasPrefix(aerr.Code(), "InvalidInstanceID.NotFound")
}
