package testcase

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/rancher/distros-test-framework/internal/pkg/assert"
	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/resources"

	. "github.com/onsi/gomega"
	kubeversion "k8s.io/apimachinery/pkg/util/version"
)

const (
	statusRunning = "Running"
	nslookup      = "kubernetes.default.svc.cluster.local"
)

func TestIngress(cluster *driver.Cluster, applyWorkload, deleteWorkload bool) {
	var workloadErr error
	if applyWorkload {
		workloadErr = resources.ManageWorkload("apply", "ingress.yaml")
		Expect(workloadErr).NotTo(HaveOccurred(), "ingress manifest not deployed")
	}

	getIngressRunning := "kubectl get pods -n test-ingress -l k8s-app=nginx-app-ingress" +
		" --field-selector=status.phase=Running  --kubeconfig="
	err := assert.ValidateOnHost(getIngressRunning+resources.KubeConfigFile, statusRunning)
	Expect(err).NotTo(HaveOccurred())

	probe := ingressProbe{
		namespace: "test-ingress",
		name:      "test-ingress",
		host:      "foo1.bar.com",
		expected:  "test-ingress",
	}
	probe.verify(Default, cluster, resources.RunCommandOnNodeContext)

	if deleteWorkload {
		workloadErr = resources.ManageWorkload("delete", "ingress.yaml")
		Expect(workloadErr).NotTo(HaveOccurred(), "Ingress manifest not deleted")
	}
}

type ingressProbe struct {
	namespace string
	name      string
	host      string
	expected  string
	dualStack bool
}

type ingressRunner func(context.Context, string, string) (string, error)

func (p *ingressProbe) verify(g Gomega, cluster *driver.Cluster, run ingressRunner) {
	timeout := 7 * time.Minute
	if p.dualStack {
		timeout = 2 * time.Minute
	}

	ctx, stop := context.WithTimeout(context.Background(), timeout)
	defer stop()

	g.Eventually(ctx, func() error {
		attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()

		return p.check(attempt, cluster, run)
	}).WithPolling(5*time.Second).Should(Succeed(), "verify ingress %s/%s", p.namespace, p.name)
}

type ingressTargets struct {
	ips        []string
	viaTraefik bool
}

func (p *ingressProbe) targets(ctx context.Context, product string) (ingressTargets, error) {
	ingress, fetchErr := resources.FetchIngress(ctx, p.namespace, p.name)
	if fetchErr != nil {
		return ingressTargets{}, fetchErr
	}

	published := ingress.Status.LoadBalancer.Ingress
	var ips []string
	for _, address := range published {
		if address.IP != "" {
			ips = append(ips, address.IP)
		}
	}

	if len(ips) > 0 {
		return ingressTargets{ips: ips}, nil
	}

	class := ingress.Annotations["kubernetes.io/ingress.class"]
	if ingress.Spec.IngressClassName != nil {
		class = *ingress.Spec.IngressClassName
	}

	missingIP := fmt.Errorf("ingress %s/%s has no published IP", p.namespace, p.name)
	if product != "rke2" || len(published) != 0 || (class != "" && class != "traefik" && class != "rke2-traefik") {
		return ingressTargets{}, missingIP
	}

	// Traefik 3.8.1 started publishing ClusterIPs. The chart's appVersion can lag behind its image tag.
	image, imageErr := resources.RunHostArgsQuietContext(ctx, "kubectl", "get", "daemonset", "rke2-traefik",
		"-n", "kube-system", "--kubeconfig", resources.KubeConfigFile, "-o",
		`jsonpath={.spec.template.spec.containers[?(@.name=="rke2-traefik")].image}`)
	if imageErr != nil {
		return ingressTargets{}, fmt.Errorf("get kube-system/rke2-traefik image for ingress %s/%s: %w",
			p.namespace, p.name, imageErr)
	}

	if !needsTraefikFallback(image) {
		return ingressTargets{}, missingIP
	}

	return traefikServiceTargets(ctx)
}

func needsTraefikFallback(image string) bool {
	ref, _, _ := strings.Cut(strings.TrimSpace(image), "@")
	name, tag, _ := strings.Cut(path.Base(ref), ":")
	if name != "hardened-traefik" && name != "traefik" {
		return false
	}

	v, parseErr := kubeversion.ParseSemantic(tag)
	if parseErr != nil || v.Major() != 3 {
		return false
	}

	return v.Minor() == 6 || v.Minor() == 7 || (v.Minor() == 8 && v.Patch() == 0)
}

func traefikServiceTargets(ctx context.Context) (ingressTargets, error) {
	out, svcErr := resources.RunHostArgsQuietContext(ctx, "kubectl", "get", "service", "rke2-traefik", "-n", "kube-system",
		"--kubeconfig", resources.KubeConfigFile, "-o",
		`jsonpath={.spec.type}{" "}{.spec.externalIPs[*]}{"|"}{.spec.clusterIPs[*]}`)
	if svcErr != nil {
		return ingressTargets{}, fmt.Errorf("get service kube-system/rke2-traefik: %w", svcErr)
	}

	// Traefik versions before 3.8.1 publish externalIPs, so wait for them in Ingress status.
	service, addresses, _ := strings.Cut(out, "|")
	ips := strings.Fields(addresses)
	if strings.TrimSpace(service) != "ClusterIP" || len(ips) == 0 || ips[0] == "None" {
		return ingressTargets{}, errors.New("service kube-system/rke2-traefik has no usable ClusterIP fallback")
	}

	return ingressTargets{ips: ips, viaTraefik: true}, nil
}

func (p *ingressProbe) check(ctx context.Context, cluster *driver.Cluster, run ingressRunner) error {
	if cluster == nil {
		return errors.New("cannot probe ingress without an initialized cluster")
	}

	targets, err := p.targets(ctx, cluster.Config.Product)
	if err != nil {
		return err
	}

	// The dual-stack bastion can reach external addresses but has no route to ClusterIPs.
	var serviceIPs []string
	checkExternal := p.dualStack && !targets.viaTraefik
	if checkExternal {
		out, svcErr := resources.RunHostArgsQuietContext(ctx, "kubectl", "get", "services", "-A",
			"--kubeconfig", resources.KubeConfigFile, "-o", "jsonpath={.items[*].spec.clusterIPs[*]}")
		if svcErr != nil {
			return fmt.Errorf("get ingress controller service IPs: %w", svcErr)
		}

		serviceIPs = strings.Fields(out)
	}

	for _, ip := range targets.ips {
		fromBastion := checkExternal && !slices.Contains(serviceIPs, ip)
		source, sourceErr := ingressSource(cluster, fromBastion)
		if sourceErr != nil {
			return sourceErr
		}

		cmd, cmdErr := p.curlCommand(ip)
		if cmdErr != nil {
			return cmdErr
		}

		result, runErr := run(ctx, cmd, source)
		if runErr != nil {
			return fmt.Errorf("probe ingress at %s: %w", ip, runErr)
		}

		if responseErr := p.checkResponse(ip, result); responseErr != nil {
			return responseErr
		}
	}

	via := ""
	if targets.viaTraefik {
		via = " via kube-system/rke2-traefik"
	}

	resources.LogLevel("info", "Ingress %s/%s%s at %s returned HTTP 200 with %q",
		p.namespace, p.name, via, strings.Join(targets.ips, ", "), p.expected)

	return nil
}

func ingressSource(cluster *driver.Cluster, fromBastion bool) (string, error) {
	if fromBastion {
		bastion, parseErr := netip.ParseAddr(strings.TrimSpace(cluster.Bastion.PublicIPv4Addr))
		if parseErr != nil {
			return "", fmt.Errorf("parse external dual-stack ingress bastion (BASTION_IP): %w", parseErr)
		}

		if !bastion.Is4() || !bastion.IsGlobalUnicast() {
			return "", errors.New("external dual-stack ingress requires a valid bastion IPv4 address (BASTION_IP)")
		}

		return bastion.String(), nil
	}

	nodes := cluster.AgentIPs
	if !agentDisabled(cluster.Config.ServerFlags) {
		nodes = clusterNodeIPs(cluster)
	}

	for _, node := range nodes {
		addr, err := netip.ParseAddr(strings.TrimSpace(node))
		if err != nil || !addr.IsGlobalUnicast() {
			continue
		}

		// RunCommandOnNodeContext appends :22 to the host.
		if addr.Is6() {
			return resources.EncloseSqBraces(addr.String()), nil
		}

		return addr.String(), nil
	}

	return "", errors.New("no cluster node with a usable SSH address for the ingress request")
}

func (p *ingressProbe) checkResponse(ip, result string) error {
	// SSH trims the leading newline when curl receives an empty body.
	sep := strings.LastIndexByte(result, '\n')
	status := result[sep+1:]
	if len(status) != 3 || strings.Trim(status, "0123456789") != "" {
		return fmt.Errorf("ingress at %s returned no HTTP status", ip)
	}

	if status != "200" {
		return fmt.Errorf("ingress at %s returned HTTP %s", ip, status)
	}

	if sep < 0 || !strings.Contains(result[:sep], p.expected) {
		return fmt.Errorf("ingress at %s returned HTTP 200 without %q", ip, p.expected)
	}

	return nil
}

func (p *ingressProbe) curlCommand(ip string) (string, error) {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return "", fmt.Errorf("parse ingress IP: %w", err)
	}

	url := "http://" + netip.AddrPortFrom(addr, 80).String() + "/name.html"

	return `curl -qsS --noproxy '*' --connect-timeout 5 --max-time 10 -w '\n%{http_code}' -H ` +
		resources.ShellQuote("Host: "+p.host) + " " + resources.ShellQuote(url), nil
}

func TestDNSAccess(applyWorkload, deleteWorkload bool) {
	var workloadErr error
	if applyWorkload {
		workloadErr = resources.ManageWorkload("apply", "dnsutils.yaml")
		Expect(workloadErr).NotTo(HaveOccurred(), "dnsutils manifest not deployed")
	}

	getPodDnsUtils := "kubectl get pods -n dnsutils dnsutils  --kubeconfig="
	err := assert.ValidateOnHost(getPodDnsUtils+resources.KubeConfigFile, statusRunning)
	Expect(err).NotTo(HaveOccurred())

	execDNSUtils := "kubectl exec -n dnsutils dnsutils --kubeconfig="
	err = assert.CheckComponentCmdHost(
		execDNSUtils+resources.KubeConfigFile+" -- nslookup kubernetes.default",
		nslookup,
	)
	Expect(err).NotTo(HaveOccurred())

	if deleteWorkload {
		workloadErr = resources.ManageWorkload("delete", "dnsutils.yaml")
		Expect(workloadErr).NotTo(HaveOccurred(), "dnsutils manifest not deleted")
	}
}

func TestIngressRoute(cluster *driver.Cluster, applyWorkload, deleteWorkload bool, apiVersion string) {
	// TODO: Remove when v1.32 in minimum supported version
	_, version, _ := resources.Product()
	workloadFile := "dynamic-ingressroute.yaml"
	if !resources.SliceContainsString([]string{"1.29", "1.30", "1.31"}, version) &&
		(apiVersion == "traefik.containo.us/v1alpha1") {
		resources.LogLevel("info", "\n%v\nAbove version is not supported for apiVersion: %v", version, apiVersion)
		return
	}

	workerNodes, err := resources.GetNodesByRoles("worker")
	Expect(workerNodes).NotTo(BeEmpty())
	Expect(err).NotTo(HaveOccurred())
	publicIp := workerNodes[0].ExternalIP + ".nip.io"

	if applyWorkload {
		// Update base IngressRoute manifest to use one of the Node External IPs.
		originalFilePath := resources.BasePath() +
			fmt.Sprintf("/workloads/%s/ingressroute.yaml", resources.WorkloadArchDir(cluster.Config.Arch))
		newFilePath := resources.BasePath() +
			fmt.Sprintf("/workloads/%s/%s", resources.WorkloadArchDir(cluster.Config.Arch), workloadFile)
		content, errRead := os.ReadFile(originalFilePath)
		if errRead != nil {
			Expect(errRead).NotTo(HaveOccurred(), "failed to read file for ingressroute resource")
		}

		replacer := strings.NewReplacer("$YOURDNS", publicIp, "$APIVERSION", apiVersion)
		newContent := replacer.Replace(string(content))
		errWrite := os.WriteFile(newFilePath, []byte(newContent), 0o644)
		if errWrite != nil {
			Expect(errWrite).NotTo(HaveOccurred(),
				"failed to update file for ingressroute resource to use one of the node external ips")
		}

		// Deploy manifest and ensure pods are running.
		resources.LogLevel("debug", "Applying workload: %s", workloadFile)
		workloadErr := resources.ManageWorkload("apply", workloadFile)
		Expect(workloadErr).NotTo(HaveOccurred(), "IngressRoute manifest not successfully deployed")
	}

	validateIngressRoute("test-ingressroute", "app=whoami", publicIp)

	if deleteWorkload {
		resources.LogLevel("debug", "Deleting workload: %s", workloadFile)
		err = resources.ManageWorkload("delete", workloadFile)
		Expect(err).NotTo(HaveOccurred(), "IngressRoute manifest not successfully deleted")
	}
}

func validateIngressRoute(namespace, label, publicIP string) {
	getIngressRoutePodsRunning := fmt.Sprintf("kubectl get pods -n %s -l %s"+
		" --kubeconfig=%s", namespace, label, resources.KubeConfigFile)
	err := assert.ValidateOnHost(getIngressRoutePodsRunning, statusRunning)
	Expect(err).NotTo(HaveOccurred())

	// Query the IngressRoute Host.
	filters := map[string]string{
		"namespace": namespace,
		"label":     label,
	}

	var positiveAsserts []string
	negativeAsserts := "404 page not found"
	negativeAsserts = resources.CleanString(negativeAsserts)

	// retrying to get the node ip for the pods before running the tests.
	Eventually(func(g Gomega) {
		pods, getErr := resources.GetPodsFiltered(filters)
		g.Expect(getErr).NotTo(HaveOccurred(), getErr)
		for i := range pods {
			g.Expect(pods[i].IP).NotTo(Equal("<none>"))
			g.Expect(pods[i].IP).NotTo(BeEmpty())
			if pods[i].IP != "<none>" && pods[i].IP != "" {
				positiveAsserts = []string{
					"Hostname: " + pods[i].Name,
					"IP: " + pods[i].IP,
				}
				positiveAsserts = resources.CleanSliceStrings(positiveAsserts)
			}
		}
	}, "40s", "5s").Should(Succeed())

	err = assert.CheckComponentCmdHost("curl -sk http://"+publicIP+"/notls", positiveAsserts...)
	Expect(err).NotTo(HaveOccurred())

	err = assert.CheckComponentCmdHost("curl -sk https://"+publicIP+"/tls", positiveAsserts...)
	Expect(err).NotTo(HaveOccurred())

	err = assert.CheckComponentCmdHost("curl -sk http://"+publicIP+"/tls", negativeAsserts)
	Expect(err).NotTo(HaveOccurred())

	err = assert.CheckComponentCmdHost("curl -sk https://"+publicIP+"/notls", negativeAsserts)
	Expect(err).NotTo(HaveOccurred())
}
