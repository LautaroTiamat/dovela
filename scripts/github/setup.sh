#!/bin/sh
# Applies the settings of the GitHub repository that docs/RELEASING.md lists
# ("Repository settings"), with the GitHub CLI. Run it once after the first
# push of main, and again whenever the settings below change: it is idempotent.
#
#   GH_TOKEN=<token> sh scripts/github/setup.sh [owner/repo]
#
# Without Go tools or gh installed, in a container:
#
#   docker run --rm -it -e GH_TOKEN -v "$PWD:/src" -w /src alpine:3.22 \
#     sh -c 'apk add -q github-cli && sh scripts/github/setup.sh'
#
# The token needs, for this repository: Administration (read and write),
# Contents (read), Metadata (read) and Pages (read and write). A fine-grained personal access token
# limited to the repository is enough; delete it afterwards.
set -eu

repo=${1:-LautaroTiamat/dovela}
command -v gh >/dev/null || { echo "gh (the GitHub CLI) is required" >&2; exit 1; }
[ -n "${GH_TOKEN:-}" ] || { echo "set GH_TOKEN" >&2; exit 1; }

api() { gh api -H "Accept: application/vnd.github+json" -H "X-GitHub-Api-Version: 2022-11-28" "$@"; }

echo "== $repo: general settings"
api -X PATCH "repos/$repo" --silent --input - <<'EOF'
{
  "description": "Go framework for hexagonal services: generated routes, validation, wiring, OpenAPI and a protected docs UI, with resilience, messaging, jobs and real time built in.",
  "homepage": "https://lautarotiamat.github.io/dovela/",
  "has_issues": true,
  "has_wiki": true,
  "has_projects": false,
  "has_discussions": true,
  "allow_squash_merge": true,
  "allow_merge_commit": false,
  "allow_rebase_merge": false,
  "squash_merge_commit_title": "PR_TITLE",
  "squash_merge_commit_message": "PR_BODY",
  "delete_branch_on_merge": true,
  "allow_update_branch": true,
  "web_commit_signoff_required": false,
  "security_and_analysis": {
    "secret_scanning": { "status": "enabled" },
    "secret_scanning_push_protection": { "status": "enabled" }
  }
}
EOF

echo "== topics"
api -X PUT "repos/$repo/topics" --silent --input - <<'EOF'
{ "names": ["go", "golang", "framework", "hexagonal-architecture", "code-generation", "openapi", "rest-api", "grpc", "messaging", "transactional-outbox", "server-sent-events", "websockets", "background-jobs", "observability"] }
EOF

echo "== security: private vulnerability reporting, Dependabot alerts and security updates"
api -X PUT "repos/$repo/private-vulnerability-reporting" --silent
api -X PUT "repos/$repo/vulnerability-alerts" --silent
api -X PUT "repos/$repo/automated-security-fixes" --silent

echo "== Pages: the website, published by .github/workflows/pages.yml"
if api "repos/$repo/pages" --silent 2>/dev/null; then
  api -X PUT "repos/$repo/pages" --silent -f build_type=workflow
else
  api -X POST "repos/$repo/pages" --silent -f build_type=workflow
fi

echo "== Actions: read-only token by default, actions pinned to a full commit SHA"
api -X PUT "repos/$repo/actions/permissions/workflow" --silent \
  -f default_workflow_permissions=read -F can_approve_pull_request_reviews=false
api -X PUT "repos/$repo/actions/permissions" --silent \
  -F enabled=true -f allowed_actions=all -F sha_pinning_required=true
echo "== immutable releases: a published release keeps its tag and assets"
api -X PUT "repos/$repo/immutable-releases" --silent

# ruleset creates or replaces the ruleset with this name.
ruleset() {
  name=$1 body=$2
  id=$(api "repos/$repo/rulesets" --jq ".[] | select(.name == \"$name\") | .id")
  if [ -n "$id" ]; then
    printf '%s' "$body" | api -X PUT "repos/$repo/rulesets/$id" --silent --input -
  else
    printf '%s' "$body" | api -X POST "repos/$repo/rulesets" --silent --input -
  fi
}

echo "== ruleset: main (squashed pull requests, CI checks, signed and linear history)"
# The checks are the jobs of ci.yml and codeql.yml that run on every pull
# request. Keep this list in step with them. Squash merges made by GitHub are
# signed by GitHub, so required_signatures holds without any local key.
ruleset main '{
  "name": "main",
  "target": "branch",
  "enforcement": "active",
  "conditions": { "ref_name": { "include": ["~DEFAULT_BRANCH"], "exclude": [] } },
  "rules": [
    { "type": "deletion" },
    { "type": "non_fast_forward" },
    { "type": "required_linear_history" },
    { "type": "required_signatures" },
    { "type": "pull_request", "parameters": {
        "required_approving_review_count": 0,
        "dismiss_stale_reviews_on_push": true,
        "require_code_owner_review": false,
        "require_last_push_approval": false,
        "required_review_thread_resolution": true,
        "allowed_merge_methods": ["squash"]
    } },
    { "type": "required_status_checks", "parameters": {
        "strict_required_status_checks_policy": true,
        "required_status_checks": [
          { "context": "test (Go 1.26.x)" },
          { "context": "test (Go 1.27.x)" },
          { "context": "gosec" },
          { "context": "memory" },
          { "context": "databases" },
          { "context": "analyze" }
        ]
    } },
    { "type": "code_scanning", "parameters": {
        "code_scanning_tools": [
          { "tool": "CodeQL", "alerts_threshold": "errors", "security_alerts_threshold": "high_or_higher" }
        ]
    } }
  ]
}'

TAGS='"conditions": { "ref_name": { "include": ["refs/tags/v*", "refs/tags/messaging/v*", "refs/tags/contrib/*/v*"], "exclude": [] } }'

echo "== ruleset: release tags are created by admins only"
# actor_id 5 is the repository role "Admin": only it may create the tags.
ruleset release-tags-create "{
  \"name\": \"release-tags-create\",
  \"target\": \"tag\",
  \"enforcement\": \"active\",
  \"bypass_actors\": [ { \"actor_id\": 5, \"actor_type\": \"RepositoryRole\", \"bypass_mode\": \"always\" } ],
  $TAGS,
  \"rules\": [ { \"type\": \"creation\" } ]
}"

echo "== ruleset: release tags never move and are never deleted, not even by admins"
ruleset release-tags-immutable "{
  \"name\": \"release-tags-immutable\",
  \"target\": \"tag\",
  \"enforcement\": \"active\",
  \"bypass_actors\": [],
  $TAGS,
  \"rules\": [ { \"type\": \"update\" }, { \"type\": \"deletion\" } ]
}"

echo "done. Still to do by hand (no API): create the first page of the wiki, so that .github/workflows/wiki.yml can publish it, and restrict wiki editing to collaborators (Settings → General → Features → Wikis); see docs/RELEASING.md."
