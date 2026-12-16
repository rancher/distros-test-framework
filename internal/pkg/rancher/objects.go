package rancher

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// FleetNamespace is where Rancher keeps provisioning clusters, snapshots and control planes.
const FleetNamespace = "fleet-default"

type condition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

type phaseStatus struct {
	Generation int `json:"generation"`
}

// ControlPlane is the subset of rke.cattle.io/v1 RKEControlPlane status the tests wait on.
type ControlPlane struct {
	Status struct {
		Conditions               []condition  `json:"conditions"`
		ETCDSnapshotCreate       *phaseStatus `json:"etcdSnapshotCreate"`
		ETCDSnapshotCreatePhase  string       `json:"etcdSnapshotCreatePhase"`
		ETCDSnapshotRestore      *phaseStatus `json:"etcdSnapshotRestore"`
		ETCDSnapshotRestorePhase string       `json:"etcdSnapshotRestorePhase"`
	} `json:"status"`
}

// ParseControlPlane decodes `kubectl get rkecontrolplane -o json` output.
func ParseControlPlane(raw string) (*ControlPlane, error) {
	var cp ControlPlane
	if err := json.Unmarshal([]byte(raw), &cp); err != nil {
		return nil, fmt.Errorf("decode rkecontrolplane: %w", err)
	}

	return &cp, nil
}

// ReadyMessage returns the Ready condition's message, e.g. what the planner is waiting for.
func (cp *ControlPlane) ReadyMessage() string {
	for _, c := range cp.Status.Conditions {
		if c.Type == "Ready" {
			return c.Message
		}
	}

	return ""
}

// Ready reports whether the Ready condition is True.
func (cp *ControlPlane) Ready() bool {
	for _, c := range cp.Status.Conditions {
		if c.Type == "Ready" {
			return c.Status == "True"
		}
	}

	return false
}

// SnapshotCreated reports whether snapshot request generation has finished on a ready control plane.
func (cp *ControlPlane) SnapshotCreated(generation int) bool {
	s := cp.Status
	return s.ETCDSnapshotCreate != nil && s.ETCDSnapshotCreate.Generation == generation &&
		s.ETCDSnapshotCreatePhase == "Finished" && cp.Ready()
}

// SnapshotCreateFailed reports whether Rancher gave up on snapshot request generation; a new
// generation is needed to retry, so waiting longer cannot help.
func (cp *ControlPlane) SnapshotCreateFailed(generation int) bool {
	s := cp.Status
	return s.ETCDSnapshotCreate != nil && s.ETCDSnapshotCreate.Generation == generation &&
		s.ETCDSnapshotCreatePhase == "Failed"
}

// SnapshotRestoreFailed reports whether Rancher gave up on restore request generation.
func (cp *ControlPlane) SnapshotRestoreFailed(generation int) bool {
	s := cp.Status
	return s.ETCDSnapshotRestore != nil && s.ETCDSnapshotRestore.Generation == generation &&
		s.ETCDSnapshotRestorePhase == "Failed"
}

// SnapshotRestored reports whether restore request generation has finished on a ready control plane.
func (cp *ControlPlane) SnapshotRestored(generation int) bool {
	s := cp.Status
	return s.ETCDSnapshotRestore != nil && s.ETCDSnapshotRestore.Generation == generation &&
		s.ETCDSnapshotRestorePhase == "Finished" && cp.Ready()
}

type snapshotList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		SnapshotFile struct {
			Name      string `json:"name"`
			Size      int64  `json:"size"`
			Status    string `json:"status"`
			CreatedAt string `json:"createdAt"`
		} `json:"snapshotFile"`
	} `json:"items"`
}

// SnapshotNames returns every etcdsnapshot object name in `kubectl get etcdsnapshots -o json`.
func SnapshotNames(raw string) (map[string]bool, error) {
	var l snapshotList
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		return nil, fmt.Errorf("decode etcdsnapshots: %w", err)
	}
	names := make(map[string]bool, len(l.Items))
	for _, i := range l.Items {
		names[i.Metadata.Name] = true
	}

	return names, nil
}

// NewSnapshot returns the object and file name of the newest usable snapshot absent from before.
func NewSnapshot(raw string, before map[string]bool) (name, fileName string, err error) {
	var l snapshotList
	if err = json.Unmarshal([]byte(raw), &l); err != nil {
		return "", "", fmt.Errorf("decode etcdsnapshots: %w", err)
	}

	sort.SliceStable(l.Items, func(i, j int) bool {
		return l.Items[i].SnapshotFile.CreatedAt > l.Items[j].SnapshotFile.CreatedAt
	})
	for _, i := range l.Items {
		f := i.SnapshotFile
		if before[i.Metadata.Name] || f.Size == 0 || strings.EqualFold(f.Status, "failed") {
			continue
		}

		return i.Metadata.Name, f.Name, nil
	}

	return "", "", errors.New("no new successful etcd snapshot yet")
}

// RegistrationToken holds the registration commands Rancher generates. All fields are secrets.
type RegistrationToken struct {
	Token               string `json:"token"`
	TokenSecretName     string `json:"tokenSecretName"`
	InsecureNodeCommand string `json:"insecureNodeCommand"`
	InsecureCommand     string `json:"insecureCommand"`
}

// tokenPlaceholder is what Rancher 2.14+ puts in the commands; the token itself is in TokenSecretName.
const tokenPlaceholder = "{token}"

// NeedsSecret reports whether the commands are templates that need the token from TokenSecretName.
func (t *RegistrationToken) NeedsSecret() bool {
	return strings.Contains(t.InsecureNodeCommand+t.InsecureCommand, tokenPlaceholder)
}

// Fill substitutes the token read from TokenSecretName into the command templates.
func (t *RegistrationToken) Fill(token string) {
	t.Token = token
	t.InsecureNodeCommand = strings.ReplaceAll(t.InsecureNodeCommand, tokenPlaceholder, token)
	t.InsecureCommand = strings.ReplaceAll(t.InsecureCommand, tokenPlaceholder, token)
}

// Redact replaces the token in s, so commands and their output can be logged. Without a known
// token it cannot tell what to mask, so it withholds s entirely.
func (t *RegistrationToken) Redact(s string) string {
	if t.Token == "" {
		return "<withheld: registration token unknown>"
	}

	return strings.ReplaceAll(s, t.Token, "<token>")
}

// Secrets returns every value that must stay out of logs and screenshots: the token and both commands.
func (t *RegistrationToken) Secrets() []string {
	return []string{t.Token, t.InsecureNodeCommand, t.InsecureCommand}
}

// ParseRegistrationToken returns the first token that has a registration command, from
// `kubectl get clusterregistrationtokens -o json`.
func ParseRegistrationToken(raw string) (*RegistrationToken, error) {
	var l struct {
		Items []struct {
			Status RegistrationToken `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		return nil, fmt.Errorf("decode clusterregistrationtokens: %w", err)
	}
	for _, i := range l.Items {
		t := i.Status
		if t.InsecureNodeCommand == "" && t.InsecureCommand == "" {
			continue
		}
		if t.NeedsSecret() && t.TokenSecretName == "" {
			return nil, errors.New("registration commands are templates, but status.tokenSecretName is empty")
		}

		return &t, nil
	}

	return nil, errors.New("cluster registration token has no commands yet")
}

// ImportCommand rewrites Rancher's import command to use the node's own kubectl.
func ImportCommand(insecureCommand, kubectl string) (string, error) {
	const pipe = "| kubectl apply"
	if !strings.Contains(insecureCommand, pipe) {
		return "", errors.New("import command does not pipe into kubectl apply; Rancher format changed")
	}

	return strings.Replace(insecureCommand, pipe, "| "+kubectl+" apply", 1), nil
}

// ClusterManifest renders a provisioning.cattle.io/v1 Cluster. An empty version makes it an imported cluster;
// an empty cni leaves the distro default CNI.
// MachinePool is one node-driver pool of a provisioning cluster: Quantity machines with the same roles,
// created from the machine config named MachineConfig.
type MachinePool struct {
	Name          string
	Roles         []string
	Quantity      int
	MachineConfig string
}

// Pools turns a layout (one roles entry per node, as ParseLayout returns) into machine pools: each run of
// nodes with the same roles is one pool, so etcd:3,controlplane:2,worker:1 is 3 pools and
// etcd+controlplane:3,worker:1 is 2. Pools are named prefix-pool1, prefix-pool2, ...
func Pools(layout [][]string, prefix string) []MachinePool {
	var pools []MachinePool
	for _, roles := range layout {
		if n := len(pools); n > 0 && slices.Equal(pools[n-1].Roles, roles) {
			pools[n-1].Quantity++
			continue
		}
		pools = append(pools, MachinePool{
			Name: fmt.Sprintf("%s-pool%d", prefix, len(pools)+1), Roles: roles, Quantity: 1,
		})
	}

	return pools
}

// EC2MachineConfig is the Amazon EC2 node driver's settings for a cluster's machines.
type EC2MachineConfig struct {
	Region, Zone, VPCID, SubnetID, SecurityGroup string
	AMI, InstanceType, RootSize, VolumeType      string
	SSHUser                                      string
	Tags                                         map[string]string
}

// EC2MachineConfigManifest renders an Amazonec2Config. The security group is used as is (readonly), so a
// shared group is never changed, and Tags (e.g. the run tag) go on every instance the driver creates.
func EC2MachineConfigManifest(name string, c *EC2MachineConfig) (string, error) {
	keys := make([]string, 0, len(c.Tags))
	for k := range c.Tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var tags []string
	for _, k := range keys {
		tags = append(tags, k, c.Tags[k])
	}
	b, err := json.Marshal(map[string]any{
		"apiVersion":            "rke-machine-config.cattle.io/v1",
		"kind":                  EC2MachineConfigKind,
		"metadata":              map[string]any{"name": name, "namespace": FleetNamespace},
		"region":                c.Region,
		"zone":                  c.Zone,
		"vpcId":                 c.VPCID,
		"subnetId":              c.SubnetID,
		"securityGroup":         []string{c.SecurityGroup},
		"securityGroupReadonly": true,
		"ami":                   c.AMI,
		"instanceType":          c.InstanceType,
		"rootSize":              c.RootSize,
		"volumeType":            c.VolumeType,
		"sshUser":               c.SSHUser,
		"tags":                  strings.Join(tags, ","),
	})

	return string(b), err
}

// EC2MachineConfigKind is the Amazon EC2 node driver's machine config kind.
const EC2MachineConfigKind = "Amazonec2Config"

// NodeDriverClusterManifest renders a provisioning cluster whose machines Rancher creates in pools, each from
// its machine config, with the given cloud credential.
func NodeDriverClusterManifest(name, kubernetesVersion, cni, credential string, pools []MachinePool) (string, error) {
	machinePools := make([]map[string]any, len(pools))
	for i, p := range pools {
		machinePools[i] = map[string]any{
			"name":             p.Name,
			"quantity":         p.Quantity,
			"etcdRole":         slices.Contains(p.Roles, "etcd"),
			"controlPlaneRole": slices.Contains(p.Roles, "controlplane"),
			"workerRole":       slices.Contains(p.Roles, "worker"),
			"machineConfigRef": map[string]string{"kind": EC2MachineConfigKind, "name": p.MachineConfig},
		}
	}
	rkeConfig := map[string]any{"machinePools": machinePools}
	if cni != "" {
		rkeConfig["machineGlobalConfig"] = map[string]any{"cni": cni}
	}
	b, err := json.Marshal(map[string]any{
		"apiVersion": "provisioning.cattle.io/v1",
		"kind":       "Cluster",
		"metadata":   map[string]any{"name": name, "namespace": FleetNamespace},
		"spec": map[string]any{
			"kubernetesVersion":         kubernetesVersion,
			"cloudCredentialSecretName": credential,
			"rkeConfig":                 rkeConfig,
		},
	})

	return string(b), err
}

func ClusterManifest(name, kubernetesVersion, cni string) (string, error) {
	spec := map[string]any{}
	if kubernetesVersion != "" {
		spec["kubernetesVersion"] = kubernetesVersion
		rkeConfig := map[string]any{}
		if cni != "" {
			rkeConfig["machineGlobalConfig"] = map[string]any{"cni": cni}
		}
		spec["rkeConfig"] = rkeConfig
	}
	b, err := json.Marshal(map[string]any{
		"apiVersion": "provisioning.cattle.io/v1",
		"kind":       "Cluster",
		"metadata":   map[string]any{"name": name, "namespace": FleetNamespace},
		"spec":       spec,
	})

	return string(b), err
}
