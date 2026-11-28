package testcase

import (
	"strings"
	"testing"
	"time"

	"github.com/onsi/gomega"
)

func TestWebhookRolledOut(t *testing.T) {
	for status, want := range map[string]bool{
		"3/3 1/1/1": true,
		"2/3 1/1/1": false, // new spec not observed yet
		"3/3 0/1/1": false, // old pod still serving
		"3/3 1/0/1": false, // new pod not ready
		"3/3 //1":   false, // jsonpath leaves empty fields while the pod starts
		"":          false,
		"1/1 0/0/0": false, // scaled to zero serves nothing
	} {
		if got := webhookRolledOut(status); got != want {
			t.Errorf("webhookRolledOut(%q) = %v, want %v", status, got, want)
		}
	}
}

func TestTailLines(t *testing.T) {
	if got := tailLines("a\nb", 5); got != "a\nb" {
		t.Errorf("short output changed: %q", got)
	}
	if got := tailLines("1\n2\n3\n4", 2); got != "... (2 earlier lines)\n3\n4" {
		t.Errorf("tailLines = %q", got)
	}
}

func TestLogChange(t *testing.T) {
	var last string
	logChange(&last, "w", "ready=false")
	logChange(&last, "w", "ready=false")
	if last != "ready=false" {
		t.Fatalf("last = %q", last)
	}
	logChange(&last, "w", "ready=true")
	if last != "ready=true" {
		t.Fatalf("state change not recorded: %q", last)
	}
}

func TestNodeVersions(t *testing.T) {
	got := nodeVersions("ip-1=v1.37.3-rc1+k3s1 ip-2=v1.37.2+k3s1 ")
	if got != "v1.37.3-rc1+k3s1 v1.37.2+k3s1" {
		t.Fatalf("nodeVersions = %q", got)
	}
	if nodeVersions("") != "" {
		t.Fatal("empty node list must give no versions")
	}
}

// The snapshot/restore wait relies on StopTrying(...).Now() inside a func(g Gomega) poll ending the
// wait at once with its message, instead of polling until the timeout.
func TestStopTryingEndsWaitAtOnce(t *testing.T) {
	var msg string
	g := gomega.NewGomega(func(m string, _ ...int) { msg = m })
	start := time.Now()
	g.Eventually(func(g gomega.Gomega) {
		gomega.StopTrying("rancher reports etcd snapshot create Failed").Now()
		g.Expect(true).To(gomega.BeFalse())
	}, "20m", "20s").Should(gomega.Succeed())
	if elapsed := time.Since(start); elapsed > 5*time.Second || !strings.Contains(msg, "Failed") {
		t.Fatalf("StopTrying took %s, message %q", elapsed, msg)
	}
}
