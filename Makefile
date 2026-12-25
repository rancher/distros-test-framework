include ./config/.env

#========================= Run acceptance tests in docker =========================#

test-env-up:
	@./scripts/docker_run.sh test-env-up

test-run:
	@./scripts/docker_run.sh test-run

## Use this to run automatically without need to change image name
test-run-new:
	@./scripts/docker_run.sh test-run-new

## Use this to build and run automatically
test-build-run:
	@./scripts/docker_run.sh test-build-run

## Use this to run on the same environment + cluster from the previous last container -${TAGNAME} created
test-run-state:
	@./scripts/docker_run.sh test-run-state

## Re-run tracked source changes in the previous container without exporting its state or secrets.
test-run-updates:
	@./scripts/docker_run.sh test-run-updates

## use this to test a new run on a totally new fresh environment after delete also aws resources
test-complete: test-env-clean test-env-down remove-tf-state test-env-up test-run

test-logs:
	@./scripts/docker_run.sh test-logs

image-stats:
	@./scripts/docker_run.sh image-stats

test-env-down:
	@./scripts/docker_run.sh test-env-down

test-env-clean:
	@./scripts/delete_resources.sh

#========================= Run acceptance tests locally =========================#
remove-tf-state:
	@rm -rf ./infrastructure/legacy/${ENV_PRODUCT}/.terraform
	@rm -rf ./infrastructure/legacy/${ENV_PRODUCT}/.terraform.lock.hcl ./infrastructure/legacy/${ENV_PRODUCT}/terraform.tfstate ./infrastructure/legacy/${ENV_PRODUCT}/terraform.tfstate.backup
	@rm -rf ./infrastructure/qainfra/.terraform
	@rm -rf ./infrastructure/qainfra/terraform.tfstate*
	@rm -rf ./tmp/qainfra-ansible

## use this to skip tests
test-skip:
	ifdef SKIP
		SKIP_FLAG=--ginkgo.skip="${SKIP}"
	endif

test-create:
	@go test -timeout=45m -v -count=1 ./entrypoint/createcluster/...

test-cert-rotate:
	@go test -timeout=45m -v -count=1 ./entrypoint/certrotate/...

test-secrets-encrypt:
	@go test -timeout=45m -v -count=1 ./entrypoint/secretsencrypt/...

test-validate:
	@go test -timeout=45m -v -count=1 ./entrypoint/validatecluster/...

test-upgrade-suc:
	@go test -timeout=45m -v -tags=upgradesuc -count=1 ./entrypoint/upgradecluster/... -sucUpgradeVersion ${SUC_UPGRADE_VERSION} -channel "${CHANNEL}"

test-upgrade-manual:
	@go test -timeout=45m -v -tags=upgrademanual -count=1 ./entrypoint/upgradecluster/... -installVersionOrCommit ${INSTALL_VERSION_OR_COMMIT} -channel ${CHANNEL}

test-upgrade-node-replacement:
	@go test -timeout=120m -v -tags=upgradereplacement -count=1 ./entrypoint/upgradecluster/... -installVersionOrCommit ${INSTALL_VERSION_OR_COMMIT} -channel ${CHANNEL}

test-run-sonobuoy:
	@go test -timeout=170m -v -count=1 ./entrypoint/conformance/... $(if ${SONOBUOY_VERSION},-sonobuoyVersion ${SONOBUOY_VERSION}) --ginkgo.timeout=170m

test-create-mixedos:
	@go test -timeout=45m -v -count=1 ./entrypoint/mixedoscluster/... $(if ${SONOBUOY_VERSION},-sonobuoyVersion ${SONOBUOY_VERSION})

test-create-dualstack:
	@go test -timeout=45m -v -count=1 ./entrypoint/dualstack/...

test-version-bump:
	@go test -timeout=45m -v -count=1 ./entrypoint/versionbump/... -tags=versionbump \
	-cmd "${CMD}" \
    -expectedValue ${EXPECTED_VALUE} \
    $(if ${VALUE_UPGRADED},-expectedValueUpgrade ${VALUE_UPGRADED}) \
	$(if ${INSTALL_VERSION_OR_COMMIT},-installVersionOrCommit ${INSTALL_VERSION_OR_COMMIT}) \
	$(if ${CHANNEL},-channel ${CHANNEL}) \
	$(if ${TEST_CASE},-testCase "${TEST_CASE}") \
	$(if ${WORKLOAD_NAME},-workloadName ${WORKLOAD_NAME}) \
	$(if ${DESCRIPTION},-description "${DESCRIPTION}") \
	$(if ${APPLY_WORKLOAD},-applyWorkload ${APPLY_WORKLOAD}) \
	$(if ${DELETE_WORKLOAD},-deleteWorkload ${DELETE_WORKLOAD})

test-components-bump:
	@go test -timeout=45m -v -count=1 ./entrypoint/versionbump/... -tags=components \
	-expectedValue ${EXPECTED_VALUE} \
	$(if ${VALUE_UPGRADED},-expectedValueUpgrade ${VALUE_UPGRADED}) \
	$(if ${INSTALL_VERSION_OR_COMMIT},-installVersionOrCommit ${INSTALL_VERSION_OR_COMMIT}) \
	$(if ${EXPECTED_CHARTS_VALUE}, -expectedChartsValue ${EXPECTED_CHARTS_VALUE}) \
	$(if ${CHARTS_VALUE_UPGRADED}, -expectedChartsValueUpgrade ${CHARTS_VALUE_UPGRADED})

test-validate-selinux:
	@go test -timeout=45m -v -count=1 ./entrypoint/selinux/... \
	$(if ${INSTALL_VERSION_OR_COMMIT},-installVersionOrCommit ${INSTALL_VERSION_OR_COMMIT}) \
	$(if ${CHANNEL},-channel ${CHANNEL})

test-restart-service:
	@go test -timeout=45m -v -count=1 ./entrypoint/restartservice/...

test-reboot-instances:
	@go test -timeout=45m -v -count=1 ./entrypoint/rebootinstances/...

test-private-registry:
	@TEST_TAG=privateregistry go test -timeout=45m -v -tags=privateregistry -count=1 ./entrypoint/airgap/... -destroy ${DESTROY}

test-system-default-registry:
	@TEST_TAG=systemdefaultregistry go test -timeout=45m -v -tags=systemdefaultregistry -count=1 ./entrypoint/airgap/... -destroy ${DESTROY}

test-tarball:
	@TEST_TAG=tarball go test -timeout=45m -v -tags=tarball -count=1 ./entrypoint/airgap/... -destroy ${DESTROY} \
	$(if ${TARBALL_TYPE},-tarballType ${TARBALL_TYPE})

test-killall-uninstall:
	@go test -timeout=120m -v -count=1 ./entrypoint/killalluninstall/... -destroy "${DESTROY}"

test-nvidia:
	@go test -timeout=60m -v -count=1 ./entrypoint/nvidia/... -destroy "${DESTROY}"

test-kata:
	@go test -timeout=180m -v -count=1 ./entrypoint/kata/... -destroy "${DESTROY}" --ginkgo.timeout=175m

#========================= TestCode Static Quality Check =========================#
pre-commit: go-check unit-tests

# Every test that runs locally without infra; entrypoint suites need real clusters, so they are left out.
unit-tests:
	@command -v jq >/dev/null || { echo "unit-tests need jq (release script tests)" >&2; exit 1; }
	@go test -race -count=1 ./internal/... ./cmd/...
	@sh scripts/security_regression_test.sh
	@sh scripts/release_checks_test.sh
	@bash scripts/qase_patch_validation_test.sh
	@bash scripts/compare_release_commits_test.sh
	@bash ops/releasebot/setup_test.sh
	@sh ops/releasebot/rb_test.sh

go-check:
	@gofmt -s -w .
	@gofumpt -l -w .
	@goimports -w .
	@go vet ./...
	@golangci-lint run --tests ./...

security-regression-tests:
	@sh scripts/security_regression_test.sh
	@go test -count=1 ./internal/provisioning/qainfra -run '^(TestLoadQAInfraTFVarsDebugLogDoesNotExposeSecrets|TestQAInfraConfigObjectsNotPassedToLogger)$$'

shell-regression-tests:
	@bash scripts/shell_regression_test.sh

shell-check: security-regression-tests shell-regression-tests
	@shellcheck infrastructure/legacy/airgap/setup/*.sh
	@shellcheck infrastructure/legacy/ipv6only/scripts/*.sh
	@shellcheck scripts/*.sh
