#!/usr/bin/env bash
# Publish a rendered Homebrew formula (and optional cask) to TAP_REPO.
#
# 23Step/homebrew-tap ruleset "Protect main" rejects a direct push to main.
# Changes have to arrive through a pull request, and that pull request needs
# one approving review. GitHub does not let the pull request author approve
# it. The ruleset's only bypass actor is an organization admin, and only while
# merging a pull request, so a direct push stays rejected.
#
# `gh pr merge` stops before the merge API when the review is missing, and
# auto-merge does not apply a ruleset bypass (the tap also leaves auto-merge
# disabled). The merge below calls the REST endpoint directly:
#   PUT /repos/{repo}/pulls/{n}/merge
# When HOMEBREW_TAP_TOKEN belongs to an organization owner, GitHub records the
# bypass and lands the pull request. Anyone else gets a loud failure that
# names the ruleset constraint instead of a push to main.
#
# Preserved behaviour:
#   - exit 0 when the tap already has this rendered tree
#   - exit 1 when neither HOMEBREW_TAP_TOKEN nor HOMEBREW_TAP_SSH_KEY is set
#   - SSH key still clones the tap for that up-to-date check
#   - callers skip this script on a dry run (the release job does)

set -euo pipefail

die() {
  local summary="$1"
  local detail="${2:-}"
  echo "::error::${summary}"
  if [[ -n "${detail}" ]]; then
    printf '%s\n' "${detail}" >&2
  else
    printf '%s\n' "${summary}" >&2
  fi
  if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
    {
      printf '%s\n' "${summary}"
      if [[ -n "${detail}" ]]; then
        printf '\n%s\n' "${detail}"
      fi
    } >> "${GITHUB_STEP_SUMMARY}"
  fi
  exit 1
}

note() {
  printf '%s\n' "$1"
  if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
    printf '%s\n' "$1" >> "${GITHUB_STEP_SUMMARY}"
  fi
}

TAG="${TAG:-}"
TAP_REPO="${TAP_REPO:-}"
TAP_TOKEN="${TAP_TOKEN:-}"
TAP_SSH_KEY="${TAP_SSH_KEY:-}"
OVERLAY_MACOS_SIGNED="${OVERLAY_MACOS_SIGNED:-false}"
RENDERED_DIR="${RENDERED_DIR:-rendered-tap}"
MERGE_MAX_ATTEMPTS="${MERGE_MAX_ATTEMPTS:-5}"
MERGE_RETRY_DELAY_SECONDS="${MERGE_RETRY_DELAY_SECONDS:-2}"

if [[ -z "${TAP_REPO}" || -z "${TAG}" ]]; then
  die "TAP_REPO and TAG are required to update the Homebrew tap."
fi

if [[ -z "${TAP_TOKEN}" && -z "${TAP_SSH_KEY}" ]]; then
  die "Neither HOMEBREW_TAP_TOKEN nor HOMEBREW_TAP_SSH_KEY is configured; refusing to silently skip ${TAP_REPO} update for ${TAG}."
fi

if [[ ! -d "${RENDERED_DIR}" ]]; then
  die "Rendered tap directory ${RENDERED_DIR} does not exist."
fi
RENDERED_DIR=$(cd "${RENDERED_DIR}" && pwd)
if [[ ! -f "${RENDERED_DIR}/Formula/step23.rb" ]]; then
  die "Rendered formula ${RENDERED_DIR}/Formula/step23.rb is missing."
fi

branch="homebrew-update-${TAG}"
if [[ ! "${branch}" =~ ^homebrew-update-v[0-9A-Za-z._-]+$ ]]; then
  die "Refusing to publish tag '${TAG}' to ${TAP_REPO}."
fi

work=$(mktemp -d)
cleanup() {
  rm -rf "${work}"
}
trap cleanup EXIT

export GIT_TERMINAL_PROMPT=0
export GH_PROMPT_DISABLED=1

remote_url=""
if [[ -n "${TAP_TOKEN}" ]]; then
  remote_url="https://github.com/${TAP_REPO}.git"
  # Prefer the tap token over the job's GITHUB_TOKEN. gh reads GH_TOKEN first,
  # but the credential helper must not be able to fall back to the workflow token.
  export GH_TOKEN="${TAP_TOKEN}"
  unset GITHUB_TOKEN || true
else
  remote_url="git@github.com:${TAP_REPO}.git"
  key_file="${work}/deploy_key"
  (umask 077 && printf '%s\n' "${TAP_SSH_KEY}" > "${key_file}")
  export GIT_SSH_COMMAND="ssh -i ${key_file} -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new"
fi

TAP_DIR="${RUNNER_TEMP:-/tmp}/homebrew-tap"
rm -rf "${TAP_DIR}"

# An empty credential.helper clears helpers inherited from the runner, which
# would otherwise authenticate as this repository's GITHUB_TOKEN. The token is
# not written into the remote URL or git config.
auth_git=(git)
if [[ -n "${TAP_TOKEN}" ]]; then
  # Drop credential helpers and the Actions checkout extraheader. Both would
  # otherwise authenticate as this repository's GITHUB_TOKEN instead of the tap token.
  auth_git=(
    git
    -c credential.helper=
    -c 'credential.helper=!gh auth git-credential'
    -c 'http.https://github.com/.extraheader='
  )
fi

"${auth_git[@]}" clone --depth=1 "${remote_url}" "${TAP_DIR}"

mkdir -p "${TAP_DIR}/Formula" "${TAP_DIR}/Aliases"
cp "${RENDERED_DIR}/Formula/step23.rb" "${TAP_DIR}/Formula/step23.rb"
rm -f "${TAP_DIR}/Aliases/23step"
ln -s "../Formula/step23.rb" "${TAP_DIR}/Aliases/23step"

staged_files=(Formula/step23.rb Aliases/23step)
commit_msg="chore(release): bump 23step to ${TAG}"
if [[ "${OVERLAY_MACOS_SIGNED}" == "true" && -f "${RENDERED_DIR}/Casks/23step-overlay.rb" ]]; then
  mkdir -p "${TAP_DIR}/Casks"
  cp "${RENDERED_DIR}/Casks/23step-overlay.rb" "${TAP_DIR}/Casks/23step-overlay.rb"
  staged_files+=(Casks/23step-overlay.rb)
  commit_msg="chore(release): bump 23step & 23step-overlay to ${TAG}"
fi

git -C "${TAP_DIR}" add "${staged_files[@]}"
if git -C "${TAP_DIR}" diff --cached --quiet; then
  note "Homebrew tap ${TAP_REPO} is already up to date for ${TAG}."
  exit 0
fi

if [[ -z "${TAP_TOKEN}" ]]; then
  die \
    "HOMEBREW_TAP_SSH_KEY can read ${TAP_REPO}, but ${TAG} needs HOMEBREW_TAP_TOKEN to open and merge a pull request." \
    "${TAP_REPO} rejects a direct push to main (ruleset Protect main: changes must go through a pull request with 1 approving review). An SSH key cannot call the pull request API, so this update was not pushed."
fi

if ! command -v gh >/dev/null 2>&1; then
  die "gh is required to open and merge the ${TAP_REPO} pull request for ${TAG}."
fi

export GIT_AUTHOR_NAME="23step-release-bot"
export GIT_AUTHOR_EMAIL="release-bot@23step.com"
export GIT_COMMITTER_NAME="23step-release-bot"
export GIT_COMMITTER_EMAIL="release-bot@23step.com"
git -C "${TAP_DIR}" config user.name "23step-release-bot"
git -C "${TAP_DIR}" config user.email "release-bot@23step.com"
git -C "${TAP_DIR}" commit -m "${commit_msg}"
head_sha=$(git -C "${TAP_DIR}" rev-parse HEAD)

if ! "${auth_git[@]}" -C "${TAP_DIR}" push --force origin "HEAD:refs/heads/${branch}"; then
  die "Failed to push ${branch} to ${TAP_REPO}. main was not updated."
fi

owner="${TAP_REPO%%/*}"
pr_body="Automated Homebrew tap update for ${TAG}.

Published by the 23Step/23step release workflow. The tap requires this change to land through a pull request; the workflow merges that pull request after opening it.

Files: ${staged_files[*]}"

create_payload="${work}/create-pr.json"
python3 -c 'import json, sys
title, head, body, path = sys.argv[1:]
with open(path, "w", encoding="utf-8") as fh:
    json.dump({"title": title, "head": head, "base": "main", "body": body}, fh)
' "${commit_msg}" "${branch}" "${pr_body}" "${create_payload}"

create_body="${work}/create-body"
create_err="${work}/create-err"
create_status=0
gh api --method POST "repos/${TAP_REPO}/pulls" --input "${create_payload}" >"${create_body}" 2>"${create_err}" || create_status=$?

parse_pr() {
  python3 -c 'import json,sys
data=json.load(sys.stdin)
if isinstance(data, list):
    if not data:
        sys.exit(2)
    data=data[0]
print(data["number"])
print(data["html_url"])
' < "$1"
}

pr_number=""
pr_url=""
if [[ "${create_status}" -eq 0 ]]; then
  if ! parsed=$(parse_pr "${create_body}"); then
    die "Opened a pull request on ${TAP_REPO} but the response had no number." "$(cat "${create_body}" "${create_err}")"
  fi
else
  create_msg=$(cat "${create_body}" "${create_err}")
  if [[ "${create_msg}" != *"already exists"* ]]; then
    die "Could not open a pull request on ${TAP_REPO} for ${TAG}." "${create_msg}"
  fi
  list_body="${work}/list-body"
  list_err="${work}/list-err"
  list_status=0
  gh api --method GET "repos/${TAP_REPO}/pulls" -f "head=${owner}:${branch}" -f base=main -f state=open >"${list_body}" 2>"${list_err}" || list_status=$?
  if [[ "${list_status}" -ne 0 ]]; then
    die "A pull request for ${branch} already exists on ${TAP_REPO}, but it could not be listed." "$(cat "${list_body}" "${list_err}")"
  fi
  if ! parsed=$(parse_pr "${list_body}"); then
    die "A pull request for ${branch} already exists on ${TAP_REPO}, but no open pull request was returned." "$(cat "${list_body}")"
  fi
fi
pr_number=$(printf '%s\n' "${parsed}" | sed -n '1p')
pr_url=$(printf '%s\n' "${parsed}" | sed -n '2p')

if [[ -z "${pr_number}" || -z "${pr_url}" ]]; then
  die "Could not determine the pull request number for ${branch} on ${TAP_REPO}."
fi

merge_one() {
  local method="$1"
  local payload="${work}/merge-${method}.json"
  python3 -c 'import json, sys
method, sha, title, path = sys.argv[1:]
body = {"merge_method": method, "sha": sha}
if method != "rebase":
    body["commit_title"] = title
with open(path, "w", encoding="utf-8") as fh:
    json.dump(body, fh)
' "${method}" "${head_sha}" "${commit_msg}" "${payload}"
  local body_file="${work}/merge-${method}-body"
  local err_file="${work}/merge-${method}-err"
  local status=0
  gh api --method PUT "repos/${TAP_REPO}/pulls/${pr_number}/merge" --input "${payload}" >"${body_file}" 2>"${err_file}" || status=$?
  if [[ "${status}" -eq 0 ]]; then
    local merged="false"
    merged=$(python3 -c 'import json,sys
try:
    data=json.load(sys.stdin)
except Exception:
    data={}
print("true" if data.get("merged") is True else "false")
' < "${body_file}" || true)
    if [[ "${merged}" == "true" ]]; then
      return 0
    fi
  fi
  MERGE_ERROR=$(cat "${body_file}" "${err_file}")
  return 1
}

merged_ok=false
MERGE_ERROR=""
for method in rebase squash merge; do
  attempt=1
  while true; do
    if merge_one "${method}"; then
      merged_ok=true
      break 2
    fi
    if [[ "${MERGE_ERROR}" == *"approving review"* ]]; then
      die \
        "Opened ${pr_url} but could not merge it: Protect main requires an approving review and this token cannot bypass that rule." \
        "GitHub's response:
${MERGE_ERROR}

${TAP_REPO} ruleset Protect main requires a pull request with 1 approving review before main changes. The author of a pull request cannot approve it. The only bypass actor is an organization admin, and only when merging a pull request (a direct push to main stays rejected). This workflow merges with PUT /repos/{repo}/pulls/{n}/merge, which applies that bypass when HOMEBREW_TAP_TOKEN belongs to an organization owner.

The merge was rejected, so the token is not covered by that bypass. A repository admin is not an organization owner. An organization owner of the tap's organization has to unblock this outside the workflow:
- Add the token's GitHub user to the Protect main bypass list with mode \"For pull requests only\", or
- Have a different account with write access approve ${pr_url}, then merge it.

This job does not change the ruleset, does not push to main, and does not approve its own pull request."
    fi
    if [[ "${MERGE_ERROR}" == *"are not allowed on this repository"* ]]; then
      break
    fi
    if [[ "${attempt}" -lt "${MERGE_MAX_ATTEMPTS}" && ( "${MERGE_ERROR}" == *"Pull Request is not mergeable"* || "${MERGE_ERROR}" == *"Head branch was modified"* ) ]]; then
      attempt=$((attempt + 1))
      if [[ "${MERGE_RETRY_DELAY_SECONDS}" != "0" ]]; then
        sleep "${MERGE_RETRY_DELAY_SECONDS}"
      fi
      continue
    fi
    die "Could not merge ${pr_url} with ${method}." "${MERGE_ERROR}"
  done
done

if [[ "${merged_ok}" != "true" ]]; then
  die "Could not merge ${pr_url}: rebase, squash, and merge commits are all disabled on ${TAP_REPO}."
fi

delete_err="${work}/delete-err"
if ! gh api --method DELETE "repos/${TAP_REPO}/git/refs/heads/${branch}" >"${work}/delete-body" 2>"${delete_err}"; then
  note "Merged ${pr_url} for ${TAG}. The branch ${branch} is still on ${TAP_REPO} and can be deleted there."
  cat "${delete_err}" >&2 || true
else
  note "Merged ${pr_url} for ${TAG} and deleted ${branch}."
fi
