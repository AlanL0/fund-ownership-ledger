#!/usr/bin/env bash
# Walk the ledger while the backend is already running.
# Start it first: go run ./cmd/ledgerd
set -euo pipefail

BASE="${BASE_URL:-http://127.0.0.1:8080}"
RUN="$(date +%s)"

if ! curl -sf "$BASE/health" >/dev/null; then
  echo "backend is not up at $BASE" >&2
  echo "start it with: go run ./cmd/ledgerd" >&2
  exit 1
fi

body="$(mktemp)"
hdr="$(mktemp)"
trap 'rm -f "$body" "$hdr"' EXIT

# call METHOD URL [json] [idempotency-key]
call() {
  local method="$1" url="$2" data="${3:-}" key="${4:-}"
  local args=(-sS -D "$hdr" -o "$body" -w "%{http_code}" -X "$method")
  if [[ -n "$data" ]]; then
    args+=(-H "Content-Type: application/json" -d "$data")
  fi
  if [[ -n "$key" ]]; then
    args+=(-H "Idempotency-Key: $key")
  fi
  curl "${args[@]}" "$url"
}

json_get() {
  python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))[sys.argv[2]])' "$body" "$1"
}

expect_status() {
  local got="$1" want="$2" what="$3"
  if [[ "$got" != "$want" ]]; then
    echo "$what: HTTP $got, want $want" >&2
    cat "$body" >&2
    exit 1
  fi
}

echo "creating fund and investors"
status="$(call POST "$BASE/funds" '{"name":"Northwind Collective","authorized_units":1000000}')"
expect_status "$status" 200 "create fund"
FUND="$(json_get id)"

status="$(call POST "$BASE/investors" '{"name":"Ada"}')"
expect_status "$status" 200 "register Ada"
ADA="$(json_get id)"
status="$(call POST "$BASE/investors" '{"name":"Ben"}')"
expect_status "$status" 200 "register Ben"
BEN="$(json_get id)"
status="$(call POST "$BASE/investors" '{"name":"Cho"}')"
expect_status "$status" 200 "register Cho"
CHO="$(json_get id)"

issue_ada='{"investor_id":"'"$ADA"'","units":600000,"effective":"2024-03-01","actor":"ops"}'
echo "issuing 600000 to Ada"
status="$(call POST "$BASE/funds/$FUND/issues" "$issue_ada" "issue-ada-$RUN")"
expect_status "$status" 200 "issue Ada"
if grep -q '^Idempotent-Replay:' "$hdr"; then
  echo "first issue was marked as a replay" >&2
  exit 1
fi
ISSUE_ID="$(json_get entry_id)"
ISSUE_SEQ="$(json_get seq)"

echo "retrying the same issue"
status="$(call POST "$BASE/funds/$FUND/issues" "$issue_ada" "issue-ada-$RUN")"
expect_status "$status" 200 "retry issue"
if ! grep -q '^Idempotent-Replay: true' "$hdr"; then
  echo "retry missing Idempotent-Replay: true" >&2
  exit 1
fi
if [[ "$(json_get entry_id)" != "$ISSUE_ID" || "$(json_get seq)" != "$ISSUE_SEQ" ]]; then
  echo "retry returned a different entry" >&2
  cat "$body" >&2
  exit 1
fi

echo "issuing 400000 to Ben"
status="$(call POST "$BASE/funds/$FUND/issues" '{"investor_id":"'"$BEN"'","units":400000,"effective":"2024-03-01","actor":"ops"}' "issue-ben-$RUN")"
expect_status "$status" 200 "issue Ben"

echo "transferring 100000 from Ada to Cho at 2024-06-15T14:30:05Z"
status="$(call POST "$BASE/funds/$FUND/transfers" '{"from_investor_id":"'"$ADA"'","to_investor_id":"'"$CHO"'","units":100000,"effective":"2024-06-15T14:30:05Z","actor":"ops"}' "xfer-cho-$RUN")"
expect_status "$status" 200 "transfer"
XFER_ID="$(json_get entry_id)"

python3 - "$BASE" "$FUND" <<'PY'
import json, sys, urllib.parse, urllib.request
base, fund = sys.argv[1], sys.argv[2]

def owners(as_of=None):
    url = f"{base}/funds/{fund}/owners"
    if as_of:
        url += "?" + urllib.parse.urlencode({"as_of": as_of})
    with urllib.request.urlopen(url) as res:
        body = json.load(res)
    return {row["name"]: row["units"] for row in body["owners"]}, body

def expect(as_of, want):
    got, body = owners(as_of)
    for name, units in want.items():
        if got.get(name, 0) != units:
            sys.exit(f"as of {as_of}: {name} has {got.get(name, 0)}, want {units}\n{body}")
    extra = [name for name in got if name not in want]
    if extra:
        sys.exit(f"as of {as_of}: unexpected owners {extra}")

expect("2024-04-01", {"Ada": 600000, "Ben": 400000})
expect("2024-06-15", {"Ada": 600000, "Ben": 400000})
expect("2024-06-15T14:30:05Z", {"Ada": 500000, "Ben": 400000, "Cho": 100000})
print("as-of owners match")
PY

echo "overdraft must not move owners"
before="$(curl -sS "$BASE/funds/$FUND/owners?as_of=2024-06-15T14:30:05Z")"
status="$(call POST "$BASE/funds/$FUND/transfers" '{"from_investor_id":"'"$ADA"'","to_investor_id":"'"$BEN"'","units":500001,"effective":"2024-06-15T14:30:06Z","actor":"ops"}' "too-many-$RUN")"
expect_status "$status" 422 "overdraft"
after="$(curl -sS "$BASE/funds/$FUND/owners?as_of=2024-06-15T14:30:05Z")"
if [[ "$before" != "$after" ]]; then
  echo "overdraft changed owners" >&2
  echo "before $before" >&2
  echo "after  $after" >&2
  exit 1
fi

echo "reversing the transfer effective 2024-06-16"
status="$(call POST "$BASE/entries/$XFER_ID/reversals" '{"effective":"2024-06-16","actor":"ops"}' "undo-xfer-$RUN")"
expect_status "$status" 200 "reversal"

python3 - "$BASE" "$FUND" <<'PY'
import json, sys, urllib.parse, urllib.request
base, fund = sys.argv[1], sys.argv[2]

def owners(as_of):
    url = f"{base}/funds/{fund}/owners?" + urllib.parse.urlencode({"as_of": as_of})
    with urllib.request.urlopen(url) as res:
        body = json.load(res)
    return {row["name"]: row["units"] for row in body["owners"]}

still = owners("2024-06-15T14:30:05Z")
if still != {"Ada": 500000, "Ben": 400000, "Cho": 100000}:
    sys.exit(f"reversal rewrote the transfer instant: {still}")
undone = owners("2024-06-16")
if undone != {"Ada": 600000, "Ben": 400000}:
    sys.exit(f"day after reversal: {undone}")
print("reversal keeps both instants")
PY

python3 - "$BASE" "$FUND" "$RUN" <<'PY'
import json, sys, urllib.request
base, fund, run = sys.argv[1], sys.argv[2], sys.argv[3]
with urllib.request.urlopen(f"{base}/funds/{fund}/requests") as res:
    rows = json.load(res)["requests"]
keys = [r["idempotency_key"] for r in rows]
want = f"issue-ada-{run}"
if keys.count(want) != 1:
    sys.exit(f"retried issue appears {keys.count(want)} times: {keys}")
seqs = [r["seq"] for r in rows]
if seqs != list(range(1, len(rows) + 1)):
    sys.exit(f"seq is not 1..n: {seqs}")
print(f"request log has {len(rows)} accepted commands, one row for the retried issue")
PY

echo "smoke ok"
