#!/usr/bin/env bash
# Create a least-privilege service account for the operator in an authentik
# instance, and print an API token for it on stdout.
#
#   AUTHENTIK_URL=https://authentik.example.com \
#   AUTHENTIK_TOKEN=<an administrator's token> \
#     test/authentik/operator-role.sh > operator-token
#
# It creates (or reuses) a role holding exactly the permissions in
# operator-permissions.txt, a service account holding that role, and a new
# non-expiring API token for the account. Running it again re-applies the
# permissions and issues another token; revoke old ones in authentik.
#
# The administrator token is used only to set this up. Only the printed token
# goes to the operator.
set -euo pipefail

: "${AUTHENTIK_URL:?set AUTHENTIK_URL to the authentik base URL}"
: "${AUTHENTIK_TOKEN:?set AUTHENTIK_TOKEN to an administrator token}"
ACCOUNT="${OPERATOR_ACCOUNT:-authentik-operator}"
ROLE="${OPERATOR_ROLE:-authentik-operator}"
PERMISSIONS_FILE="${PERMISSIONS_FILE:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/operator-permissions.txt}"

for tool in curl jq; do
  command -v "${tool}" >/dev/null || { echo "ERROR: ${tool} is required" >&2; exit 1; }
done

api() {
  local method="$1" path="$2" body="${3:-}"
  local args=(-sS --fail-with-body -X "${method}"
    -H "Authorization: Bearer ${AUTHENTIK_TOKEN}" -H "Accept: application/json")
  if [[ -n "${body}" ]]; then
    args+=(-H "Content-Type: application/json" --data "${body}")
  fi
  curl "${args[@]}" "${AUTHENTIK_URL%/}/api/v3/${path}"
}

log() { printf '==> %s\n' "$*" >&2; }

permissions=$(grep -Ev '^\s*(#|$)' "${PERMISSIONS_FILE}" | jq -R . | jq -sc .)

role=$(api GET "rbac/roles/?name=$(jq -rn --arg v "${ROLE}" '$v|@uri')" | jq -r '.results[0].pk // empty')
if [[ -z "${role}" ]]; then
  role=$(api POST rbac/roles/ "$(jq -nc --arg n "${ROLE}" '{name: $n}')" | jq -r .pk)
  log "created role ${ROLE}"
else
  log "reusing role ${ROLE}"
fi
api POST "rbac/permissions/assigned_by_roles/${role}/assign/" \
  "$(jq -nc --argjson p "${permissions}" '{permissions: $p}')" >/dev/null
log "granted $(jq length <<<"${permissions}") permissions to ${ROLE}"

user=$(api GET "core/users/?username=$(jq -rn --arg v "${ACCOUNT}" '$v|@uri')" | jq -r '.results[0].pk // empty')
if [[ -z "${user}" ]]; then
  # The endpoint also issues a token, but an app password for basic auth,
  # which the API rejects as a bearer token. It is discarded, and an API
  # token is issued below.
  user=$(api POST core/users/service_account/ \
    "$(jq -nc --arg n "${ACCOUNT}" '{name: $n, create_group: false, expiring: false}')" | jq -r .user_pk)
  log "created service account ${ACCOUNT}"
  # Delete that app password rather than leave an unused credential behind.
  for unused in $(api GET "core/tokens/?user__username=$(jq -rn --arg v "${ACCOUNT}" '$v|@uri')&intent=app_password" \
      | jq -r '.results[].identifier'); do
    api DELETE "core/tokens/${unused}/" >/dev/null
  done
else
  log "reusing service account ${ACCOUNT}"
fi

identifier="${ACCOUNT}-api-$(date -u +%Y%m%d%H%M%S)"
api POST core/tokens/ "$(jq -nc --arg i "${identifier}" --argjson u "${user}" \
  '{identifier: $i, intent: "api", user: $u, expiring: false}')" >/dev/null
token=$(api GET "core/tokens/${identifier}/view_key/" | jq -r .key)
log "issued API token ${identifier}"

api POST "rbac/roles/${role}/add_user/" "$(jq -nc --argjson u "${user}" '{pk: $u}')" >/dev/null
log "assigned ${ROLE} to ${ACCOUNT}"

printf '%s\n' "${token}"
