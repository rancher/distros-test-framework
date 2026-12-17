package template

import (
	"fmt"
	"strings"

	. "github.com/onsi/gomega"
	"github.com/rancher/distros-test-framework/internal/pkg/customflag"
	"github.com/rancher/distros-test-framework/internal/provisioning/driver"
	"github.com/rancher/distros-test-framework/internal/resources"
)

func Template(cluster *driver.Cluster, template TestTemplate) {
	if customflag.ServiceFlag.TestTemplateConfig.WorkloadName != "" &&
		strings.HasSuffix(customflag.ServiceFlag.TestTemplateConfig.WorkloadName, ".yaml") {
		err := resources.ManageWorkload(
			"apply",
			customflag.ServiceFlag.TestTemplateConfig.WorkloadName,
		)
		Expect(err).NotTo(HaveOccurred())
	}

	err := runVersionChecks(template, runVersionCommands, func() error {
		return upgradeVersion(cluster, template.InstallMode)
	})
	Expect(err).NotTo(HaveOccurred())
}

func runVersionChecks(template TestTemplate, commands func(TestTemplate) error, upgrade func() error) error {
	check := func() error {
		if err := commands(template); err != nil {
			return fmt.Errorf("validate version bump commands: %w", err)
		}

		if template.TestConfig != nil {
			testCaseWrapper(template)
		}

		return nil
	}

	if err := check(); err != nil || template.InstallMode == "" {
		return err
	}

	if err := upgrade(); err != nil {
		return fmt.Errorf("upgrade to %s: %w", template.InstallMode, err)
	}

	updateExpectedValue(template)

	return check()
}
