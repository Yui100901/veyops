#!/usr/bin/env bash
# Isolated migration rehearsal. Never connect to an existing Jenkins or Gitea.
set -euo pipefail
umask 077
cd "$(dirname "$0")/../.."

usage() {
  echo 'Usage: tools/acceptance/migration-414.sh [--live]'
  echo 'Both modes require a disposable VEYOPS_TEST_POSTGRES_URL and Chromium.'
  echo '--live also requires Java, git-lfs, VEYOPS_TEST_JENKINS_WAR and VEYOPS_TEST_GITEA.'
}
case "${1-}" in
  '') mode=core ;;
  --live) mode=live ;;
  -h|--help) usage; exit 0 ;;
  *) usage >&2; exit 2 ;;
esac
if (( $# > 1 )); then usage >&2; exit 2; fi

: "${VEYOPS_TEST_POSTGRES_URL:?Set a disposable PostgreSQL test database URL}"
: "${BROWSER_EXECUTABLE_PATH:?Set an absolute Chromium executable path}"
[[ "$BROWSER_EXECUTABLE_PATH" = /* && -x "$BROWSER_EXECUTABLE_PATH" && -f "$BROWSER_EXECUTABLE_PATH" ]] ||
  { echo 'Chromium executable unavailable' >&2; exit 2; }
for tool in go node npm git ssh python3 install tar find realpath flock; do
  command -v "$tool" >/dev/null || { echo "Missing tool: $tool" >&2; exit 2; }
done
node -e 'require("esbuild"); require(process.env.PLAYWRIGHT_MODULE || "playwright-core")'

# Pin the individual tests, including both database subtests. A package can
# pass with a stale -run filter, a missing database or a skipped prerequisite.
dual=(
  TestReleaseProtection TestDeploymentOrder TestEntryScheduling TestHistoricalPush
  TestEntryCannotInterruptRelease TestNativeTriggerAutomationGrants TestEntryParameters
  TestGraphGitCheckout TestLegacyTriggerHandoff TestCustomTemplateDrafts
  TestProjectDeploymentDraft TestBuiltinDistribution TestNativeTriggerSources
  TestFlowNoticeInbox TestFlowNoticeWindows TestAccessBoundaries TestScopedRun
  TestTeamHistory TestReleaseApprovalAPI TestGraphPathRun TestGraphTargetBatches
  TestGitSSH TestGitSubmodules TestGitLFS TestGiteaPushFilters TestEntryDeadline
  TestGraphHandoff TestRecoveryBeforeDispatchAndAfterTargetReceipt TestRunRetentionAPI
  TestGraphDependencyCache TestGraphReports TestGraphWindowsPreflight TestMigrationPilot
)
single=(
  TestEntryIsolation TestEntrySafetyFields TestEntryParameterValidation TestFlowTemplateContracts
  TestPresentStoredEntryMigration TestGraphEnvironmentFilePolicy TestTriggerArtifactParameters
  TestNativeTriggerTagPattern TestScopedArtifactAccess TestDeploymentVerification TestAgentSession
  TestGraphRetryPolicy TestGraphRetrySources TestCancelledWorkspaceProcessReleasesGroupAndHandles
  TestRunRetentionRules TestCacheBounds TestCacheIsolation TestBoundedReports TestWindowsTarget
)
if [[ "$mode" == live ]]; then
  : "${VEYOPS_TEST_JENKINS_WAR:?Set a verified local Jenkins WAR path}"
  : "${VEYOPS_TEST_GITEA:?Set a verified local Gitea executable path}"
  [[ $EUID -ne 0 && -f "$VEYOPS_TEST_JENKINS_WAR" && -r "$VEYOPS_TEST_JENKINS_WAR" &&
    -f "$VEYOPS_TEST_GITEA" && -x "$VEYOPS_TEST_GITEA" ]] ||
    { echo 'Run as a non-root user with readable Jenkins WAR and executable Gitea' >&2; exit 2; }
  command -v java >/dev/null || { echo 'Missing Java for Jenkins' >&2; exit 2; }
  command -v git-lfs >/dev/null || { echo 'Missing git-lfs for private repository upload' >&2; exit 2; }
  VEYOPS_TEST_JENKINS_WAR=$(realpath "$VEYOPS_TEST_JENKINS_WAR")
  VEYOPS_TEST_GITEA=$(realpath "$VEYOPS_TEST_GITEA")
  export VEYOPS_TEST_JENKINS_WAR VEYOPS_TEST_GITEA
  npm run build -w apps/web
  export VEYOPS_TEST_WEB_DIST="$PWD/apps/web/dist"
  dual+=(TestGiteaMigration TestGiteaLFS TestFlowFeedbackBrowser)
else
  unset VEYOPS_TEST_JENKINS_WAR VEYOPS_TEST_GITEA VEYOPS_TEST_WEB_DIST
fi

required=("${single[@]}" TestMigrationPilot/{sqlite,postgres}/{site-check,catalog-package})
for test in "${dual[@]}"; do required+=("$test/sqlite" "$test/postgres"); done
names=("${dual[@]}" "${single[@]}")
pattern=$(IFS='|'; echo "^(${names[*]})$")
go test -mod=readonly -race -count=1 -timeout=20m -p 2 -json -run "$pattern" \
  ./internal/{control,buildreport,depcache,gitssh,graphadvance,graphdraft,taskworker,transport,workspace} |
  node tools/go-wave7/require-go-tests.cjs "${required[@]}"

for view in entry-parameters flow-templates custom-template authorized-versions team-history flow-notifications \
  git-ssh source-options push-filter entry-limits run-retention dependency-cache build-reports; do
  node "tools/acceptance/$view-browser.cjs"
done

if [[ "$mode" == live ]]; then
  echo 'PASS: dual database rehearsal with disposable Jenkins, Gitea and production Web bundle'
else
  echo 'PASS: dual database core and component tests. Jenkins, Gitea and live Web were not run.'
fi
