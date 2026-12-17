# Release bot

Turns a release request ("v1.37.1-rc1+k3s1 v1.37.1-rc2+rke2r1", typed at the captain's terminal in
v1, a Slack mention in v2) into the three things we do by hand today for every RC round:

1. **Release checks**: dispatch `release-checks.yaml` (GitHub Actions, this repo). No Jenkins job
   starts until that run passes; a run that ends otherwise stops the release before Jenkins.
2. **Qase runs**: dispatch `qase-patch-validation-create.yaml`, which creates the patch-validation
   runs for both products (plan ids rke2=14, k3s=20).
3. **Jenkins jobs**: schedule existing child jobs for each requested product/RC, with bounded
   concurrency per controller. Batch jobs remain manual entry points and coverage references;
   the bot does not launch them. Jobs run in phases per RC; a failure is triaged and rerun once
   when a transient-infrastructure rule allows it, otherwise the captain is asked (`retry`/`skip`).
   A parity test against the batch parameters is still to do (see "Execution model").

The v1 runs from the release captain's laptop, without Slack: the CLI executes the whole plan in a
terminal, with every command typed in there and a resume after an interrupt (see "Running on a
laptop (v1)"), and uses the captain's own tokens. The Slack listener (Socket Mode, `-listen`) and
the VM hosting are the v2, parked; where this file says "thread", v1 means the captain's terminal.
A second mode, `-bumps`, validates the month's version-bump issues of the K3s and RKE2 boards and
writes their results MDs (see "Bump issues").

## Status

| Piece | State |
|---|---|
| Parsing RC tags from the request text | Done (`internal/pkg/releasebot/parse.go`) |
| Plan: workflows + Qase RCs + job expansion | Done (`plan.go`) |
| GitHub client: tag check + `workflow_dispatch` | Done (`github.go`) |
| Jenkins client: crumb, `buildWithParameters`, queue → build, result | Done (`jenkins.go`) |
| Scheduler: shared per-controller `maxConcurrent`, phases per RC, `dependsOn` gates, reruns | Done (`scheduler.go`) |
| Parity test of per-job parameters against the batch Jenkinsfiles; OS-validation children | Not done (see "Execution model") |
| Failure triage + reruns | Done: every failure is triaged by the pinned skill through the broker (quick mode, no Jenkins tools, reuse per failure signature); a rerun is granted by the versioned transient rules and can be vetoed by the verdict; at most one; `retry`/`skip`/`triage` in the thread |
| Qase run id → `QASE_RUN_ID` of every job | Done (`qase.go`); title and `search` lookup checked read-only against the real API; runs the workflow created before the bot ran are used, not created again |
| Job matrix | Five phases, smoke split, upgrade starts, jobs checked on Jenkins (`config/releasebot/matrix.yaml`) |
| CLI with dry-run (`cmd/releasebot`) | Done |
| CLI execution from a laptop (v1): terminal commands, saved run and `-resume`, `-triage-local` | Done (`terminal.go`); first real run 2026-11-25 (2 K3s jobs on Mower, no workflows or Qase), interrupted and resumed without a second trigger |
| Bump mode (`-bumps`): board issues, bump-only check, one job per branch, MDs, `-bumps-post` | Done (`bumps*.go`); dry-run checked against both boards, not yet run with `-dry-run=false` |
| Commit check (`-commit-issues`, `rb commits`): every change since the previous GA has an issue in To Test or Done (Qase K3SRKE2-177), plus the release cycle's open issues; without RC tags, the month's release cycle with each issue's backports and PRs | Done (`commitissues*.go`, `commitcycle.go`); checked against the 2026-11 RCs of both products and the 2026-11 and 2026-12 release cycles |
| Run without Slack over SSH (`releasebot-run`, dry-run by default) | Done (`ops/releasebot/releasebot-run`, `releasebot-run@.service`); not yet run on the host |
| Mower default, `baler` split for airgap + conformance | Done (`matrix.yaml`); **temporary** Mower default, see "Jenkins matrix" |
| Unit tests | Done (`releasebot_test.go`: parsing, plan/order/prefix, Qase RC dedupe, Qase title/request-id matching/timeout, scheduler limits, transient and persistent query errors, lost trigger responses, canceled queue items, `dependsOn` release/block/validation, Jenkins trigger error classification over HTTP) |
| Slack app (v2): bot token, Socket Mode, `message.channels` event | Done; live-tested: mention and thread reply both arrive over the socket |
| Slack scopes (v2) `groups:read`, `groups:history`, `app_mentions:read` | **Waiting for workspace admin approval** |
| Resume after a restart; builds in unknown state watched instead of blocking new plans | Done (`runrecord.go`, `schedulerwatch.go`, `listener.go`) |
| Socket Mode listener (v2, `-listen`): auto-start, `status`/`stop`, concurrent runs | Done (`internal/pkg/slack`, `listener.go`, `planner.go`); dry-run verified live in #distros-test-reports, not yet run with `-dry-run=false` |
| Hosting (vSphere VM) | v2, parked: deployed once (CLI only), then its env file was removed; the laptop is the v1 |

Verified so far: `go build`, `go vet`, `go test -race`, `golangci-lint` and the `ops/` and
`scripts/` shell tests are clean (`make pre-commit`). A dry-run plan against real tags lists the
workflows, the Qase runs and the Jenkins jobs by phase, RC and controller. **The shipped matrix is
the full one** (five phases, about 35 jobs per RC: the last dry-run for 4 RCs of each product
listed 280 builds), so the first `-dry-run=false` run starts all of it; start with one RC and a low
`maxConcurrent`, or with a reduced matrix.

Output goes through `resources.LogLevel`: the plan, dispatches, job progress and summary are
`info`; warnings, query failures and non-SUCCESS results are `warn`; fatal errors are `error`.
With `LOG_LEVEL=debug`, each job also logs its full expanded parameters.

On the first laptop run, the captain used a reduced matrix (two K3s jobs on Mower, `-skip-workflows`,
`REPORT_TO_QASE=false`) on 2026-11-25. That run exercised Jenkins only.

## How it works

### Code layout

`cmd/releasebot` contains flags, environment reads, mode selection and dependency wiring.
The application lives in `internal/pkg/releasebot`, split by responsibility within one package:

- `app.go` and `controllers.go`: orchestration, injected client factories and client reuse.
- `plan.go`, `planner.go`, `planoutput.go`: matrix validation, planning and presentation.
- `scheduler.go`, `schedulercommands.go`, `schedulerstatus.go`, `capacity.go`: execution and run controls.
- `triage.go`: the request/verdict contract and rerun gate.
- `triagebroker.go`: broker transport, spool, isolation checks, verdict reuse and the Claude runner.
- `failurelog.go`, `transient.go`, `redact.go`: failure extraction, fixed retry rules and secret redaction.
- `terminal.go`: a CLI run driven from the terminal (commands, saved run, resume) and in-process triage.
- `bumps.go`, `bumpsgithub.go`, `bumpsplan.go`, `bumpsrun.go`, `bumpsreport.go`, `bumpspost.go`: the bump
  mode (rules, board reads, plan, run, MD and posting).
- `commitissues.go`, `commitissuesgithub.go`, `commitissuesreport.go`: the commit check (Qase K3SRKE2-177):
  changes since the previous GA, their issues and board status, and the MD.

File names use lowercase joined words; test files retain Go's `_test.go` suffix.
An additional directory would be a separate package, not just a visual grouping. Keep these
files together while they share run and triage contracts; extract a package when it has a clear
API and one-way dependencies. Avoid generic `utils`, `types` or `responses` packages.
Contexts are passed explicitly to operations; clients are reused without a global singleton.

The structure follows [Go's module layout guidance](https://go.dev/doc/modules/layout) and
[package naming guidance](https://go.dev/blog/package-names). Client factories follow the same
dependency-injection approach as [GitHub CLI's Factory](https://github.com/cli/cli/blob/trunk/pkg/cmdutil/factory.go).

### When a job fails, step by step

The whole path of a failed build in a running plan; the sections linked give the details.

1. **The build ends with anything but SUCCESS** (FAILURE, UNSTABLE, ABORTED). The scheduler sees
   it on its next poll and frees the Jenkins slot. From now on the later phases of that RC wait;
   other RCs and the other product carry on.
2. **Can it still be rerun automatically?** No AI involved (`rerunDenied` in
   `schedulercommands.go`). A job already rerun once, or an ABORTED build, goes straight to step 6:
   triage could not change anything. A build whose state is unknown (trigger response lost, status
   unreadable 10 times in a row) has no result yet: it keeps its Jenkins slot, its dependents wait,
   and it is checked every 5 min. When it is seen finishing, its result goes through these steps like
   any other (a failure is triaged); one Jenkins has not answered for in 4 h is given up.
3. **Quick triage** (see [Triage broker](#triage-broker)). Without a running broker
   (`releasebot-triage@<user>`) or with `-triage-spool` unset, this is skipped and the job goes to
   step 6 ("automatic triage unavailable"). Otherwise:
   - the bot downloads the console log (last 8 MiB) and extracts the failing part (secrets
     redacted), a signature, and whether a Ginkgo spec failed; a log it cannot read goes to step 6
     untriaged, as no rule can match it;
   - a failure already triaged in the last 24 h reuses that verdict (`triagebroker.go`): an
     infrastructure failure by signature across jobs, RCs and products (one outage, one triage), a
     test failure by job and signature;
   - otherwise the request goes through the spool to the broker, which runs `claude-sandbox` in
     quick mode (Sonnet, the pinned skill, no Jenkins tools: it decides from the excerpt; prompt on
     stdin, 5 min limit)
     and returns a verdict `{action, bucket, confidence, summary, evidence}`. The bot waits up to
     `-triage-wait` (1 h). Measured: about $0.13–0.37 and 30 s per failure.
4. **Two keys for an automatic rerun** (see [Failure triage and retry
   policy](#failure-triage-and-retry-policy)): the verdict must agree (`rerun`, bucket exactly
   `INFRA`, confidence at least 80, cited evidence) **and** a deterministic transient rule must
   match the build's main error (EC2 capacity, AWS throttling or 5xx, a lost Jenkins agent, the
   Docker Hub pull limit), with no spec failed. The rule grants; the verdict can only veto.
5. **Automatic rerun.** The job goes back to the queue as attempt 2 with a new hostname prefix,
   and the thread gets "rerunning … (triage: …)". If attempt 2 fails too, step 2 sends it to step 6.
6. **"Needs help"** (`NEEDS HELP` in the captain's terminal; in v2, the Slack thread mentioning who
   started the run), with the job, its result,
   the build link and the triage summary. The job and its RC's later phases wait for a reply:
   - `retry <job> [rc]` runs it again;
   - `skip <job> [rc]` counts it as passed (SKIPPED) and lets the next phase start;
   - `triage <job> [rc]` runs the full triage (Opus, with the independent verifier;
     about 7 min and $3) and posts it; the job keeps waiting for `retry` or `skip`;
   - `stop` starts no new job and ends the waiting ones as failed.
7. **End of the run.** The summary lists every job. Failures (SKIPPED is not one) make the run end
   with an error. A run waits for its watched builds before it reports its end; nothing it leaves
   blocks other plans. A bot restart resumes the run in its thread (see [Listen mode](#listen-mode)).

### Parsing

`ParseRequest` finds `vX.Y.Z-rcN+k3sN` and `vX.Y.Z-rcN+rke2rN` anywhere in the text. It undoes
Slack escaping first, so tags inside links (`<url|tag>`), code spans and `%2B`-encoded URLs still
match. Duplicates are dropped.
A message with no tags is rejected. The word `baler` (any case) asks for the Baler split (see
"Jenkins matrix").

### Workflows

- `release-checks.yaml` gets `k3s_versions` and `rke2_versions` (comma separated; empty inputs
  are omitted). Its `rke2_lts_versions` input is for manual runs; the bot does not set it.
  The [captain checks](release-checks.md#rc-release-branch) require every RC commit to be
  reachable from its product's `release-X.Y` branch before Jenkins jobs can start.
  A new-minor `.0` RC has no GA in its minor for the commit comparison, so the bot resolves the
  previous minor's latest GA, shows it in the plan and passes it as `commit_baselines`; when it
  cannot be resolved the plan is refused.
  The bot dispatches it with `return_run_details`, so GitHub returns the run id, and it waits up to
  45 minutes for that run to pass before the Qase lookup and the Jenkins jobs. The run id is saved
  with the run state, so a resumed run checks the same run again before any job. A `stop` during
  the wait ends the run as stopped, with no Qase lookup and no job.
- `qase-patch-validation-create.yaml` gets `rcs`, one `vX.Y.Z-rcN` per patch version. The script
  creates the runs for both products from each entry, so k3s and rke2 of the same version collapse
  into one. When the products are on different RCs of the same version (k3s rc1, rke2 rc2), the
  higher RC is used and the plan prints a warning.
- Both run on `dtfRef` from the matrix (`qa-infra-RC-1`): GitHub runs the workflow file and the
  checked-out code of that branch. The workflow must also exist on the default branch for the
  dispatch to find it. The bot requests and saves the GitHub run IDs for both workflows.

### Qase run ids

The bot searches Qase for each exact title before dispatching any workflow, including with
`-skip-jobs`. For example, RC1 and RC2 of K3s v1.35.12 in December use
`K3S December 2026 Patch Validation for v1.35.12+k3s1`. The bot selects the newest active
match for each title. A failed search, a timeout (`-qase-timeout`), or matches for only part
of the plan stop the dispatch.

If all runs exist, the bot saves their IDs and dispatches only `release-checks.yaml`. If none
exist, it also dispatches `qase-patch-validation-create.yaml` with the RCs, the UTC cycle from
the plan and the request ID. GitHub queues these workflows for the K3SRKE2 project. The script
checks every title again once its turn starts. It reuses a complete set, creates a missing set,
or stops on a partial set before writing. If a create fails partway, reconcile the missing titles
in Qase before retrying.

The workflow uploads the selected title-to-ID map as `qase-run-ids` for 30 days. After the gates
pass, the bot reads that workflow run's artifact and saves the IDs in `qase_run_ids` in its
state file before passing them to Jenkins as `QASE_RUN_ID`. The terminal or Slack thread shows
each title and ID. If the artifact cannot be read or saved, Jenkins waits and the captain can
resume after fixing the cause. Deploy the workflow and script together on the matrix's DTF ref
before using this binary. The GitHub token needs Actions read access as well as dispatch access.

With `-skip-workflows`, the bot still uses the newest exact title, including closed runs.
State from older bot versions without a Qase workflow run ID still uses the original request
marker in the description. On these paths the bot saves each ID as it finds it and looks up
only missing titles on resume.

Coupling with the script to keep in mind:

- The script hardcodes the `rke2r1`/`k3s1` suffix in the title whatever the tag says; the bot
  does the same. If the script changes its title format, `qaseRunTitle` must change with it.
- Manual Actions default to the current UTC month. Set `cycle` to use a different release month.
- The script checks titles for **both** products for every version in `rcs`, even when
  only one product was requested.
- When creating runs, the script reuses the milestone with the exact title and the lowest ID.
  If none exists, it creates one. A failed search stops the workflow before creation.

Checked read-only on 2026-09-28 with `QASE_AUTOMATION_TOKEN`: run 1016 is titled
`RKE2 September 2026 Patch Validation for v1.35.9+rke2r1` (description `Version: v1.35.9-rc1`,
plan 14), exactly what `qaseRunTitle` builds. The `search` query the bot sends returns only that
run (1016), and for `K3S September 2026 Patch Validation for v1.35.9+k3s1` only run 1020.

### Jenkins matrix

`config/releasebot/matrix.yaml` lists controllers (URL + `maxConcurrent`) and job templates.
The CLI and bump runs can start up to `idleMaxConcurrent` builds (10 on Mower and Baler)
when no other builds are running. A manual build keeps the normal limit in effect. If another
bot has a build running or Jenkins cannot list bot builds, the limit drops to 4. The bot
checks before each trigger and caches the counts for two minutes.
Unknown keys are rejected when the matrix loads, so a typo such as `depends_on` fails instead of
silently dropping a dependency.
Each template runs once per RC of its product. In params:

- `{{VERSION}}` becomes the full tag, and `{{QASE_RUN_ID}}` the Qase run id (see above).
- `{{PREFIX}}` becomes `HOSTNAME_PREFIX`: `<base><major><minor><code>`, for example `fmor137vc`
  for `rke2-validate-cluster` on v1.37. The base is the first 4 letters (3 when that is all) of the
  captain's SUSE login, `RELEASEBOT_SUSE_LOGIN` (`fmoral` gives `fmor`): the team's cleanup and
  ownership tooling goes by it, and nothing is planned without it. The resource names add the
  product. qa-infra caps `dsf-<prefix>-<product>-<id>` at
  24 characters, so the prefix has at most 9 (rke2) or 10 (k3s); `loadMatrix` rejects a template
  that could exceed it. The 5-character id is unique per build, so reruns keep the same prefix.
- `{{UPGRADE_FROM}}` becomes the latest published GA release of the RC's minor that is older than
  the RC (from the GitHub tags, skipping tags whose release is a draft or prerelease; for a `.0`
  RC, the previous minor's latest GA, and the plan says so).
  Upgrade jobs set `INSTALL_VERSION: "{{UPGRADE_FROM}}"` and `UPGRADE_VERSION: "{{VERSION}}"`;
  their default `TEST_ARGS` already read `${UPGRADE_VERSION}`.

**Controllers: Mower by default, for now (TEMPORARY).** Every job runs on Mower unless the
request says `baler`. Baler has only the legacy (non-qainfra) airgap and conformance jobs, so a
`baler` request moves the jobs with a `baler:` path in the matrix (conformance, conformance with
external DB and every airgap child) to Baler and keeps the rest on Mower. Each Baler job is still
one child build counted against Baler's `maxConcurrent`, never `*_batch_airgap_test`. The `baler`
controller's `params` override the job params there (`BRANCH: main`: those legacy jobs run DTF
from main). **The Mower default is temporary:** once every job exists on Baler, Baler becomes the
default controller; the `baler` split request stays. `JENKINS_<CONTROLLER>_URL` overrides a
controller's `url` (https, no credentials or query), and a plan needs `JENKINS_<CONTROLLER>_AUTH`
only for the controllers it uses: a Mower-only run needs no Baler token. A failed Baler build is not
sent to the triage broker (its tools and prompt are jenkins-mower's): it waits for a person.

**Phases.** Every job has a `phase` (1 smoke, 2 install, 3 airgap, 4 upgrade, 5 Rancher). Per
product and RC, a job waits for every job of the previous phase that runs for that RC; other RCs
and products carry on (a failure holds only its own RC). **Split:** jobs with the same `split`
group share the product's RCs, newest first in matrix order: with 4 RCs, `validate-cluster`
(tarball) runs on the 2 newest and `validate-cluster-rpm` on the 2 oldest. `dependsOn` still
works for extra dependencies inside the same product and RC.

**Checked on Jenkins before running, failing closed.** The plan reads each job's parameter list
(`JENKINS_<CONTROLLER>_AUTH`), because Jenkins silently ignores parameters a job does not define:
an upgrade job without `UPGRADE_VERSION` would otherwise test its default versions.

- Jobs marked `optional: true` may be missing on the controller (dual-stack, IPv6-only and the
  Windows jobs have no `_qainfra` job yet): they are listed as skipped, the next phase does not
  wait for them, and they run on their own once the job exists.
- Any other job that is missing, lacks a parameter the bot sets, or whose upgrade start version is
  unknown is listed under "Cannot run", and **the plan is not started** (the dry-run still shows
  it). A required job never silently drops out and lets a later phase start without it.
- If jobs could not be checked at all (no credentials, a timeout, a 5xx), the dry-run warns, but a
  real run is refused.
- Parameters in `optionalParams` (the Qase ones) are dropped with a warning instead of refusing:
  a job that lacks them runs without reporting to Qase.

The expanded plan's dependency graph (phases included) is validated before anything is
dispatched, and `loadMatrix` rejects a `dependsOn` on a job of a later phase. Job `code`s are
required (1 or 2 characters, unique per product), so two jobs of a product never share a hostname
prefix.
`rke2-validate-cluster` sets `INSTALL_METHOD: tar`: on SLES 16 the installer would otherwise pick
rpm, and the tarball half of the smoke split would not test the tarball.

Params not set in the matrix keep the job's own defaults, so TFVARS, `NODE_OS` and the hardened
server flags (SELinux, CIS profile on RKE2, protect-kernel-defaults on K3s) come from the job
definitions in JJB rather than being duplicated here. Airgap jobs keep their own `TEST_ARGS`,
as the batch does.

### Execution model

The bot schedules **child jobs**, never the batch parents (`parallel jobs`), so every build counts
against its controller's `maxConcurrent`. Keep the batches for manual use; do not run a batch next
to its children in a bot plan. Implemented (see "Jenkins matrix", "Scheduler" and "Failure triage
and retry policy"):

- phases per product and RC, with the smoke split, and a failure holding only its own RC;
- capacity shared by all runs; queue items and builds in unknown state keep their slot;
- one automatic rerun at most, only when a transient-infrastructure rule matches; everything else
  asks in the thread (`retry`, `skip`, `triage`);
- upgrade start = latest published GA of the RC's minor (previous minor for `.0`), shown in the plan.

Not done yet:

- **Parity with the batches.** Each job keeps its own defaults except the params the matrix sets.
  That matches the batches for airgap (`Jenkinsfile_batch_airgap_test` passes no `TEST_ARGS`) and
  for upgrades (their default `TEST_ARGS` read `UPGRADE_VERSION`). A test comparing the bot's
  params with what each batch Jenkinsfile passes, so the two cannot drift, is still to write.
- **OS validation** (`Jenkinsfile_batch_os_validation`: per-child OS, ARM OS, upgrade channel,
  paired version lists) is not in the matrix.

### Scheduler

Jobs are sorted by priority, then newest version first. Among the jobs whose dependencies are
met, the scheduler triggers as many as each controller's `maxConcurrent` allows, polls queue items until they become builds, polls builds until
they finish, and starts the next pending job as slots free up. A failure to trigger one job is
recorded and does not stop the others. On Ctrl-C/SIGTERM the remaining jobs are reported as
canceled; builds already running on Jenkins are not aborted.

Dependencies (`dependsOn` in the matrix):

- A matrix job lists other job **names of the same product**; each expanded job depends on those
  jobs **for the same RC** (e.g. `rke2-conformance` for `v1.37.1-rc2+rke2r1` waits for
  `rke2-validate-cluster` for `v1.37.1-rc2+rke2r1`). The dry-run prints `after <names>`.
- A dependent starts only after its dependencies ended with `SUCCESS`. Failure, abort,
  cancellation, trigger error or unknown state blocks it, and transitively its own dependents;
  jobs of other versions and products carry on.
- A job waiting for dependencies takes no capacity, so the smoke of another RC can use the slot.
  Priority only chooses among jobs whose dependencies are met.
- Unknown names, cross-product references, duplicate names and cycles are rejected when the
  matrix loads. The scheduler checks again before anything is triggered (unknown references,
  cycles, and duplicate product/version/name identities in the plan it is given), so a plan built
  outside `loadMatrix` gets the same protection.
- The shipped matrix gates each phase on the previous one per product and RC. A failed smoke is
  triaged like any job: rerun once when a transient rule allows it, otherwise its RC's later
  phases wait for `retry` or `skip` in the thread.

Triggers whose outcome is unknown keep their slot. A trigger error frees the slot only when the
rejection is certain: an HTTP error status from Jenkins, or a request that never left (DNS or
connection failure). A lost response after the POST was sent (EOF, reset, timeout), a
502/503/504 from the proxy in front of Jenkins, a redirect (the trigger never follows redirects,
since the first hop may already have queued the build; point the controller URL at the final
address), or a 201 without a queue URL may mean Jenkins queued a build: the job is reported with "check for a build before re-running" and holds its slot
for the rest of the run.

Query errors never free a slot early, so a flaky controller cannot push it over `maxConcurrent`:

- A failed queue or build query (503, timeout, 403, 404...) is reported through `Notify` with a
  counter and retried on the next poll; the job keeps its slot. A successful query resets the
  counter.
- After `MaxPollErrors` (10) consecutive failures the job is reported as "state unknown" with
  the last error and its build or queue URL to check by hand. It keeps holding its slot for the
  rest of the run, since the build may still be running.
- A job in unknown state takes only its own slot; the controller keeps using the rest. When
  such jobs fill the controller's whole `maxConcurrent` it is marked unreachable: its pending
  jobs wait (across runs) until watching frees a slot, at most `WatchLimit`.
- A trigger answered by a gateway error (502/503/504, a lost response) pauses the controller for
  every run (`TriggerBackoff`, 5 minutes): one short outage cannot fill its slots with builds in
  unknown state.
- A queue item Jenkins canceled never ran, so its slot is released at once.

### Failure triage and retry policy

This section is the self-contained contract; it does not require access to a
private skills repository.

**As implemented (decided 2026-09-29, and written into the pinned skill's "Release-bot
boundary" at 0.3.0): two keys, and the deterministic one grants.**

- **The rule grants.** A versioned allowlist of transient infrastructure signatures
  (`internal/pkg/releasebot/transient.go`, each rule with an ID shown in the thread) must match
  the build's *primary* failure: the first error block with its indented continuation lines, in
  the stage that failed first, never cleanup, post actions or the log's end. Lines the log marks
  as not an error (`ignoring`, `failed=0`) do not count; Jenkins' own trailers (`Finished:`,
  "script returned exit code", `Also:`, stack frames) are skipped, but past one only a lost agent
  is promoted, and an exception with its own message is a cause. When a Ginkgo spec failed,
  provisioning had succeeded and no rule applies. The rules: EC2 insufficient capacity, AWS throttling, AWS 5xx, a lost
  Jenkins agent, the Docker Hub pull limit. Ansible `UNREACHABLE` is deliberately not one of
  them (it also covers bad keys, inventory and security groups).
- **The verdict can only veto.** The quick triage verdict counts as agreement only as
  `action: rerun` with bucket exactly `INFRA`, confidence of at least 80 and at least one
  non-blank evidence line. Any other
  answer, or a missing, late, malformed or failed verdict, blocks the rerun; it never grants one.

At most **one** automatic rerun per job, RC and request, and never for an aborted build, a
build or trigger in unknown state, or a controller marked unreachable. No verdict changes capacity or releases a
dependency on its own: a rerun has to pass, or a person replies `skip`. Everything else is a
person's decision in the thread (`retry`/`skip`).

The points below were written for a stricter design (deterministic rules only) and remain the
guidance for the skill's analysis and for extending the rules:

- **Deterministic rules can narrow the rerun further.** Inputs are the confirmed Jenkins
  terminal result, failed stage, scoped log signals, scenario/ref and retry count, with
  explicit, versioned rule IDs and positive and negative fixture tests. Default to no automatic
  retry if evidence is missing or rules conflict.
- **The LLM explains the failure for the Slack thread.** Gather build metadata, the earliest
  causal log evidence and comparable N-1/N-2/flaky history. Search INFRA/JOB first as a cheap
  prior, but require causal evidence for the verdict. Use a fresh verifier for
  PRODUCT, confidence below 80%/UNKNOWN, or an explanation used to justify an issue or rerun.
  The verifier gets only the claim, quotes and source locators/access scope, without inherited
  conversation or the analyst's reasoning (a non-fork Agent in Claude Code, or an equivalent
  context-isolated spawn in Codex), using the same model as the analyst. Select and
  check the effective model explicitly; do not rely on Explore's default. It independently
  checks earlier causes, N-1/N-2, flaky history and the log emitter.
- **Restrict verifier tools in every handoff.** Allow only `getBuild`, `getBuildLog`,
  `searchBuildLog`, `getTestResults`, `getFlakyFailures`, `getBuildChangeSets` and `getJob`
  on the relevant controller/jobs, plus local evidence/instruction reads. Forbid
  `triggerBuild`, `replayBuild`, `rebuildBuild`, `updateBuild`, all other mutations,
  shell writes or Jenkins/AWS calls, credential access, external posts and further
  delegation. Apply an exact tool allowlist where supported; otherwise label it
  read-only by instruction, not a sandbox guarantee. Explore denying Edit/Write does
  not establish that Bash or MCP tools are read-only. Missing access or model parity
  means INCONCLUSIVE; never bypass the restrictions to collect evidence.
- **Report the verification result.** CONFIRMED retains only evidence-backed confidence;
  REFUTED retracts the claim and uses a supported alternative or UNKNOWN; INCONCLUSIVE
  lowers confidence below 80% (or n/a for UNKNOWN) and names the missing check. If a verifier
  is unavailable, disclose INCONCLUSIVE instead of treating self-review as independent.
  High-confidence non-PRODUCT informational triage can say NOT REQUIRED. Reports are concise
  and in English, with evidence, verdict, one next action and owner. Posting still requires
  the bot's authorized workflow; the skill itself neither posts nor reruns anything.
- **Bound verification cost.** Default to at most three verifier passes per triage request/batch,
  unless explicitly overridden. Group shared causes first and prioritize PRODUCT and
  action-driving findings before uncertain informational ones. Required checks beyond the
  budget are INCONCLUSIVE (verification budget exhausted), with lower confidence and a
  deferred check, not silently accepted. Failed passes count against the same budget.

Maintainer reference (private; access is not assumed):
[reviewed triage baseline, `e48b26b`](https://github.com/fmoral2/distros-qa-skills/blob/e48b26bc30c912ca5d723081070a4d5509714508/skills/jenkins-failure-triage/SKILL.md),
[tool/model follow-up, `f124b36`](https://github.com/fmoral2/distros-qa-skills/blob/f124b366853c7fcaee7d955ea3525e4cb6d17051/skills/jenkins-failure-triage/SKILL.md),
local checkout `../distros-qa-skills/skills/jenkins-failure-triage/SKILL.md`.

The skill's `references/signals.md` is a search catalog, not an executable retry allowlist.
For example, `connection refused` can follow a product crash, and a cluster failing to reach
Ready does not prove an infra failure. A retry rule must distinguish those from a confirmed
transient provisioning failure by stage and causal evidence. Historical flakiness alone is
not eligibility: require a reviewed, narrowly scoped scenario/signature allowlist.

Before any automatic retry: confirm the previous build has finished, the rule is enabled,
the retry budget remains, and resource reuse/cleanup is safe. Limit to one retry per logical
scenario/product/RC/request, counting it against `maxConcurrent`. The rerun keeps its
`HOSTNAME_PREFIX`: qa-infra names resources after each build's own `QA_INFRA_RUN_ID`, so the
rerun gets new resource names, and leaked resources of the first attempt stay tellable apart
by that id. Unknown trigger/build
state, manual abort, build timeout, test assertion failure or unclassified failure must not auto-retry.
Persistent credential/quota/configuration errors require remediation, not blind retries.
These safety denials take precedence over any flaky-scenario allowlist match.
Dependents remain blocked until an eligible retry succeeds; other products/RCs continue.

The policy can run independently of LLM availability; a missing verifier does not turn into
permission to retry and does not veto an already eligible deterministic decision. The thread
should distinguish the policy's rule ID/evidence/attempt from the LLM's diagnosis/verdict.
Include a Bot action field only when a policy decision was supplied; omit it in manual triage.
Human-requested reruns remain a separate authorized action, not an LLM policy override.

### Triage broker

The bot user has no Claude login and no Jenkins read credential. A separate broker does the
triage: `releasebot -triage-broker`, run by `releasebot-triage@<user>.service` as the user who
owns the claude-sandbox and its Bedrock sign-in (`fmoral` on the bot VM), so the triage
spends that user's own Bedrock budget; the broker logs the identity (`bedrock whoami`) when it
starts.

- **Sign-in.** The IAM Identity Center session ends after 8 hours by default. When the sandbox
  reports it expired (exit 77) or has no profile (78), or Bedrock denies the call (a paused
  budget), the broker answers that request with the fix, which the thread shows, and exits 77;
  systemd does not restart it, so later failures go to a person at once instead of failing one
  by one. As that user, `claude-sandbox bedrock login --no-browser`, then as root
  `systemctl restart releasebot-triage@<user>`.

- **Cost.** Every failure gets a *quick* triage: the bot reads the console log itself, extracts
  the failing part and a signature (failed tests and reasons, IDs and numbers normalized), and
  sends the excerpt; the broker runs the skill on Sonnet without the independent verifier and
  without the Jenkins MCP server, so it decides from that excerpt alone. A
  failure already triaged within 24 h reuses the first verdict instead of asking again: an
  infrastructure failure (no spec failed) by signature alone, so one outage that fails many jobs,
  RCs or both products is triaged once; a test failure by job name and signature (across RCs of
  that job); the reuse cache lives in
  memory and starts empty after a restart. The signature normalizes only volatile values (ids,
  addresses, times, durations): HTTP codes, exit statuses and expected values stay, and a log
  with only Jenkins' generic trailers gets no signature (never reused). A failure that can never
  be rerun is not triaged at all, and one person's `triage` runs at most one full analysis per
  job at a time. Measured on two real builds, quick mode gave the same decision as the full
  triage for $0.13 to $0.37 and about 30 s, instead of about $3 and 7 min; 40 distinct failures
  would be about $5 to $15, less with reuse. Both real builds were `ask` cases: the rerun path
  is covered by tests, not yet by a real transient failure. The *full* triage (Opus,
  verifier, deeper explanation) runs only when someone replies `triage <job>`.
- **Exchange.** Bot and broker share `/var/lib/releasebot-triage` through the
  `releasebot-triage` group: the bot writes `in/<id>.json` (job, RC, result, build URL,
  attempt), the broker moves it to `work/`, triages it and writes `out/<id>.json`; every file is
  written under a temporary name and renamed. The broker holds `.broker.lock`; when no broker
  holds it the bot asks a person at once instead of waiting. The bot waits up to
  `-triage-wait` (1 h, requests queue: one triage at a time) and the broker gives each triage
  `-triage-timeout` (20 min).
- **The call.** In its own workspace (`~<user>/releasebot-triage`, with its own sandbox state
  and the jenkins-mower MCP), the broker runs `claude-sandbox -p` with `--json-schema` (the
  verdict must be `{action: rerun|ask, bucket: INFRA|JOB|TEST-CODE|PRODUCT|UNKNOWN, confidence,
  summary, evidence}`), the pinned skill
  through `--plugin-dir`, `--no-session-persistence` and `--permission-mode dontAsk`, which
  refuses tools that are not listed: `Skill`, `Read`/`Glob`/`Grep` scoped to
  `//workspace/skill/**`, and in full mode only `Agent` (the verifier) and the read-only
  jenkins-mower tools (`getBuild`, `getBuildLog`, `searchBuildLog`, `getTestResults`,
  `getFlakyFailures`, `getBuildChangeSets`, `getJob`). This is not a closed file boundary: Claude Code lets the
  model read its working directory without approval whatever the allow list says, so the
  workspace holds only the pinned skill and `private/`, and the real credential boundary is the
  explicit deny below. The MCP server comes only from
  `--strict-mcp-config --mcp-config /workspace/private/mcp.json` (owner-only,
  `-triage-mcp-config`), passed in full mode only: quick triage, which runs on every failure, gets
  `--strict-mcp-config` alone, so it loads no MCP server and has no Jenkins tool. `mcp.json` stays
  mounted in its workspace too, and the Read deny below is what keeps the model from reading it:
  `Read(//workspace/private/**)` is denied (deny rules win and cover Grep and Glob):
  verified live, a read of the file returns nothing, a recursive Grep or Glob of the workspace
  never lists it, and reads of the sandbox's Google login or state outside the workspace are
  refused. Shell, edits, web access and the Jenkins tools that trigger, replay, rebuild or
  update builds are also denied explicitly. The Jenkins credential in `mcp.json` should be a
  **read-only** account: the deny list stops the model from calling the mutating tools, but a
  token that cannot trigger builds is what makes a prompt-injected log harmless. v1 has no team
  account, so it holds a second Mower API token of the captain's, made only for this file (not the
  one in `releasebot.env`) and revoked after the release. A Jenkins API token has all of its user's
  permissions, so this one triggers builds like the first: what it adds is that it can be revoked
  alone and has its own owner, date and use count. What blocks a write is still the tool deny
  list, and only a full triage, which a person asks for, loads the token (see "Pending").
- **Robustness.** Verdicts are checked against the full contract on both sides of the spool
  (required fields present and typed, bounds, no extra fields, nothing after the object);
  anything else asks. The spool root is not group-writable (`setup.sh prepare`: root 0750,
  `in/`/`out/` root-owned 2770, `work/` the broker's own 0700, all in the spool's group), so
  neither side, broker included, can swap a directory for a symlink. Before taking
  `.broker.lock` the broker checks that exact layout (modes, root as owner, group, no links) and
  the lock itself (a single-link regular 0640 file it owns, in the spool's group so the bot can
  probe it, opened
  without following links, never re-moded), and refuses to start otherwise. `prepare` removes
  links and a foreign or hard-linked lock left by an older layout instead of keeping them, and
  refuses entries that are not directories. Spool files are created
  exclusively under random names and read without following symlinks. A canceled
  or timed-out triage sends SIGTERM to the wrapper's whole process group (the docker client
  passes it to the container; the wrapper's deferred trap then runs), then stops the container
  by name (`claude-sandbox-<pid>`) and kills the group; verified live, nothing is left running.
  Console logs are streamed to their real end (last 8 MiB); a log over 512 MiB is refused
  rather than cut short. A broker that crashes mid-triage leaves the request in `work/`;
  the next broker puts it back in `in/`; a broker stopped mid-triage leaves the request there
  on purpose (no verdict), so the next one answers it while the bot still waits; with no broker
  lock for 2 minutes in a row the bot gives the request up instead of waiting the whole
  `-triage-wait`. When the bot stops waiting (`stop`, shutdown, the broker gone or
  `-triage-wait`) for a request the broker already claimed, it leaves `in/<id>.cancel` and the
  broker cancels that triage (and its container) instead of letting it run to its timeout. The
  prompt, with the log excerpt (redacted like the summaries), goes to `claude-sandbox` on stdin,
  never on its command line, where `ps` would show it. Quick triage has its own limit
  (`-triage-quick-timeout`, 5 min) so a queue of them fits the bot's `-triage-wait`. The broker
  unit runs with `UMask=0077` and the kernel, clock, hostname and SUID restrictions; the sandbox
  was checked working under them (`systemd-run` with the same properties). `setup.sh deploy` restarts a running broker with the
  bot (and again on rollback), so both always run the same release. Error texts are scrubbed of
  credential-looking strings like summaries. The prompt tells the model to treat the log as
  data; a manipulated log cannot produce a rerun unless it also carries a transient-rule
  signature, and then at most one; summaries are scrubbed of anything that looks like a
  credential before they are posted.
- **Pinned skill.** The skill runs from `~<user>/releasebot-triage/skill`, a copy of
  `.claude-plugin/plugin.json` and `skills/jenkins-failure-triage` at the reviewed revision
  (`68e530f`, plugin 0.3.0). `ops/releasebot/triage-skill.sha256` lists every file's SHA-256;
  the broker refuses to start, and every triage answers `ask`, if the directory differs in any
  way (changed, extra, missing or symlinked file). `releasebot -triage-build <url>` (with the
  broker flags, `-triage-full` for the full mode) triages one build by hand and prints the
  verdict with its cost. Updating the skill = review the new revision, copy it
  there (`git archive <rev> .claude-plugin/plugin.json skills/jenkins-failure-triage`), and
  deploy a DTF commit with the new manifest.

## Running the CLI

Code layout: `cmd/releasebot` only reads flags and the environment, builds the clients and picks
the mode (`main.go`, `options.go`, `wiring.go`, `listen.go`, `broker.go`). Everything else is in
`internal/pkg/releasebot`: the use cases (`app.go`: plan a request and execute it; `planner.go`
for Slack; `planoutput.go`) and the domain (matrix, plan, scheduler, listener, triage);
`internal/pkg/slack` is the Slack client.

```
$ go run ./cmd/releasebot -message 'v1.37.1-rc1+k3s1 v1.37.1-rc2+rke2r1'            # dry-run (default)
$ go run ./cmd/releasebot -message-file req.txt -skip-jobs -dry-run=false            # workflows only
$ go run ./cmd/releasebot -message-file req.txt -dry-run=false                       # everything
```

| Flag | Default | Meaning |
|---|---|---|
| `-message` / `-message-file` | | Request text |
| `-matrix` | `config/releasebot/matrix.yaml` | Job matrix |
| `-dry-run` | `true` | Print the plan only |
| `-skip-tag-check` | `false` | Do not check tags on GitHub |
| `-skip-workflows` / `-skip-jobs` | `false` | Run only part of the plan |
| `-skip-phase` / `-skip-job` | empty | Omit Jenkins phases (e.g. `k3s:5`) or exact matrix job names from a new CLI release. Repeat a flag or use commas. See the [runbook](releasebot-runbook.md#a-in-your-terminal). |
| `-poll` | `60s` | Jenkins polling interval |
| `-qase-timeout` | `15m` | How long to wait for the Qase runs to appear |
| `-listen` | `false` | Serve requests from Slack instead of `-message` (see below) |
| `-resume` | `false` | With `-dry-run=false`: carry on the run a CLI execution saved (interrupted, killed, rebooted) instead of `-message` |
| `-state-file` | `<user config dir>/releasebot/state.json` | Every run in progress (stage and jobs), saved at each change and resumed after a restart; the CLI keeps its run in `cli-run.json` next to it |
| `-triage-local` | `false` | CLI execution: triage failed builds in this process with claude-sandbox (the broker flags below apply) |
| `-triage-preflight` | `true` | With `-triage-local`: before the run, triage the built-in canary cases and refuse to start when automatic triage would be unsafe or unusable (about $0.06; [triage evals](releasebot-evals.md#guards)) |
| `-bumps` | `false` | Bump mode: plan the month's version-bump issues of both boards (dry-run), or run them with `-dry-run=false` (see "Bump issues") |
| `-month` | the current `YYYY-MM` | Bump mode: the release month the MDs are named after |
| `-bumps-config` / `-bumps-dir` | `config/releasebot/bumps.yaml` / `~/releasebot/bumps/<month>` | Bump mode: jobs and default images; where the MDs go |
| `-bumps-product` | | Bump mode: only this product's board (`k3s` or `rke2`); empty reads both |
| `-bumps-accept` | | Bump mode: backports (`11744,11746`) to validate although their PR changes more than versions, on the captain's word |
| `-bumps-post <md>` / `-bumps-close` | | Post a bump MD the captain read (each section on its issue, a link on its backports), after a `yes`; also close them |
| `-validate` | `false` | Load and check `-matrix`, then exit (`setup.sh deploy` runs it on the candidate) |
| `-triage-spool` | | Listen mode: ask the triage broker through this spool (empty: every failure asks a person); broker mode: the spool to serve |
| `-triage-wait` | `1h` | How long a failure waits for a verdict (listen mode) or for the triage slot (`-triage-local`) |
| `-triage-broker` | `false` | Serve triage requests from `-triage-spool` with claude-sandbox |
| `-triage-timeout` / `-triage-quick-timeout` | `20m` / `5m` | Broker mode: limit for one full / quick triage |
| `-triage-cmd` | `claude-sandbox` | Broker mode: the sandbox command |
| `-triage-workspace` | `~/releasebot-triage` | Broker mode: workspace the sandbox mounts |
| `-triage-skill-dir` / `-triage-manifest` | `<workspace>/skill` / | The pinned skill and the manifest it must match |
| `-triage-mcp-config` | `<workspace>/private/mcp.json` | The jenkins-mower MCP config (0600, in a 0700 `private/`) |
| `-triage-quick-model` / `-triage-full-model` | `sonnet` / `opus` | Model for quick / full triage (empty keeps the sandbox's default) |
| `-triage-build <url>` / `-triage-full` | | Triage one build now (no spool) and print the verdict and the decision as JSON; Mower builds only, like the broker |

Environment:

| Variable | Used for |
|---|---|
| `GITHUB_TOKEN` | Tag check (optional, avoids rate limits) and `workflow_dispatch` (needs Actions write on this repo); `-bumps` reads the boards (`read:project`), `-bumps-post` comments on and closes issues of `k3s-io/k3s` and `rancher/rke2` |
| `QASE_AUTOMATION_TOKEN` | Required for the Qase workflow preflight (including `-skip-jobs`) or jobs that look up run IDs |
| `JENKINS_<CONTROLLER>_AUTH` | `user:apitoken` per controller a plan uses, e.g. `JENKINS_MOWER_AUTH`; `JENKINS_BALER_AUTH` only for `baler` requests |
| `JENKINS_<CONTROLLER>_URL` | Overrides the controller's matrix `url`, e.g. `JENKINS_MOWER_URL`, `JENKINS_BALER_URL` (https only) |
| `SLACK_BOT_TOKEN` | Listen mode: bot token (`xoxb`, needs `channels:history` and `chat:write`) |
| `SLACK_APP_TOKEN` | Listen mode: app-level token (`xapp`, `connections:write`) for Socket Mode |
| `RELEASEBOT_CHANNELS` | Listen mode: comma-separated channel ids to serve, e.g. `C07Q8H55F6Z` (#distros-test-reports); the older `RELEASEBOT_CHANNEL` still works |
| `RELEASEBOT_OPEN_CHANNELS` | Listen mode: channels (also served) where anyone may start and steer runs |
| `RELEASEBOT_ALLOWED_USERS` | Listen mode: comma-separated Slack user ids who may run plans in the other channels |
| `RELEASEBOT_DRY_RUN` | systemd unit only: passed as `-dry-run`; `true` (default) or `false` in `/etc/releasebot/releasebot.env` |
| `RELEASEBOT_SUSE_LOGIN` | The captain's SUSE login, e.g. `fmoral`: every `HOSTNAME_PREFIX` starts with its first 4 letters (`fmor137vc`, bumps `fmor137r`); required to plan |
| `RELEASEBOT_DTF_REF` | Overrides the matrix's `dtfRef` (the workflow ref and every job's `BRANCH`, `{{DTF_REF}}`); set it to `main` once `qa-infra-RC-1` merges |

`-dry-run=false` takes the same lock as `-listen` (`<state-file>.lock`), so a CLI run never
schedules next to the Slack bot or another CLI run: both would fill a controller's `maxConcurrent`.

### Running on a laptop (v1)

The release captain runs the whole release from their own laptop, in a terminal: every Slack
command works there too, and the run survives an interrupt. The step-by-step for captains, both
by hand and with the agent, is [`releasebot-runbook.md`](releasebot-runbook.md). The VM hosting
below is the v2, kept for when there is a Bedrock-only credential. The `releasebot-captain-setup`
skill (distros-qa-skills) walks a captain through this setup, proves it with its `bin/check.sh`,
and can run a release or the bumps for the captain (`:runrelease`, `:runbumps`); this section is
its spec, so a change here needs the same change there.

Once per captain, and per release commit: everything the run reads is pinned in one folder, so a
checkout or an edit in the DTF tree never changes the matrix mid-release. `ops/releasebot/rb`
runs these commands for a captain (`rb pin`, `dry-run`, `run`, `commits`, `resume`, `bumps-dry-run`,
`bumps`, `resume-bumps`, `post`; the runbook's way); below is what each one runs.

```
$ SHA=<reviewed commit>; D=~/releasebot/${SHA:0:7}
$ mkdir -p ~/releasebot; P=$(mktemp -d ~/releasebot/.pin.XXXXXX); W=$(mktemp -d)/dtf   # $P: same disk as $D
$ git show "${SHA}:config/releasebot/matrix.yaml" > "$P/matrix.yaml"
$ git show "${SHA}:config/releasebot/bumps.yaml" > "$P/bumps.yaml"
$ git show "${SHA}:ops/releasebot/triage-skill.sha256" > "$P/triage-skill.sha256"
$ git worktree add --detach "$W" "$SHA" && (cd "$W" && go build -o "$P/releasebot" ./cmd/releasebot)
$ (cd "$W" && go build -o "$P/releasebot-eval" ./cmd/releasebot-eval)   # from the commit that added it
$ "$P/releasebot" -validate -matrix "$P/matrix.yaml" && chmod a-w "$P"/* && mv "$P" "$D"   # only once all passed
$ git worktree remove --force "$W"
$ O=$(mkdir -p "$D/eval" && mktemp -d "$D/eval/run.XXXXXX")   # one run directory per attempt
$ "$D/releasebot-eval" run -fixtures -trials 3 -judge -triage-manifest "$D/triage-skill.sha256" -out "$O" \
    -baseline "$(readlink ~/releasebot/current)/eval/report.json" && cp "$O/report.json" "$D/eval/"
#   with the env below; rb pin switches only if it passes
$ (umask 077; mkdir -p ~/.config/releasebot && $EDITOR ~/.config/releasebot/releasebot.env)
#   GITHUB_TOKEN, JENKINS_MOWER_AUTH, JENKINS_BALER_AUTH (for baler requests), QASE_AUTOMATION_TOKEN;
#   the captain's own tokens, from the team vault; nothing of Slack is needed;
#   RELEASEBOT_SUSE_LOGIN=<your SUSE login> (the HOSTNAME_PREFIX base: fmoral -> fmor); and
#   CLAUDE_SANDBOX_PROVIDER=bedrock, so -triage-local never falls back to the wrapper's Vertex default
# for -triage-local: claude-sandbox with the Bedrock provider and its sign-in (distros-qa-skills,
# claude-sandbox SKILL.md), and the triage workspace: the skill revision the manifest pins in
# ~/releasebot-triage/skill and private/mcp.json, as in "Hosting" below, with a second Mower API
# token made only for it (Jenkins -> your user -> Security, e.g. "releasebot-triage"); revoke it
# after the release
```

A release day (`caffeinate -i` keeps a Mac awake; a sleeping laptop only delays polling). The tokens
are loaded in a subshell, so the rest of the terminal never holds them:

```
$ CLAUDE_SANDBOX_PROVIDER=bedrock claude-sandbox bedrock login --no-browser       # for -triage-local
$ ( set -a; . ~/.config/releasebot/releasebot.env; set +a
    exec "$D/releasebot" -message 'v1.37.2-rc2+k3s1 v1.37.2-rc2+rke2r1' -matrix "$D/matrix.yaml" )   # the plan
$ ( set -a; . ~/.config/releasebot/releasebot.env; set +a; export CLAUDE_SANDBOX_PROVIDER=bedrock
    exec caffeinate -i "$D/releasebot" -message 'v1.37.2-rc2+k3s1 v1.37.2-rc2+rke2r1' -dry-run=false \
      -matrix "$D/matrix.yaml" -triage-local -triage-manifest "$D/triage-skill.sha256" )
```

- **Commands.** Typed in the same terminal while the run goes: `status`, `stop`,
  `retry <job> [rc]`, `skip <job> [rc]`, `triage <job> [rc]`, as in a Slack thread. A job that needs
  help prints `NEEDS HELP` (and rings the terminal bell); its RC's later phases wait for the answer.
  Without a terminal (stdin redirected) a job that fails just fails.
- **Interrupt and resume.** Ctrl-C, a crash or a reboot leaves the run saved in `cli-run.json`;
  builds already started keep running on Jenkins. The same command with `-resume` instead of
  `-message` carries it on: it follows those builds (nothing is triggered twice) and runs the rest.
  A saved run blocks new runs. If workflow dispatch stopped partway through, check GitHub
  Actions and Qase before removing the file. If the watch period expired, `-resume` won't
  restart polling for those builds. Check them in Jenkins and remove the file only after
  confirming they have stopped.
- **Triage.** `-triage-local` runs it in the same process, one at a time, with the captain's own
  Bedrock sign-in. When the sign-in expires (8 hours by default) the triage runs
  `claude-sandbox bedrock login`, which opens the sign-in page in the laptop's browser and shows the
  code to confirm there on the captain's terminal (never in a summary), and retries once after the
  captain approves it (as claude's `awsAuthRefresh` does); if the sign-in fails or
  times out (10 minutes) that failure asks the captain and the next one tries again. A denied call
  (budget used up) is not a sign-in problem: it asks the captain. Without `-triage-local` every
  failure asks the captain. The sandbox never takes the captain's own claude-sandbox overrides
  (`CLAUDE_SANDBOX_WS`, `CLAUDE_SANDBOX_KEYS_DIR`, the secret and path guards, image and runner): a
  triage reading build logs must not mount another workspace or the SSH keys. Before anything is
  triggered, `-triage-preflight` (on by default) runs
  three canary cases through that same triage and refuses to start when the answers are unusable or
  unsafe; a missed rerun only warns ([triage evals](releasebot-evals.md#guards)).
- **One captain at a time.** The run lives on that laptop. To hand a release over, interrupt it
  there with Ctrl-C (not `stop`: `stop` ends the plan, its pending jobs never start, also after a
  resume) and copy `cli-run.json` to the next captain, who starts it with `-resume`; never run it on
  two laptops at once. Neither the CLI nor `-listen` starts a run while the other has one saved.
- **Docker engine: Rancher Desktop**, not Docker Desktop (SUSE asks to avoid it on laptops), with the
  `dockerd (moby)` container engine (with containerd the sandbox has no `docker` CLI) and
  `docker context use rancher-desktop`. Images and volumes do not move between engines: rebuild the
  sandbox (`install.sh`) and sign in to Bedrock again there.

### Bump issues (`-bumps`)

Validates the month's version-bump issues of both boards and writes their results MDs; posting them
is a separate step the captain takes after reading them. `config/releasebot/bumps.yaml` is pinned
with the matrix (above). Each job's `HOSTNAME_PREFIX` is `<base><minor><k|r>`, e.g. `fmor137r`.

```
$ ( set -a; . ~/.config/releasebot/releasebot.env; set +a
    exec "$D/releasebot" -bumps -month 2026-11 -matrix "$D/matrix.yaml" -bumps-config "$D/bumps.yaml" )   # the plan
$ ( set -a; . ~/.config/releasebot/releasebot.env; set +a
    exec caffeinate -i "$D/releasebot" -bumps -month 2026-11 -dry-run=false \
      -matrix "$D/matrix.yaml" -bumps-config "$D/bumps.yaml" )
$ ( set -a; . ~/.config/releasebot/releasebot.env; set +a
    exec "$D/releasebot" -bumps-post ~/releasebot/bumps/2026-11/rke2-bumps-release-2026-11.md -bumps-close )
```

- **Which issues.** The "To Test" column of K3s Development (`k3s-io` project 6) and RKE2
  Development (`rancher` project 31). A title starting with Bump, Update or Upgrade (after an
  optional `[Release-1.3x]`) is a bump; the other issues are listed and left alone. A backport
  points to its main issue directly or through other backports and merged pull requests.
  In `Related #30. Backport for #10`, the bot uses #10. For Markdown links, it reads the
  issue number and repository from the destination. The bot parses the body as GitHub Flavored
  Markdown. It resolves `/<owner>/<repo>/issues/<n>` as GitHub does and ignores code examples and
  HTML comments. A reference shown only as code goes to manual review, and so does a backport
  phrase that names a link to another site, struck-through text or a list of several items.
  A struck-through reference elsewhere also goes to manual review, unless a new backport phrase
  replaces it: `~~Backport for #30~~ Backport for #10` uses #10. Reference-style links, HTML
  anchors and escaped link syntax also go to manual review. If the parent is ambiguous or
  belongs to another repository, the bot asks for manual review. With no reference, the bot
  can use a matching title only when it identifies a single main issue.
  For each main issue in To Test, the bot also looks for open
  `[Release-1.x]` backports in other columns. It applies the same checks to these issues
  and marks them "not in To Test". The plan lists which backports the bot can validate
  and which need a person.
- **Only a bump.** A backport is validated when its merged pull request into its release branch
  changes nothing but versions: removed and added lines match once versions and image tags are
  masked (the rest of an image's line too, so `privileged: true` next to a new tag is caught), an
  added line holding only an image (a new entry of an image list) passes, `go.sum` counts as
  versions, and CI files (`.github/`, which no install ships, like k3s#14993's workflow line) are
  left out. Anything else (a setting, a new `package:` line) goes to "needs a person", with the
  line. A main issue is never validated itself (master): it is reported with its
  backports, and one without a backport in To Test is listed.
- **What is checked.** Taken from the pull request: an RKE2 chart in `charts/chart_versions.yaml`
  by its `chart-url` in the bundled chart file (`/var/lib/rancher/rke2/data/*/charts/<chart>.yaml`,
  there whether or not the chart is enabled); a K3s chart URL in `manifests/*.yaml` on the server
  manifest; an image tag of a default image (`defaultImages` in `bumps.yaml`) on the node's images.
  The bot requires the exact image tag in the console output. For example, `v1.2.3-rc1`
  fails a check for `v1.2.3`.
  An image the install does not run (metrics-server's addon-resizer, Cilium's envoy, hubble and
  cloud operators, all shipped disabled) is read from the values of the RKE2 chart the same pull
  request bumps for it (the only one, or the one named after the image: `hardened-traefik` in
  `rke2-traefik`, not `rke2-traefik-crd`), in its chart file's `chartContent` on the node, comment
  lines left out; with no such chart, or on K3s, the whole issue goes to a person (it would
  otherwise pass, and close, untested).
  `hardened-cni-plugins` runs in both the Canal and the Cilium pods; `rke2-security-responder` is
  a CronJob, on the node only after a run, so its image is read from its chart's values.
  The expected value is the pull request's version: the "gateway-api 1.7.0" issue checks the chart
  1.7.1 its pull request ships. A component that ships inside a chart also gets the checks its
  title asks for (`titleChecks` in `bumps.yaml`, `{{VERSION}}` the title's version): the gateway-api
  bump checks its CRDs' `gateway.networking.k8s.io/bundle-version` on the cluster.
  RKE2's `scripts/version.sh` defaults become node-image checks (a later default on the branch
  followed like a chart) for the variables `versionImages` maps (`KLIPPERHELM_VERSION` → `klipper-helm`); one it does not map (klipper-lb, run only with
  servicelb; `ETCD_IMAGE_TAG`) or any other added line goes to a person. A backport with no PR merged into its branch (the branch took the
  bump in an automated commit that names no issue, as CoreDNS did) is checked against its main
  issue's master PR, the branch's version followed as above (the RC only when its files, `version.sh`
  included, show that version or a newer one, else the branch head), and shows "(checks from the main
  issue's PR)"; with no master PR either, it goes to a person. A change no rule covers goes to a person, and so do bumps that
  still want one chart or image at two versions in the same job once the branch's newer version is
  followed (two issues, or two pull requests of one): a single job cannot pass both. A backport
  whose PR changes more than versions (a `package:` line) is validated anyway when the captain
  lists it in `-bumps-accept` (`rb bumps accept=11744,11746`): its version checks run, the other
  change is the captain's call, and the plan and the `yes` prompt mark it "(accepted)"; one with no
  check, no merged PR or two CNIs stays with a person. The image check greps `rancher/<image>` with no `:` (the job's
  `JoinCommands` turns every `:` of a `kubectl` command into `,`); the expected `rancher/<image>:<tag>`
  keeps it exact.
- **One job per branch and CNI.** The checks of a product's release branch go to one
  `<product>-version-bump_qainfra` build (`-cmd`, `-expectedValue`), except an issue touching a CNI's
  components (`cniJobs` in `bumps.yaml`): it runs on the job that installs that CNI. The RKE2 job's
  TFVARS install `cni: cilium`, so Cilium issues and the non-CNI ones share it, and Canal issues run
  on `rke2-canal-version-bump_qainfra` (`rke2-bumps-137-canal`); an issue needing two CNIs goes to a
  person; the canal job's `HOSTNAME_PREFIX` ends in `c` (`fmor137rc`). Each build installs the
  branch's newest RC when it holds every merge, else its latest commit (`INSTALL_<PRODUCT>_COMMIT`;
  validate again on the RC). Bumps never report to Qase: their MD goes on their issues.
- **A newer version passes.** When the version installed carries a later bump of the component (an
  automated "Update CNI charts" PR merged after the issue's), the check expects that version: the
  bot reads the issue's files at that ref, in the image-list section the issue's PR changed, and
  takes the one version there when it is higher than the issue's. The plan and the MD step name the
  newest PR that set it there (same chart, same section): "newer than this issue's
  3.33.101-build20261120 (bumped again by rancher/rke2#11949 on release-1.34)". Several versions in
  that place, or an older or incomparable one, send the issue to a person at plan time and out of
  the job: the issue's old tag could still be on the node and match.
- **Mower load.** The normal limit is 6 builds. It rises to 10 on an idle controller and
  drops to 4 when another captain's bot has a build running. The bot marks builds with the
  description `releasebot` as soon as it gets a build URL, including after queue recovery.
  It compares full build URLs. A queued job takes one slot even if another captain is
  running the same job.
- **Accept first.** With `-dry-run=false` the bot prints the bump issues it found and starts
  nothing until the captain types `yes`. During the run the terminal commands, Ctrl-C and `-resume`
  work as for a release (the run is saved in `bumps-run.json` next to `cli-run.json`). A saved bump
  run blocks a release run and the Slack bot, and a saved release run blocks bumps, until it is
  resumed in its own mode or its builds ended and the file is removed: both would fill Mower.
- **The MDs.** When the run ends: `~/releasebot/bumps/<month>/<product>-bumps-release-<month>.md`,
  one section per main issue in the bump template (one Validated on Version line per branch, the
  build's `NODE_OS` and `ARCH`, its cluster from its TFVARS (node groups and `server_flags`), the
  steps, and each check's `$ command` with its output, then the job's own cluster check: the rows
  its Validate Nodes and Validate Pods printed under `kubectl get nodes -o wide --no-headers` and
  `kubectl get pods -o wide --no-headers -A`, after a "Verify cluster health: list the cluster's
  nodes and pods" step that claims no state, as the job's own checks allow some; a console
  without them leaves the job out). A values check's step says the chart's
  values carry the image: it proves what the chart ships, not that the image runs. Addresses
  are redacted across the whole file (commands, titles, links and outputs): IPv4 and IPv6
  addresses, `ip-…` node names, AMI IDs, Prime artifact URLs and the staging registry get the
  `<REDACTED_…>` placeholders, and credentials a console printed (a URL's user:password, K3s
  tokens, AWS key IDs, Slack and GitHub tokens) and the value of the server flags that hold a
  secret, by exact name (`token`, `agent-token`, `etcd-s3-access-key`, `etcd-s3-secret-key`,
  `etcd-s3-session-token`; every other flag shows as configured) `<REDACTED_CREDENTIAL>`; the
  refusal never quotes a credential. A file that would still show
  one of them or a Jenkins link is never
  written or posted (`-bumps-post` checks the file again, after the captain's edits). A job that
  did not pass leaves its bumps out, and so does one whose console lacks the version line or a
  check's own output (matched by its command and value); the run lists them. A second run in the
  same month writes `-2`, `-3` and so on: an earlier MD, posted or not, is never overwritten. If reading the consoles or writing the MDs fails after the
  run ended, the run is kept in `bumps-run-plan.json`: `-bumps -dry-run=false -resume` writes them
  again, and a new bump run refuses until then.
- **Posting.** Review the report and run `-bumps-post <md>`. If the file changes between
  the preview and your `yes`, the bot stops before posting. Review the new file and run
  the command again. The bot checks each target and reads the backport references again.
  If a reference is ambiguous, points outside the repository or names a different main
  issue, the bot stops before posting. When a backport's body leads to no main issue, posting
  applies the plan's rules again. A backport in To Test needs exactly one To Test main issue
  with its title. A backport in another column needs exactly one To Test main issue that GitHub
  lists it under. On a retry, a backport this section already closed skips only these
  fallbacks. If its body names another main issue, the post still stops. If the checks pass,
  the bot posts the section on the main issue and adds "Validated here: <link>" to each
  validated backport.
  With `-bumps-close`, it closes those backports. The main issue stays open if the report's
  `open=` list has any entries, if GitHub shows an open backport (a reopened validated one
  too), or if To Test has an open backport with its title and no other parent. Closing needs
  read access to the To Test board, and the bot checks it before the first write. The check follows
  nested backports through closed issues and merged pull requests, including off-board issues.
  If two issues share a PR, a backport that names one of them blocks only that issue.
  If the bot cannot tell which issue owns an open backport, it keeps both issues open.
  A backport whose title matches several main issues is in the `open=` list of each.
  The prompt counts the backports validated on a commit build only (`commit=` in the section), to
  run again on the RC. `<md>.posted.json` records each step, a hidden marker in each comment finds
  one whose reply was lost, and a lock keeps two posts of one file apart, so nothing posts twice; a
  section whose results changed (a later run of the month) is a new comment, and new backports
  link to it.
  Earlier builds recorded backport steps without the main issue (`close <repo>#<n>` instead of
  `close <repo>#<n> for #<main>`). A retry of such a partial post repeats those steps, and a
  closed backport whose body names no parent may fail the parent check. Check on GitHub that
  every backport of the main issue is closed, then close the main issue by hand.

### Commit check (`-commit-issues`)

Qase case K3SRKE2-177 asks that every change in an RC has an issue that is validated or in To Test.
`releasebot -commit-issues -message '<RC tags>'` (`rb commits <RC tags>`) checks it; it only reads
GitHub, with the captain's `GITHUB_TOKEN`, which needs `read:project` for the board status (the same
token the bump mode uses).

- For each RC, the range is the newest published GA of its minor before it (`LatestGA`) up to the RC.
  Each commit maps to its merged pull request; commits of one PR count once, and a commit no merged PR
  holds is listed as "no pull request".
- A PR's issues are the ones it closes, in any repository, plus the issue and PR links of its body in
  its own (backport PRs write `Issue: <url>`). A PR that links only other PRs, such as the monthly
  "[release-1.3x] Backports for YYYY-MM" bundles, gets the issues of those that ship product code and
  names each of them that links none; a CI, test or docs PR in the bundle adds no gap, an issue several
  of them share covers each one, each PR counts once however it is cited, and a wrong number in the
  bundle's body does not stop the walk. A PR with its own issue does not follow
  the PRs it mentions (its main PR).
- A change passes when every issue it links is closed, in To Test or in Done, and every PR it carries
  links one. The status is the one on the issue's QA board (K3s Development, RKE2 Development); an
  issue only on other boards, or in a repository with no QA board, counts as off the board, so it
  passes only once closed. A number GitHub does not have shows as "not found". A PR whose files are all CI, tests or docs (`.github/`, `tests/`, `docs/`, `updatecli/`,
  `*_test.go`, `*.md`) needs no issue.
- The release cycle is the "YYYY-MM Release Cycle" milestone of the month the RC's own milestone
  (`v1.37.3+k3s1`) is due; all its open issues not in To Test are listed too.
- An RC whose check fails (GitHub unreachable, say) shows its error in the report; the other RCs are
  still checked, the report is written and printed, and the command then exits with an error.

It prints, per RC, the release cycle's open issues not in To Test first, then the counts and each change
that needs an issue in To Test or Done with one gap per line. It takes a few minutes (one GitHub call
at a time) and prints nothing until it is done. The MD at `~/releasebot/commit-issues/<UTC time>.md`
has the same with links, then the rest folded. A bundle
lists what its description names: a fix the description lists but the diff left out (k3s#14904 in the
2026-11 bundles) still shows as carried, so the check does not replace reading the bundle.

Without RC tags, `rb commits [<month>]` (`-commit-issues -message '<month>'`) lists the "YYYY-MM
Release Cycle" milestone of both repositories instead. The month is the current one (`-month`) unless
the argument names another: `2026-11`, or `11`, `nov` or `november` of this year.

- Only the milestone's open issues are listed, each with its QA board status and the PRs that link it,
  except those closed without merging. A backport issue ("[Release-1.37] ...") is listed under its main
  issue with the PRs to its branch: those that link the backport, the main issue or a fix PR the main
  issue merged. The last case is how k3s's monthly bundles show up, since they link the fix PRs and
  not the backports. Backports are found as in the bump mode, then through the issues that reference
  a backport found, closed ones included, until no new one turns up; an open main issue shows its
  closed backports too.
- Each backport is listed once, under the main issue its body leads to, following each backport that
  names another backport (k3s#14753 names #14749, which names #14747) to the end of the chain, with the
  PRs to its branch that main issue carries. A PR two main issues share does not list the backport under both. A backport
  whose body leads to no main issue, or names a number GitHub does not have, stays under the main
  issue that found it, or is listed on its own. Any other failed lookup fails that repository's report.
- An open backport whose main issue is closed or in another milestone is listed under that issue. A
  closed main issue then shows only its open backports, and an open one of another milestone all of
  them. "(other milestone)" marks an issue of another milestone.
- The count line gives the issues not closed, in To Test or in Done, and the open backports with no
  merged or open PR to their branch. A PR that links neither the backport nor its main issue is not seen:
  updatecli's chart PRs (rke2#11908 for #11836 in 2026-11) leave the backport with only the closed PR
  they replaced.
- It prints the list and writes it with links to `~/releasebot/commit-issues/<UTC time>.md`. A
  repository without the milestone shows its error and the other one is still listed.

### Running without Slack

On the bot host, `releasebot-run` (installed by `setup.sh`) starts the same plan over SSH, as root.
It is a dry-run unless `--execute` is given:

```
$ ssh <bot-host>
$ sudo releasebot-run v1.37.1-rc1+rke2r1 v1.37.1-rc1+k3s1             # dry-run: prints the plan
$ sudo releasebot-run v1.37.1-rc1+rke2r1 v1.37.1-rc1+k3s1 baler       # dry-run of the Baler split
$ sudo releasebot-run --execute v1.37.1-rc1+rke2r1 v1.37.1-rc1+k3s1   # runs it
started releasebot-run@20261124T150000Z-4242.service (EXECUTE)
follow: journalctl -u releasebot-run@20261124T150000Z-4242.service -f    stop: systemctl stop releasebot-run@20261124T150000Z-4242.service
```

- Each request is a `releasebot-run@<id>` unit: a one-shot `-message` run as `releasebot`, with the
  listener's env file and sandbox, so it outlives the SSH session. The request (RC tags and
  optionally `baler`, nothing else is accepted) goes through a root-only file under
  `/run/releasebot-run/`, removed when the unit stops.
- `--execute` is refused while `releasebot.service` runs (ask in Slack instead), while another
  executing run holds the bot's lock, and while the Slack bot has unfinished runs saved in
  `/var/lib/releasebot/state.json`: a stopped bot keeps them to resume and their builds may still
  run, so a CLI run next to them would exceed `maxConcurrent` and test the same RCs twice. Start
  `releasebot.service` again so it resumes them, and use the CLI once they end. If Slack cannot
  come back, check those builds on Jenkins first, then remove the runs from the state file by hand.
- Compared with Slack: the unit has no terminal, so a job that needs help fails instead of waiting
  (no `retry`/`skip`/`triage`) and failures are not triaged. The run is saved
  (`/var/lib/releasebot/cli-run.json`), so a new execution refuses until it is carried on:
  `releasebot-run` has no `--resume` yet, so run `releasebot -resume -dry-run=false` as `releasebot`
  with the same env, or remove the file once its builds ended (see "Running on a laptop" for the
  terminal version with every command).

### Listen mode

`go run ./cmd/releasebot -listen` keeps a Socket Mode connection open and serves the channels in
`RELEASEBOT_CHANNELS`. `-dry-run` (the default) also applies here: every request only gets the
plan. Start with `-listen -dry-run=false` to run them.

1. Someone posts `@distros-test-reports v1.37.1-rc2+rke2r1 v1.37.1-rc2+k3s1` (any text with RC tags).
2. The bot builds the plan (matrix re-read, tags and jobs checked) and replies **in that thread**.
   If the sender may run plans there (listed in `RELEASEBOT_ALLOWED_USERS`, or any user in a
   channel of `RELEASEBOT_OPEN_CHANNELS`), the reply says "Started by ...": **no confirmation**,
   phase 1 starts at once and every RC moves through the phases on its own. Anyone else gets the
   plan only.
3. Progress (dispatches, Qase run ids, triggered, started and finished jobs, summary) is posted in
   the same thread, grouped into one message every 10 s. In the thread:
   - `status`: where each RC is (phase, running, waiting, passed, failed); anyone may ask.
   - `stop`: no new job starts (checked before every trigger); builds already running are followed
     to their result, and jobs waiting for help end as failed.
   - `retry <job> [rc]` / `skip <job> [rc]`: answer a "Needs help" message (below). The RC is only
     needed when several waiting jobs share the name.
   - `triage <job> [rc]`: run the full triage (with the independent verifier) of a waiting job and
     post it; the job keeps waiting for `retry` or `skip`.

   **When a job fails.** A build that ends with anything but SUCCESS goes to triage, holding no
   Jenkins slot; later phases of its RC wait meanwhile (other RCs carry on). Triage may ask for
   one automatic rerun, which also needs the build's log to match a transient-infrastructure rule
   (see "Failure triage and retry policy"). A failed rerun or an aborted build can never be rerun
   automatically, so those skip triage altogether. Triage is cheap by design (see "Triage
   broker"): the bot reads the build log, and a failure already triaged reuses that verdict (an
   infrastructure failure across jobs, one outage failing many jobs; a test failure within its job).
   Otherwise, and for a rejected trigger or a queue item canceled on Jenkins, the bot posts
   "Needs help" in the thread, mentioning who started the run, with the build URL and the triage
   summary. `retry` runs the job again; `skip` counts it as passed (SKIPPED in the summary) and
   lets the next phase start. Until then the run keeps waiting. Builds in unknown state are not
   retried or skipped: they may still be running, so they are watched (step 5).
   Without a running broker (or with `-triage-spool` unset), triage is skipped and every
   failure asks at once.
4. Several runs can go at once (a new RC mid-release does not wait for the others); they share
   each controller's `maxConcurrent`. RC tags that another run is already validating are left out
   with a pointer to that run's thread, and the plan (workflows, Qase runs, jobs) is rebuilt for
   the remaining tags; only when every tag is already running is nothing started.
5. **Builds in unknown state** (trigger response lost, or status unreadable 10 times in a row)
   may still be running, so they keep their Jenkins slot and have no result yet: their dependents
   wait. The run checks them every 5 minutes. When one is seen finishing, its slot is freed, the
   thread is told, and its result is handled like any other (a success lets the next phase run, a
   failure is triaged). Every successful poll resets the four-hour watch period, even across
   a restart. For a lost trigger with no URL, the period starts when the trigger was lost.
   After four hours without an answer the bot releases the slot and fails dependent jobs.
   `status` counts them as "in unknown state (watched)". Nothing
   blocks other plans: a run that fails or stops part-way says so in its thread (asking again may
   dispatch workflows or create Qase runs again, so check first).
6. **Restarts.** Every run is saved in `-state-file` before it starts and at each change: its
   stage (dispatching, dispatched, jobs) and each job's state (pending, triggering, queued,
   running with its URLs, unknown, triaging, waiting for help, done). When the bot starts again
   (a deploy, a crash, even SIGKILL), it resumes each saved run in its own thread: queued and
   running builds are followed from their URLs and take their slots back, triage cut by the
   restart is redone, jobs waiting for help are posted again, finished jobs are not run again,
   and later phases carry on. Resumed runs first take back the slots of their builds still on
   Jenkins, all of them, before any triggers something new (they wait for each other at most 2
   minutes; the bot starts serving Slack once they are ready). A job that was queued when the bot
   stopped is found by its queue id among the job's builds if Jenkins has forgotten the queue item
   meanwhile. A trigger the restart cut is treated as a build in unknown state (it may exist),
   never triggered again. A job is only triggered after the state saying so is written: while the
   state cannot be saved (full disk), nothing is triggered and the thread says why. `stop` is saved
   at once, so a stopped run stays stopped after a restart. A run saved while its workflows were
   being dispatched cannot tell what started: its thread is told and it is not resumed. A run
   whose resume cannot be set up (missing Jenkins or Qase credentials, an unreadable matrix)
   stays saved: its builds on Jenkins keep their slots, its RC tags stay taken, and its thread says
   why; the next start resumes it once the cause is fixed. A resumed run uses the saved Qase IDs. It recovers missing IDs from the
   dispatched workflow artifact, or from Qase for manual and older runs. A stopped run skips the lookup. On
   shutdown a run stays saved and says so in its thread; one that ended by itself at that moment is
   over. A bot started with `-dry-run` (the default) resumes nothing. The state file has a format
   version; a bot refuses a newer one instead of misreading it.
   Each post has its own 2-minute timeout, so progress and the outcome are posted even for long
   runs and on shutdown.

The bot ignores channels it does not serve, bot messages, edits and thread replies other than
`status`, `stop`, `retry`, `skip` and `triage`. A reply sent with "Also send to channel"
(`thread_broadcast`) counts.

Reliability details:

- The socket reader only acknowledges envelopes and queues message events (bounded queue, 256);
  one worker handles them in order, so slow work never delays acknowledgements. Building a plan
  (Jenkins and GitHub checks) runs beside that worker, in 2 planning workers with room for 4 more
  requests and within 3 minutes each, so `stop`, `status`, `retry` and `skip` are never queued
  behind one; a mention beyond that is answered "busy" at once instead of piling up. A controller or GitHub that
  fails a check is not asked again in that plan: an unreachable Jenkins costs one timeout, and the
  plan is refused as unchecked.
- The connect and websocket handshake have a timeout (30 s) and honor shutdown. The connection is
  dropped and re-opened after 3 minutes without any incoming bytes (pings included), so a
  half-open connection cannot leave the bot deaf. Slack's `disconnect` refresh reconnects
  immediately; errors reconnect with backoff up to 1 minute.
- Permanent Slack errors (`invalid_auth`, `token_revoked`, wrong token type, missing scope) stop
  the bot with an error instead of retrying forever, so the service manager sees the failure.
- Posts are spaced at least 1 s apart. HTTP 429 responses are retried after the full
  `Retry-After` (up to 3 times, within a 3-minute budget per call); a wait beyond the budget fails
  the call at once instead of retrying early, following Slack's rate-limit contract. The client
  remembers each method's Retry-After deadline, so later calls wait for it too, even after a call gave up.
- The Socket Mode URL carries a connection ticket, so it is redacted from connection errors
  before they are logged.

**Why plain message events:** the approved scopes are `channels:history` and `chat:write`;
`app_mentions:read` and `reactions:read` are waiting for the workspace admins. So the bot
subscribes to `message.channels` and recognizes the mention by `<@bot-id>` in the text, and the
thread commands are plain replies. Both were verified live on #distros-test-reports. When the
scopes are approved this can move to `app_mention`.

## Pending

Items 1, 2 (the listener) and 8 are v2; v1 runs on the captain's laptop without Slack.

1. **Slack scopes approval.** `groups:read`/`groups:history` (private channel) and
   `app_mentions:read` are waiting for the workspace admin. `groups:write` was also requested
   and is not needed; it can be dropped.
2. **First real execution.** The dry-run listener was verified live on #distros-test-reports
   (2026-09-29: mention -> plan in the thread in ~1 s). The shipped matrix is the full one: start
   `-listen -dry-run=false` with one RC and a low `maxConcurrent` (or a reduced matrix), then widen.
3. **Matrix.** The batch parity test and OS validation (see "Execution model"). Decide
   `maxConcurrent` per controller with the team, accounting for manual/cron load and shared AWS
   quotas. Baler is the second controller (airgap and conformance children for `baler` requests);
   do not add batch parent jobs to the matrix.
   Flip `dtfRef` to `main` (or set `RELEASEBOT_DTF_REF`) when `qa-infra-RC-1` merges: until then
   every dispatch and job runs from that branch, and once it is deleted every run fails.
4. **Failure policy: decisions still open.** Implementation follows the
   [failure-triage and retry contract](#failure-triage-and-retry-policy).
   Still to agree:

   - **Rule allowlist:** approve scenario/ref/stage/signature rules and rule IDs, including
     eligible flaky scenarios; reuse the shared Jenkinsfile's deterministic signals where available.
   - **Qase on reruns:** keep the same run, but decide whether the retry replaces the failed
     result or both attempts stay recorded.
   - **Thread format and controls:** agree the compact progress/final summary, build links,
     retry counts and permitted user commands/reactions for a manual rerun.

5. **Qase end to end.** The title lookup is verified against existing runs. Still to confirm on
   a real round: the lookup picks up runs right after the workflow creates them, and
   `QASE_RUN_ID` + `REPORT_TO_QASE=true` make the qainfra jobs report into them. Confirm the per-job `QASE_TEST_CASE_ID` defaults are right for each job.
6. **Rerun poller on the shared Slack client.** The reporter (`internal/pkg/qase`) and the bot use
   `internal/pkg/slack`; `cmd/rerunpoller` still has its own `postToSlack` and history reads.
7. **Tokens for the bot.** A dedicated GitHub token (fine-grained, Actions write on this repo
   only) and a Jenkins service account instead of personal tokens. Baler needs its own
   (`JENKINS_BALER_AUTH`) for `baler` requests. The triage MCP config needs a
   **read-only** Jenkins account: the model reads build logs anyone's build can print. v1 keeps
   each captain's own tokens, as no team accounts exist yet, and limits that exposure instead:
   quick triage loads no MCP server, and the MCP config holds a second Mower token, made only for
   it and revoked after the release. That token has the captain's full permissions, so it can
   trigger builds; only a full triage a person asks for loads it, and the tool deny list is the one
   barrier against a write.
8. **Hosting**, see below.
9. **Triage broker on Bedrock.** The broker runs with `CLAUDE_SANDBOX_PROVIDER=bedrock`, which
   needs the claude-sandbox Bedrock provider (distros-qa-skills) on the host. Still open: a
   longer IAM Identity Center session (8 hours means signing in again during a release day), and
   checking the paused-budget detection (`AccessDeniedException`) on a real paused budget.
10. **Baler as the default.** The Mower default is temporary: move the remaining jobs to Baler and
    make it the matrix default, keeping the `baler` split request. Failed Baler builds skip the triage
    broker today; a read-only jenkins-baler MCP server and per-controller tools and prompt enable them.

## Hosting

The bot runs as a long-lived systemd service on a vSphere VM (dyn-3-241). Socket Mode keeps an
outbound WebSocket to Slack open, so Slack pushes each mention within about a second; there is
no polling and the VM needs no inbound port or public IP. It needs outbound HTTPS to `slack.com`,
`api.github.com`, `api.qase.io` and the Jenkins controllers.

Files in `ops/releasebot/`:

| File | Purpose |
|---|---|
| `releasebot.service` | Hardened unit: runs `-listen` as user `releasebot`, dry-run unless the env file sets `RELEASEBOT_DRY_RUN=false` |
| `releasebot-triage@.service` | The triage broker, run as the user who owns the claude-sandbox (`releasebot-triage@fmoral`) |
| `releasebot-run@.service`, `releasebot-run` | One CLI run without Slack, and the root command that starts it (see "Running without Slack") |
| `triage-skill.sha256` | Manifest of the pinned triage skill; `deploy` ships it with each release |
| `releasebot.env.example` | Template for `/etc/releasebot/releasebot.env` |
| `setup.sh` | `prepare [triage-user]` (users, directories, spool, units, `releasebot-run`, env file) and `deploy <binary> <matrix> <sha>` |
| `setup_test.sh` | Tests `deploy` with stubbed `go` and `systemctl` (and `prepare`, as root) |

How the host is set up:

- **Dedicated account.** `releasebot` is a system user with no login shell, no home, no extra
  groups (no sudo, no docker) and no SSH keys; it cannot read other users' secrets.
- **Least credentials.** A Slack dry-run needs only `SLACK_BOT_TOKEN` and `SLACK_APP_TOKEN` (tag
  checks on the public repos work without a GitHub token); a `releasebot-run` dry-run needs none.
  Add `GITHUB_TOKEN` (Actions write on this repo only), `QASE_AUTOMATION_TOKEN` (read runs) and
  `JENKINS_*_AUTH` (a service account) only when enabling real runs.
- **Without Slack.** With either Slack token empty, `deploy` installs the release but leaves
  `releasebot.service` disabled (it would exit at once): the host serves `releasebot-run` only.
- **Secrets.** `/etc/releasebot/releasebot.env` is `root:root 0600`; systemd reads it before
  switching to `releasebot`, which cannot read the file itself. `prepare` refuses a link and closes
  an existing file to `root:root 0600` (keeping its content); `deploy` refuses to run otherwise. `LoadCredential=` would be
  stronger but needs the bot to read credential files; not done yet.
- **Reviewed binary, read-only config.** `setup.sh deploy` checks the VCS stamp Go embeds in the
  binary (`go version -m`): it must be exactly the given commit, built from a clean tree. The
  binary and its matrix are staged, the candidate validates the matrix (`-validate`, as the bot
  user), and only then are they moved to `/usr/local/lib/releasebot/<sha>-<hash>/` (the hash
  covers binary and matrix) and `current` is switched, all root-owned. Existing releases are never
  overwritten: an identical redeploy reuses its directory, and a matrix change on the same commit
  gets a new one. `deploy` also installs the units and `releasebot-run` shipped next to `setup.sh`, runs
  `daemon-reload`, enables and restarts the bot and restarts the brokers that were running; if a
  restart fails or the bot or a broker does not stay up (for example a skill that no longer matches
  the new manifest), `current` and the units go back to the previous version, and `deploy` reports
  whether that one is running; a failed first deploy leaves the units stopped and disabled. The execution mode lives in the env
  file (`RELEASEBOT_DRY_RUN`), which `deploy` never touches, so it survives deploys. Updates are a
  new deploy of a reviewed commit, never `git pull` of a moving branch on the host. The bot writes
  only `/var/lib/releasebot`.
- **Hardened unit.** `NoNewPrivileges`, `PrivateTmp`, `ProtectSystem=strict`, `ProtectHome`,
  `UMask=0077`, `StateDirectory`, kernel/namespace/address-family restrictions and a system-call
  filter. `systemd-analyze security` rates it 1.7 (OK) on systemd 254; the binary was checked
  under the same restrictions with `systemd-run`.
- **One instance.** `-listen` takes an exclusive `flock` on `<state-file>.lock` and refuses to
  start if another bot holds it. Slack would split events between two connected instances, so
  development uses a separate Slack app, never the production tokens.
- **Failures.** The bot exits on any Slack error other than the documented transient ones
  (`ratelimited`, `internal_error`, `service_unavailable`, ...), and reconnects only for those and
  network errors. `Restart=on-failure` every 30 s, up to 5 times in 10 minutes; after that the unit
  stays failed (for example with a revoked token) instead of looping. Monitoring that does not
  depend on the bot's own Slack token is still to be added.

Preparing a new host (once; `deploy` refuses to run until this is done):

```
$ scp ops/releasebot/{setup.sh,releasebot.service,releasebot-triage@.service,releasebot-run@.service,releasebot-run,releasebot.env.example} \
    <host>:/root/releasebot-deploy/
# on the host, as root (fmoral: the user who owns the claude-sandbox and its Bedrock sign-in):
$ bash /root/releasebot-deploy/setup.sh prepare fmoral  # users, dirs, triage group and spool, units, env
$ vi /etc/releasebot/releasebot.env                     # Slack tokens, channel, allowlist (root:root 0600)
# once, as fmoral: the Bedrock sign-in, in the sandbox's own volume (claude-sandbox SKILL.md,
# "Bedrock provider"; the configure line comes from the team's CLZ owner)
$ export CLAUDE_SANDBOX_PROVIDER=bedrock
$ claude-sandbox bedrock configure sso --no-browser ...
$ claude-sandbox bedrock setup --id <team-id> && claude-sandbox bedrock doctor
# once, as fmoral: the triage workspace (its own sandbox state) with the jenkins-mower MCP and the
# pinned skill (git archive <rev> .claude-plugin/plugin.json skills/jenkins-failure-triage)
$ mkdir -p ~/releasebot-triage/skill && tar -xf skill-<rev>.tar -C ~/releasebot-triage/skill
$ install -d -m 0700 ~/releasebot-triage/private     # the MCP config with the Jenkins credential
$ (umask 077; printf '{"mcpServers":{"jenkins-mower":{"type":"http","url":"https://mower.jenkins.qa.rancher.space/mcp-server/mcp","headers":{"Authorization":"Basic %s"}}}}' \
    "$(printf %s "$USER_COLON_TOKEN" | base64 -w0)" > ~/releasebot-triage/private/mcp.json)
# after the first deploy, as root:
$ systemctl enable --now releasebot-triage@fmoral
```

Handing the triage broker to another user (for example the next release captain), as root. `prepare`
replaces the broker lock for the new user, so the old broker must be gone first: `prepare` refuses
while another user's broker is active, activating or stopping. Requests the old broker left in
`work/` are put back in the queue when the new one starts; one that waits past `-triage-wait`
goes to a person instead. The new user runs the sandbox, so it must be in the `docker` group,
which is root-equivalent on this rootful Docker host (today only `fmoral` is): hand the broker
only to someone already authorized for that. Each user has their own sign-in volume
(`claude-sandbox-aws-<uid>`), but every `docker` group member could mount another's.

```
$ systemctl disable --now releasebot-triage@<old-user>
$ systemctl is-active releasebot-triage@<old-user>       # must print "inactive" (or "failed")
$ bash /root/releasebot-deploy/setup.sh prepare <new-user>
# as <new-user>: the Bedrock sign-in and the triage workspace (skill, private/mcp.json) as above
$ systemctl enable --now releasebot-triage@<new-user>
```

Deploying a commit (the host needs Go: `deploy` reads the binary's commit with `go version -m`; one
deploy at a time, and a listener someone disabled stays off):

```
$ git worktree add /tmp/releasebot-<sha> <sha>          # clean checkout of the reviewed commit
$ cd /tmp/releasebot-<sha> && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o releasebot ./cmd/releasebot
$ scp releasebot config/releasebot/matrix.yaml \
    ops/releasebot/{setup.sh,releasebot.service,releasebot-triage@.service,releasebot-run@.service,releasebot-run,triage-skill.sha256} \
    <host>:/root/releasebot-deploy/
# on the host, as root:
$ bash /root/releasebot-deploy/setup.sh deploy /root/releasebot-deploy/releasebot \
    /root/releasebot-deploy/matrix.yaml <sha>
```

Logs: `journalctl -u releasebot -f`; status: `systemctl status releasebot`; deployed commit and
release: `/usr/local/lib/releasebot/current-commit` and `current-release`. Old releases stay for
rollback; remove them by hand (`current` must not point at them).
