package rancher

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestPools(t *testing.T) {
	for _, tc := range []struct {
		layout string
		want   []MachinePool
	}{
		{"etcd:3,cp:2,worker:1", []MachinePool{
			{Name: "day1-pool1", Roles: []string{"etcd"}, Quantity: 3},
			{Name: "day1-pool2", Roles: []string{"controlplane"}, Quantity: 2},
			{Name: "day1-pool3", Roles: []string{"worker"}, Quantity: 1},
		}},
		{"etcd+cp:3,worker:1", []MachinePool{
			{Name: "day1-pool1", Roles: []string{"etcd", "controlplane"}, Quantity: 3},
			{Name: "day1-pool2", Roles: []string{"worker"}, Quantity: 1},
		}},
		{"etcd:1,worker:1,etcd:1", []MachinePool{
			{Name: "day1-pool1", Roles: []string{"etcd"}, Quantity: 1},
			{Name: "day1-pool2", Roles: []string{"worker"}, Quantity: 1},
			{Name: "day1-pool3", Roles: []string{"etcd"}, Quantity: 1},
		}},
	} {
		layout, err := ParseLayout(tc.layout)
		if err != nil {
			t.Fatal(err)
		}
		if got := Pools(layout, "day1"); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Pools(%s) = %+v, want %+v", tc.layout, got, tc.want)
		}
	}
}

func TestNodeDriverManifests(t *testing.T) {
	mc, err := EC2MachineConfigManifest("day1-mc", &EC2MachineConfig{
		Region: "us-east-2", Zone: "a", SecurityGroup: "qa-sg", AMI: "ami-1", InstanceType: "t3.xlarge",
		Tags: map[string]string{"dtf-run": "run1", "Team": "distros-qa"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err = json.Unmarshal([]byte(mc), &m); err != nil {
		t.Fatal(err)
	}
	if m["kind"] != EC2MachineConfigKind || m["securityGroupReadonly"] != true ||
		m["tags"] != "Team,distros-qa,dtf-run,run1" || m["zone"] != "a" {
		t.Fatalf("machine config = %s", mc)
	}

	layout, _ := ParseLayout("etcd+cp:3,worker:1")
	pools := Pools(layout, "day1")
	pools[0].MachineConfig, pools[1].MachineConfig = "day1-mc1", "day1-mc2"
	cluster, err := NodeDriverClusterManifest("day1", "v1.37.2+rke2r1", "", "cattle-global-data:cc-1", pools)
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Spec struct {
			CloudCredentialSecretName string
			RKEConfig                 map[string]any `json:"rkeConfig"`
		}
	}
	if err = json.Unmarshal([]byte(cluster), &c); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Spec.RKEConfig["machinePools"].([]any)
	if c.Spec.CloudCredentialSecretName != "cattle-global-data:cc-1" || len(got) != 2 ||
		strings.Contains(cluster, "machineGlobalConfig") {
		t.Fatalf("cluster = %s", cluster)
	}
	first, _ := got[0].(map[string]any)
	ref, _ := first["machineConfigRef"].(map[string]any)
	if first["quantity"] != 3.0 || first["etcdRole"] != true || first["controlPlaneRole"] != true ||
		first["workerRole"] != false || first["name"] != "day1-pool1" || ref["name"] != "day1-mc1" {
		t.Fatalf("pool1 = %v", first)
	}
}

func TestCloudCredentialAndKubeconfig(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v3/cloudcredentials":
			var in struct {
				Config map[string]string `json:"amazonec2credentialConfig"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.Config["accessKey"] != "AK" || in.Config["defaultRegion"] != "us-east-2" {
				http.Error(w, `{"message":"bad"}`, http.StatusUnprocessableEntity)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"cattle-global-data:cc-xyz"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v3/clusters/c-m-1" &&
			r.URL.Query().Get("action") == "generateKubeconfig":
			_, _ = w.Write([]byte(`{"config":"apiVersion: v1"}`))
		case r.URL.Path == "/v3/clusters/c-m-2":
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if id, err := c.CreateAmazonEC2Credential(ctx, "day1", "AK", "SK", "us-east-2"); err != nil ||
		id != "cattle-global-data:cc-xyz" {
		t.Fatalf("credential = %q, %v", id, err)
	}
	_, err = c.CreateAmazonEC2Credential(ctx, "day1", "other", "SK", "us-east-2")
	if err == nil || strings.Contains(err.Error(), "SK") {
		t.Fatalf("rejected credential error = %v", err)
	}
	if cfg, err := c.GenerateKubeconfig(ctx, "c-m-1"); err != nil || cfg != "apiVersion: v1" {
		t.Fatalf("kubeconfig = %q, %v", cfg, err)
	}
	if _, err := c.GenerateKubeconfig(ctx, "c-m-2"); err == nil {
		t.Fatal("empty kubeconfig accepted")
	}
}
