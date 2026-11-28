package rancher

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	cniRE      = regexp.MustCompile(`^[a-z0-9-]+(,[a-z0-9-]+)*$`)
	fileDestRE = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)
	sha256RE   = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	secretKey  = regexp.MustCompile(`(?i)token|secret|password|access-key|datastore-endpoint`)
)

// OptionalFile is one "dest,url[,sha256]" entry of OPTIONAL_FILES, as in the qa-infra rke2 playbook.
type OptionalFile struct {
	Dest, URL, SHA256 string
}

// ValidateCNI accepts an empty CNI (product default) or rke2 cni names like "cilium" or "multus,canal".
func ValidateCNI(product, cni string) error {
	if cni == "" {
		return nil
	}
	if product != "rke2" {
		return fmt.Errorf("cni %q is rke2-only; %s clusters use their default CNI", cni, product)
	}
	if !cniRE.MatchString(cni) {
		return fmt.Errorf("cni %q must be lowercase names joined by commas, e.g. cilium or multus,canal", cni)
	}

	return nil
}

// cniCharts are the HelmCharts rke2 deploys per CNI name, e.g. "multus,canal" -> rke2-multus, rke2-canal.
var cniCharts = []string{"canal", "calico", "cilium", "flannel", "multus"}

// ResolveCNI returns cni, or def when cni is empty, after checking the KDM release offers it.
func ResolveCNI(rel Release, cni, def string) (string, error) {
	if cni == "" {
		cni = def
	}
	if cni == "" {
		return "", fmt.Errorf("%s has no default cni in KDM; set one", rel.Version)
	}
	for _, o := range rel.ServerArgs.CNI.Options {
		if o == cni {
			return cni, nil
		}
	}

	return "", fmt.Errorf("cni %q is not offered for %s; KDM options: %v", cni, rel.Version, rel.ServerArgs.CNI.Options)
}

// FlagsCNI returns the cni set by a flags map, joining a YAML list with commas.
func FlagsCNI(flags map[string]any) string {
	switch v := flags["cni"].(type) {
	case string:
		return v
	case []any:
		parts := make([]string, len(v))
		for i, p := range v {
			parts[i] = fmt.Sprint(p)
		}

		return strings.Join(parts, ",")
	default:
		return ""
	}
}

// CheckCNICharts checks the cluster's kube-system HelmCharts deploy exactly the CNIs in cni.
func CheckCNICharts(cni string, charts []string) error {
	have := map[string]bool{}
	for _, c := range charts {
		have[c] = true
	}
	want := map[string]bool{}
	for _, name := range strings.Split(cni, ",") {
		want["rke2-"+name] = true
		if !have["rke2-"+name] {
			return fmt.Errorf("cni %q: HelmChart rke2-%s missing; charts: %v", cni, name, charts)
		}
	}
	for _, name := range cniCharts {
		if have["rke2-"+name] && !want["rke2-"+name] {
			return fmt.Errorf("cni %q: unexpected HelmChart rke2-%s; charts: %v", cni, name, charts)
		}
	}

	return nil
}

// ParseFlags decodes a server/worker flags blob (config.yaml lines, literal \n allowed) into a map.
func ParseFlags(flags string) (map[string]any, error) {
	cfg := map[string]any{}
	text := strings.TrimSpace(strings.ReplaceAll(flags, `\n`, "\n"))
	if text == "" {
		return cfg, nil
	}
	if err := yaml.Unmarshal([]byte(text), &cfg); err != nil {
		return nil, fmt.Errorf("flags %q are not config.yaml mappings: %w", text, err)
	}

	return cfg, nil
}

// NodeConfig merges flags with the keys the test owns into config.yaml content; flags may not set owned keys.
func NodeConfig(flags map[string]any, owned map[string]any) (string, error) {
	cfg := make(map[string]any, len(flags)+len(owned))
	for k, v := range flags {
		cfg[k] = v
	}
	for k, v := range owned {
		if _, ok := flags[k]; ok {
			return "", fmt.Errorf("flags must not set %q; the test sets it", k)
		}
		cfg[k] = v
	}
	if len(cfg) == 0 {
		return "", nil
	}
	b, err := yaml.Marshal(cfg)

	return string(b), err
}

// IsCIS reports whether the flags select an rke2 CIS profile, which needs host preparation before rke2 starts.
func IsCIS(flags map[string]any) bool {
	profile, _ := flags["profile"].(string)
	return strings.Contains(profile, "cis")
}

// ParseOptionalFiles parses space-separated "dest,url[,sha256]" entries; dest is absolute and url https.
func ParseOptionalFiles(raw string) ([]OptionalFile, error) {
	var files []OptionalFile
	for _, entry := range strings.Fields(raw) {
		parts := strings.Split(entry, ",")
		if len(parts) < 2 || len(parts) > 3 {
			return nil, fmt.Errorf("optional file %q must be dest,url[,sha256]", entry)
		}
		f := OptionalFile{Dest: parts[0], URL: parts[1]}
		if len(parts) == 3 {
			f.SHA256 = parts[2]
		}
		if !fileDestRE.MatchString(f.Dest) || strings.Contains(f.Dest, "..") {
			return nil, fmt.Errorf("optional file dest %q must be an absolute path without ..", f.Dest)
		}
		if u, err := url.Parse(f.URL); err != nil || u.Scheme != "https" || u.Host == "" {
			return nil, fmt.Errorf("optional file url %q must be https", f.URL)
		}
		if f.SHA256 != "" && !sha256RE.MatchString(f.SHA256) {
			return nil, fmt.Errorf("optional file checksum %q must be a sha256 hex digest", f.SHA256)
		}
		files = append(files, f)
	}

	return files, nil
}

// RedactConfig masks the values of secret-looking keys in a config.yaml or Rancher's JSON 50-rancher.yaml.
func RedactConfig(raw string) (string, error) {
	cfg := map[string]any{}
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		return "", errors.New("config is not a YAML mapping; not shown in case it holds secrets")
	}
	if len(cfg) == 0 {
		return "", nil
	}
	for k := range cfg {
		if secretKey.MatchString(k) {
			cfg[k] = "<redacted>"
		}
	}
	b, err := yaml.Marshal(cfg)

	return string(b), err
}
