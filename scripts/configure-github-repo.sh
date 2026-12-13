#!/usr/bin/env bash
# Configure GitHub repository metadata, security features, Actions hardening,
# and branch/tag rulesets for davidallada/open-s3-for-q.
#
# Idempotent: safe to re-run; updates existing rulesets in place.
# Rulesets, Secret Scanning, Private Vulnerability Reporting, and fork PR
# approval require the repository to be public (or GitHub Pro).
#
# Usage:
#   ./scripts/configure-github-repo.sh [options]
#
# Options:
#   --repo OWNER/REPO     Target GitHub repo (default: davidallada/open-s3-for-q)
#   --dry-run             Print planned changes without modifying GitHub
#   -h, --help            Show this help

set -euo pipefail

REPO="davidallada/open-s3-for-q"
DRY_RUN=false

usage() {
    sed -n '2,16p' "$0" | sed 's/^# \{0,1\}//'
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --repo)
            REPO="${2:?--repo requires OWNER/REPO}"
            shift 2
            ;;
        --dry-run)
            DRY_RUN=true
            shift
            ;;
        -h|--help)
            usage
            exit 0
            ;;
        *)
            echo "Unknown option: $1" >&2
            usage >&2
            exit 2
            ;;
    esac
done

if ! command -v gh >/dev/null 2>&1; then
    echo "error: gh CLI is required (https://cli.github.com/)" >&2
    exit 1
fi

gh auth status >/dev/null

echo "Target repo: ${REPO}"
echo "Dry run:     ${DRY_RUN}"

upsert_ruleset() {
    local name="$1"
    local payload="$2"

    if [[ "${DRY_RUN}" == "true" ]]; then
        echo "[dry-run] upsert ruleset '${name}' on ${REPO}"
        return 0
    fi

    local existing_id
    existing_id=$(gh api "repos/${REPO}/rulesets" --jq ".[] | select(.name == \"${name}\") | .id" | head -n 1 || true)

    if [[ -n "${existing_id}" ]]; then
        echo "Updating ruleset '${name}' (id=${existing_id})..."
        gh api -X PUT "repos/${REPO}/rulesets/${existing_id}" --input - <<<"${payload}" >/dev/null
    else
        echo "Creating ruleset '${name}'..."
        gh api -X POST "repos/${REPO}/rulesets" --input - <<<"${payload}" >/dev/null
    fi
}

# 1. Repo metadata, merge hygiene, and secret scanning + push protection
REPO_PATCH_JSON=$(cat <<'JSON'
{
  "description": "S3-compatible object server for QNAP QuTS hero NAS, packaged as a QPKG",
  "has_issues": true,
  "has_discussions": true,
  "has_wiki": false,
  "delete_branch_on_merge": true,
  "security_and_analysis": {
    "secret_scanning": { "status": "enabled" },
    "secret_scanning_push_protection": { "status": "enabled" }
  }
}
JSON
)

TOPICS_JSON='{"names":["qnap","quts-hero","qpkg","s3","object-storage","versitygw","go","zfs"]}'

if [[ "${DRY_RUN}" == "true" ]]; then
    echo "[dry-run] PATCH repos/${REPO}: description, delete_branch_on_merge=true, secret_scanning + push_protection=enabled"
    echo "[dry-run] PUT repos/${REPO}/topics: ${TOPICS_JSON}"
    echo "[dry-run] PUT repos/${REPO}/private-vulnerability-reporting"
    echo "[dry-run] PUT repos/${REPO}/vulnerability-alerts"
    echo "[dry-run] PUT repos/${REPO}/automated-security-fixes"
else
    echo "Updating repository metadata, merge hygiene, and secret scanning on ${REPO}..."
    gh api -X PATCH "repos/${REPO}" --input - <<<"${REPO_PATCH_JSON}" >/dev/null

    echo "Setting repository topics..."
    gh api -X PUT "repos/${REPO}/topics" --input - <<<"${TOPICS_JSON}" >/dev/null

    echo "Enabling Private Vulnerability Reporting, Dependabot alerts, and security updates..."
    gh api -X PUT "repos/${REPO}/private-vulnerability-reporting" >/dev/null
    gh api -X PUT "repos/${REPO}/vulnerability-alerts" >/dev/null
    gh api -X PUT "repos/${REPO}/automated-security-fixes" >/dev/null
fi

# 2. GitHub Actions hardening (SHA pinning, read-only default token, fork PR approval)
if [[ "${DRY_RUN}" == "true" ]]; then
    echo "[dry-run] PUT repos/${REPO}/actions/permissions (sha_pinning_required=true)"
    echo "[dry-run] PUT repos/${REPO}/actions/permissions/workflow (default_workflow_permissions=read, can_approve_pull_request_reviews=false)"
    echo "[dry-run] PUT repos/${REPO}/actions/permissions/fork-pr-contributor-approval (approval_policy=all_external_contributors)"
else
    echo "Hardening GitHub Actions permissions (SHA pinning, read-only token, fork PR approval)..."
    gh api -X PUT "repos/${REPO}/actions/permissions" --input - >/dev/null <<'JSON'
{
  "enabled": true,
  "allowed_actions": "all",
  "sha_pinning_required": true
}
JSON
    gh api -X PUT "repos/${REPO}/actions/permissions/workflow" --input - >/dev/null <<'JSON'
{
  "default_workflow_permissions": "read",
  "can_approve_pull_request_reviews": false
}
JSON
    gh api -X PUT "repos/${REPO}/actions/permissions/fork-pr-contributor-approval" \
        -f approval_policy="all_external_contributors" >/dev/null
fi

# 3. Protect default branch (main): PR required, no force-push/delete, CI gate required.
# Solo-maintainer setup uses 0 approvals (GitHub does not allow self-approval).
PROTECT_MAIN_JSON=$(cat <<'JSON'
{
  "name": "protect-main",
  "target": "branch",
  "enforcement": "active",
  "conditions": {
    "ref_name": {
      "include": ["~DEFAULT_BRANCH"],
      "exclude": []
    }
  },
  "rules": [
    { "type": "deletion" },
    { "type": "non_fast_forward" },
    {
      "type": "pull_request",
      "parameters": {
        "required_approving_review_count": 0,
        "dismiss_stale_reviews_on_push": true,
        "require_code_owner_review": false,
        "require_last_push_approval": false,
        "required_review_thread_resolution": true
      }
    },
    {
      "type": "required_status_checks",
      "parameters": {
        "strict_required_status_checks_policy": false,
        "required_status_checks": [
          { "context": "check" },
          { "context": "workflows" },
          { "context": "qpkg" }
        ]
      }
    }
  ]
}
JSON
)
upsert_ruleset "protect-main" "${PROTECT_MAIN_JSON}"

# 4. Protect v* release tags: once made, only Repository Admin (actor_id 5) can move or delete
#    one. Creation is open to anyone with write access, so the release workflow's Run workflow
#    button can make the tag with its own token (GitHub refuses the GitHub Actions app as a bypass
#    actor, HTTP 422); release.yml still publishes only v<QPKG_VER> at a commit on main that passed
#    CI.
PROTECT_TAGS_JSON=$(cat <<'JSON'
{
  "name": "protect-release-tags",
  "target": "tag",
  "enforcement": "active",
  "bypass_actors": [
    {
      "actor_id": 5,
      "actor_type": "RepositoryRole",
      "bypass_mode": "always"
    }
  ],
  "conditions": {
    "ref_name": {
      "include": ["refs/tags/v*"],
      "exclude": []
    }
  },
  "rules": [
    { "type": "update" },
    { "type": "deletion" }
  ]
}
JSON
)
upsert_ruleset "protect-release-tags" "${PROTECT_TAGS_JSON}"

echo ""
echo "Done. Remaining GitHub UI step (if not already enabled):"
echo "  - Enable CodeQL default setup for Go under Settings -> Code security -> Code scanning."
