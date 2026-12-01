package qainfra

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/resources"
)

// clusterNodesJSON mirrors the cluster_nodes_json output that rancher/qa-infra-automation's Tofu cluster_nodes module emits.
type clusterNodesJSON struct {
	Type     string `json:"type"`
	Metadata struct {
		// SchemaVersion is 0 on qa-infra refs that predate the versioned contract (treated as 1).
		SchemaVersion int    `json:"schema_version,omitempty"`
		KubeAPIHost   string `json:"kube_api_host"`
		FQDN          string `json:"fqdn"`
		SSHUser       string `json:"ssh_user"`
		SSHPrivateKey string `json:"ssh_private_key,omitempty"`
		Airgap        bool   `json:"airgap,omitempty"`
		Arch          string `json:"arch,omitempty"`
		RunID         string `json:"run_id,omitempty"`
		QAInfraSHA    string `json:"qa_infra_sha,omitempty"`
		// The dualstack/ipv6 modules publish the bastion here instead of a bastion object.
		BastionIP  string `json:"bastion_ip,omitempty"`
		BastionDNS string `json:"bastion_dns,omitempty"`
	} `json:"metadata"`
	Nodes   []clusterNode   `json:"nodes"`
	Bastion *clusterBastion `json:"bastion,omitempty"`
}

type clusterNode struct {
	Name       string   `json:"name"`
	Roles      []string `json:"roles"`
	PublicIP   string   `json:"public_ip"`
	PrivateIP  string   `json:"private_ip"`
	IPv6       string   `json:"ipv6,omitempty"`
	InstanceID string   `json:"instance_id,omitempty"`
	OS         string   `json:"os,omitempty"`
	SSHUser    string   `json:"ssh_user,omitempty"`
	AZ         string   `json:"az,omitempty"`
}

type clusterBastion struct {
	PublicIP   string `json:"public_ip"`
	PublicDNS  string `json:"public_dns"`
	PrivateIP  string `json:"private_ip"`
	InstanceID string `json:"instance_id,omitempty"`
}

// maxClusterNodesSchema is the newest cluster_nodes_json contract this code understands.
const maxClusterNodesSchema = 2

func (c *clusterNodesJSON) validateSchema() error {
	if c.Metadata.SchemaVersion > maxClusterNodesSchema {
		return fmt.Errorf("cluster_nodes_json schema_version %d is newer than supported (%d); update distros-test-framework",
			c.Metadata.SchemaVersion, maxClusterNodesSchema)
	}

	return nil
}

// fetchClusterNodesJSON reads the Tofu cluster_nodes_json output from the
// already-applied module.
func fetchClusterNodesJSON(tofuDir string) (*clusterNodesJSON, error) {
	cmd := exec.Command("tofu", "output", "-raw", "cluster_nodes_json")
	cmd.Dir = tofuDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("tofu output -raw cluster_nodes_json: %w (stderr: %s)",
			err, strings.TrimSpace(stderr.String()))
	}

	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return nil, errors.New("cluster_nodes_json output is empty — did 'tofu apply' complete?")
	}

	return parseClusterNodesJSON(raw)
}

func parseClusterNodesJSON(raw []byte) (*clusterNodesJSON, error) {
	var data clusterNodesJSON
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("unmarshal cluster_nodes_json: %w", err)
	}
	if err := data.validateSchema(); err != nil {
		return nil, err
	}
	if data.Bastion == nil && data.Metadata.BastionIP != "" {
		data.Bastion = &clusterBastion{PublicIP: data.Metadata.BastionIP, PublicDNS: data.Metadata.BastionDNS}
	}

	return &data, nil
}

// fetchDatastoreEndpoint reads the external_db module's rendered connection string ("" if absent, e.g. an etcd run).
func fetchDatastoreEndpoint(tofuDir string) string {
	cmd := exec.Command("tofu", "output", "-raw", "datastore_endpoint")
	cmd.Dir = tofuDir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		resources.LogLevel("debug", "datastore_endpoint output unavailable: %v (stderr: %s)",
			err, strings.TrimSpace(stderr.String()))

		return ""
	}

	return strings.TrimSpace(stdout.String())
}

// buildStaticInventory turns a cluster_nodes_json payload into a static Ansible inventory YAML.
func buildStaticInventory(data *clusterNodesJSON, product string) string {
	assigned := assignNodeGroups(data, product)

	var b strings.Builder
	writeInventoryVars(&b, data)
	writeInventoryHosts(&b, data, assigned)
	writeInventoryChildren(&b, data, assigned, "", true)

	return b.String()
}

func isWindowsNode(n *clusterNode) bool {
	return strings.EqualFold(n.OS, "windows") || strings.Contains(strings.ToLower(n.Name), "windows")
}

// assignNodeGroups maps each node to its inventory group (master/servers/workers/windows_workers)
// with mutually-exclusive first-match-wins rules.
func assignNodeGroups(data *clusterNodesJSON, _ string) map[string]string {
	assigned := make(map[string]string) // node name -> group

	// master: first etcd node, else first cp (external-datastore has no etcd).
	masterFound := false
	for _, roleSet := range [][]string{{"etcd"}, {"cp"}} {
		for i := range data.Nodes {
			n := &data.Nodes[i]
			if isWindowsNode(n) {
				continue
			}
			if hasAnyRole(n.Roles, roleSet) {
				assigned[n.Name] = "master"
				masterFound = true

				break
			}
		}
		if masterFound {
			break
		}
	}
	for i := range data.Nodes {
		n := &data.Nodes[i]
		if _, ok := assigned[n.Name]; ok {
			continue
		}
		if isWindowsNode(n) {
			if hasAnyRole(n.Roles, []string{"worker"}) {
				assigned[n.Name] = "windows_workers"
			}
			continue
		}
		switch {
		// Any remaining node with etcd or cp is a K3s/RKE2 server.
		// Extra etcd-only nodes in a split-role topology install as servers.
		case hasAnyRole(n.Roles, []string{"etcd", "cp"}):
			assigned[n.Name] = "servers"
		case hasAnyRole(n.Roles, []string{"worker"}):
			assigned[n.Name] = "workers"
		}
	}

	return assigned
}

// nodeRole returns the rke2_node_role value for a node.
func nodeRole(n *clusterNode, assigned map[string]string) string {
	switch {
	case assigned[n.Name] == "master":
		return "master"
	case hasAnyRole(n.Roles, []string{"cp", "etcd"}):
		return "server"
	default:
		return "agent"
	}
}

// writeLine writes the given parts followed by a newline, avoiding an
// intermediate concatenated string.
func writeLine(b *strings.Builder, parts ...string) {
	for _, p := range parts {
		b.WriteString(p)
	}
	b.WriteString("\n")
}

// writeInventoryVars writes the all.vars block.
func writeInventoryVars(b *strings.Builder, data *clusterNodesJSON) {
	b.WriteString("all:\n")
	b.WriteString("  vars:\n")
	b.WriteString(`    ansible_ssh_common_args: "-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"` + "\n")
	if data.Metadata.SSHUser != "" {
		writeLine(b, "    ansible_user: ", yamlQuote(data.Metadata.SSHUser))
	}
	if data.Metadata.KubeAPIHost != "" {
		writeLine(b, "    kube_api_host: ", yamlQuote(data.Metadata.KubeAPIHost))
	}
	if data.Metadata.FQDN != "" {
		writeLine(b, "    fqdn: ", yamlQuote(data.Metadata.FQDN))
	}
	if data.Metadata.SSHPrivateKey != "" {
		writeLine(b, "    ansible_ssh_private_key_file: ", yamlQuote(data.Metadata.SSHPrivateKey))
	}
}

// writeInventoryHosts writes the all.hosts block.
func writeInventoryHosts(b *strings.Builder, data *clusterNodesJSON, assigned map[string]string) {
	b.WriteString("  hosts:\n")
	for i := range data.Nodes {
		n := &data.Nodes[i]
		writeLine(b, "    ", n.Name, ":")
		writeLine(b, "      ansible_host: ", yamlQuote(n.PublicIP))
		writeLine(b, "      node_roles: ", yamlInlineList(n.Roles))
		writeLine(b, "      rke2_node_role: ", yamlQuote(nodeRole(n, assigned)))
		if isWindowsNode(n) {
			sshUser := n.SSHUser
			if sshUser == "" {
				sshUser = "Administrator"
			}
			writeLine(b, "      node_os: \"windows\"")
			writeLine(b, "      ansible_user: ", yamlQuote(sshUser))
			writeLine(b, "      ansible_connection: \"ssh\"")
			writeLine(b, "      ansible_shell_type: \"powershell\"")
			writeLine(b, "      ansible_become: false")
			writeLine(b, "      ansible_pipelining: false")
		}
	}
}

// writeInventoryChildren writes the all.children groups (master/servers/workers/windows_workers)
// after any pre-rendered extra groups; withHost repeats ansible_host under each member.
func writeInventoryChildren(b *strings.Builder, data *clusterNodesJSON, assigned map[string]string,
	extra string, withHost bool,
) {
	groups := []string{"master", "servers", "workers", "windows_workers"}
	groupMembers := make(map[string][]clusterNode)
	for i := range data.Nodes {
		n := &data.Nodes[i]
		if g, ok := assigned[n.Name]; ok {
			groupMembers[g] = append(groupMembers[g], *n)
		}
	}

	anyChildren := extra != ""
	for _, g := range groups {
		if len(groupMembers[g]) > 0 {
			anyChildren = true

			break
		}
	}
	if !anyChildren {
		return
	}

	b.WriteString("  children:\n")
	b.WriteString(extra)
	for _, g := range groups {
		members := groupMembers[g]
		if len(members) == 0 {
			// Mirror qa-infra: an empty windows_workers keeps `all:!windows_workers` plays warning-free.
			if g == "windows_workers" {
				writeLine(b, "    ", g, ":")
				b.WriteString("      hosts: {}\n")
			}

			continue
		}
		sort.SliceStable(members, func(i, j int) bool { return members[i].Name < members[j].Name })
		writeLine(b, "    ", g, ":")
		b.WriteString("      hosts:\n")
		for i := range members {
			n := &members[i]
			writeLine(b, "        ", n.Name, ":")
			if withHost {
				writeLine(b, "          ansible_host: ", yamlQuote(n.PublicIP))
			}
		}
	}
}

func hasAnyRole(have, want []string) bool {
	for _, h := range have {
		if slices.Contains(want, h) {
			return true
		}
	}

	return false
}

// yamlQuote wraps a scalar in double quotes and escapes embedded quotes /
// backslashes. Cheap-and-cheerful — sufficient for the IPs, FQDNs, SSH user
// strings and paths we deal with here.
func yamlQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

func yamlInlineList(items []string) string {
	if len(items) == 0 {
		return "[]"
	}
	quoted := make([]string, len(items))
	for i, it := range items {
		quoted[i] = yamlQuote(it)
	}

	return "[" + strings.Join(quoted, ", ") + "]"
}

// writeStaticInventory ties fetch + build + write into a single call site.
// Logs a sanitized summary so failures during the run point at the right node.
func writeStaticInventory(config *driver.InfraConfig) error {
	data, err := fetchClusterNodesJSON(config.InfraProvisioner.TFNodeSource)
	if err != nil {
		return fmt.Errorf("fetch cluster_nodes_json: %w", err)
	}

	var yaml string
	ssh := config.Cluster.SSH
	if config.InfraProvisioner.AirgapSetup {
		yaml, err = buildAirgapInventory(data, ssh.User, ssh.PrivKeyPath, ssh.KeyName)
		if err != nil {
			return err
		}
	} else if env := networkEnv(config.Module); env != "" {
		yaml, err = buildNetworkInventory(data, env, ssh.User, ssh.PrivKeyPath)
		if err != nil {
			return err
		}
	} else {
		yaml = buildStaticInventory(data, config.Product)
	}

	resources.LogLevel("info",
		"Static inventory: %d node(s); kube_api_host=%s fqdn=%s",
		len(data.Nodes), data.Metadata.KubeAPIHost, data.Metadata.FQDN)

	if err := os.MkdirAll(filepath.Dir(config.InfraProvisioner.Inventory.Path), 0o755); err != nil {
		return fmt.Errorf("create inventory dir: %w", err)
	}
	if err := os.WriteFile(config.InfraProvisioner.Inventory.Path, []byte(yaml), 0o644); err != nil {
		return fmt.Errorf("write inventory: %w", err)
	}

	return nil
}

// validateWindowsCNI fails before provisioning when Windows agents are requested
// without a CNI RKE2 supports on Windows (the playbook would only fail after apply).
func validateWindowsCNI(config *driver.InfraConfig) error {
	srcTFVars := ""
	if config.InfraProvisioner != nil {
		srcTFVars = filepath.Join(config.InfraProvisioner.RootDir, "infrastructure", "qainfra", "vars.tfvars")
	}
	windows, err := windowsRequested(srcTFVars)
	if err != nil {
		return err
	}
	if !windows {
		return nil
	}
	if config.InfraProvisioner != nil && config.InfraProvisioner.AirgapSetup {
		return errors.New("windows agents are not supported with airgap: the airgap inventory has no windows_workers group")
	}
	if env := networkEnv(config.Module); env != "" {
		return fmt.Errorf("windows agents are not supported with ENV_MODULE %q: "+
			"the %s inventory has no windows host vars", config.Module, env)
	}
	if !strings.EqualFold(config.Product, "rke2") {
		return fmt.Errorf("windows agents are only supported with rke2, got product %q", config.Product)
	}

	cni, err := effectiveCNI(config.CNI, config.Cluster.Config.ServerFlags)
	if err != nil {
		return err
	}
	if cni != "calico" && cni != "flannel" {
		return fmt.Errorf("windows agents need CNI calico or flannel, got %q; set CNI or server_flags cni:", cni)
	}

	return nil
}
