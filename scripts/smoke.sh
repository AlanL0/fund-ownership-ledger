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

# show_history FUND_ID NAME
# Prints the accepted transactions, then who held units after each one.
show_history() {
  python3 - "$BASE" "$1" "$2" <<'PY'
import json, sys, urllib.request
base, fund, name = sys.argv[1:]
with urllib.request.urlopen(f"{base}/funds/{fund}/owners") as res:
    book = json.load(res)
with urllib.request.urlopen(f"{base}/funds/{fund}/transactions") as res:
    rows = json.load(res)["transactions"]
authorized = book["authorized_units"]

def percent(units):
    if authorized <= 0 or units <= 0:
        return "0.00"
    if units >= authorized:
        return "100.00"
    bps = (units * 10000 + authorized // 2) // authorized
    return f"{bps // 100}.{bps % 100:02d}"

print()
print(f"** History of {name} **")
print()
if not rows:
    print("  (no transactions)")
    sys.exit(0)
seqs = [row["seq"] for row in rows]
if seqs != list(range(1, len(rows) + 1)):
    sys.exit(f"{name} history seq is not 1..n: {seqs}")
print(f"  {'seq':>3}  {'kind':<8}  {'effective':<20}  {'recorded':<20}  what")
held = {}
names = {}
for row in rows:
    amount = f"{row['units']:,}"
    if row["kind"] == "issue":
        what = f"Issuing {amount} to {row['to_name']}"
    elif row["kind"] == "transfer":
        what = f"Transferring {amount} from {row['from_name']} to {row['to_name']}"
    elif row["kind"] == "reversal":
        what = f"Reversing {amount} from {row['from_name']} to {row['to_name']} (seq {row['reverses_seq']})"
    else:
        what = f"{amount} from {row['from_name']} to {row['to_name']}"
    for account, party, sign in (
        (row["from_id"], row["from_name"], -1),
        (row["to_id"], row["to_name"], 1),
    ):
        if account == "treasury":
            continue
        names[account] = party
        held[account] = held.get(account, 0) + sign * row["units"]
        if held[account] == 0:
            del held[account]
    stakes = []
    for account, units in sorted(held.items(), key=lambda item: (names[item[0]], item[0])):
        stakes.append(f"{names[account]} {units:,} {percent(units)}%")
    print(f"  {row['seq']:>3}  {row['kind']:<8}  {row['effective_at']:<20}  {row['recorded_at']:<20}  {what}")
    print(f"       {'  '.join(stakes)}")
live = {row["name"]: (row["units"], row["percent"]) for row in book["owners"]}
got = {names[account]: (units, percent(units)) for account, units in held.items()}
if got != live:
    sys.exit(f"{name} history stakes {got} do not match owners {live}")
PY
}

# step TEXT
# One banner per action, easy to spot while the script runs.
step() {
  echo
  echo "** $* **"
}

# show_fund FUND_ID NAME
# Prints who owns the fund right now, under the banner that just ran.
show_fund() {
  python3 - "$BASE" "$1" "$2" <<'PY'
import json, sys, urllib.request
base, fund, name = sys.argv[1:]
with urllib.request.urlopen(f"{base}/funds/{fund}/owners") as res:
    body = json.load(res)
owners = body["owners"]
labels = ["authorized", "issued", "unissued"] + [row["name"] for row in owners]
width = max(len(label) for label in labels)
def line(label, value, note=""):
    tail = f"   {note}" if note else ""
    print(f"  {label:<{width}}  {value:>12,}{tail}")
print()
print(f"  {name}")
line("authorized", body["authorized_units"])
line("issued", body["issued_units"])
line("unissued", body["unissued_units"])
if not owners:
    print(f"  {'owners':<{width}}  {'(none)':>12}")
else:
    for row in owners:
        line(row["name"], row["units"], row["percent"] + "%")
PY
}

status="$(call POST "$BASE/funds" '{"name":"Northwind Collective","authorized_units":1000000}')"
expect_status "$status" 200 "create fund"
FUND="$(json_get id)"
step "Opening Northwind Collective"
show_fund "$FUND" "Northwind Collective"

status="$(call POST "$BASE/investors" '{"name":"Ada"}')"
expect_status "$status" 200 "register Ada"
ADA="$(json_get id)"
status="$(call POST "$BASE/investors" '{"name":"Ben"}')"
expect_status "$status" 200 "register Ben"
BEN="$(json_get id)"
status="$(call POST "$BASE/investors" '{"name":"Cho"}')"
expect_status "$status" 200 "register Cho"
CHO="$(json_get id)"
step "Registering investors Ada, Ben, and Cho"

issue_ada='{"investor_id":"'"$ADA"'","units":600000,"effective":"2024-03-01","actor":"ops"}'
step "Issuing 600,000 to Ada"
status="$(call POST "$BASE/funds/$FUND/issues" "$issue_ada" "issue-ada-$RUN")"
expect_status "$status" 200 "issue Ada"
if grep -q '^Idempotent-Replay:' "$hdr"; then
  echo "first issue was marked as a replay" >&2
  exit 1
fi
ISSUE_ID="$(json_get entry_id)"
ISSUE_SEQ="$(json_get seq)"
show_fund "$FUND" "Northwind Collective"

step "Retrying the issue of 600,000 to Ada — unchanged"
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
show_fund "$FUND" "Northwind Collective"

step "Issuing 400,000 to Ben"
status="$(call POST "$BASE/funds/$FUND/issues" '{"investor_id":"'"$BEN"'","units":400000,"effective":"2024-03-01","actor":"ops"}' "issue-ben-$RUN")"
expect_status "$status" 200 "issue Ben"
show_fund "$FUND" "Northwind Collective"

step "Transferring 100,000 from Ada to Cho"
status="$(call POST "$BASE/funds/$FUND/transfers" '{"from_investor_id":"'"$ADA"'","to_investor_id":"'"$CHO"'","units":100000,"effective":"2024-06-15T14:30:05Z","actor":"ops"}' "xfer-cho-$RUN")"
expect_status "$status" 200 "transfer"
XFER_ID="$(json_get entry_id)"
show_fund "$FUND" "Northwind Collective"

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
print("\n  check: as-of snapshots match")
PY

step "Rejecting transfer of 500,001 from Ada to Ben — unchanged"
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
show_fund "$FUND" "Northwind Collective"

step "Reversing transfer of 100,000 from Ada to Cho"
status="$(call POST "$BASE/entries/$XFER_ID/reversals" '{"effective":"2024-06-16","actor":"ops"}' "undo-xfer-$RUN")"
expect_status "$status" 200 "reversal"
show_fund "$FUND" "Northwind Collective"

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
print("\n  check: reversal leaves 14:30:05 unchanged, and 2024-06-16 has no Cho")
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
print(f"  check: request log has {len(rows)} accepted commands, one row for the retried issue")
PY

status="$(call POST "$BASE/funds" '{"name":"Harbor SPV","authorized_units":250000}')"
expect_status "$status" 200 "create Harbor"
HARBOR="$(json_get id)"
step "Opening Harbor SPV"
show_fund "$HARBOR" "Harbor SPV"
status="$(call POST "$BASE/funds" '{"name":"Kiln Collective","authorized_units":80000}')"
expect_status "$status" 200 "create Kiln"
KILN="$(json_get id)"
step "Opening Kiln Collective"
show_fund "$KILN" "Kiln Collective"

status="$(call POST "$BASE/investors" '{"name":"Priya"}')"
expect_status "$status" 200 "register Priya"
PRIYA="$(json_get id)"
status="$(call POST "$BASE/investors" '{"name":"Luis"}')"
expect_status "$status" 200 "register Luis"
LUIS="$(json_get id)"
status="$(call POST "$BASE/investors" '{"name":"Mina"}')"
expect_status "$status" 200 "register Mina"
MINA="$(json_get id)"
status="$(call POST "$BASE/investors" '{"name":"Owen"}')"
expect_status "$status" 200 "register Owen"
OWEN="$(json_get id)"
status="$(call POST "$BASE/investors" '{"name":"Ruth"}')"
expect_status "$status" 200 "register Ruth"
RUTH="$(json_get id)"
status="$(call POST "$BASE/investors" '{"name":"Samir"}')"
expect_status "$status" 200 "register Samir"
SAMIR="$(json_get id)"
status="$(call POST "$BASE/investors" '{"name":"Noor"}')"
expect_status "$status" 200 "register Noor"
NOOR="$(json_get id)"
step "Registering investors Priya, Luis, Mina, Owen, Ruth, Samir, and Noor"

harbor_priya='{"investor_id":"'"$PRIYA"'","units":100000,"effective":"2024-09-01","actor":"ops"}'
step "Issuing 100,000 to Priya"
status="$(call POST "$BASE/funds/$HARBOR/issues" "$harbor_priya" "close-priya-$RUN")"
expect_status "$status" 200 "Harbor issue Priya"
if grep -q '^Idempotent-Replay:' "$hdr"; then
  echo "Harbor close was marked as a replay" >&2
  exit 1
fi
HARBOR_PRIYA_ENTRY="$(json_get entry_id)"
show_fund "$HARBOR" "Harbor SPV"
step "Retrying the issue of 100,000 to Priya — unchanged"
status="$(call POST "$BASE/funds/$HARBOR/issues" "$harbor_priya" "close-priya-$RUN")"
expect_status "$status" 200 "retry Harbor Priya"
if ! grep -q '^Idempotent-Replay: true' "$hdr"; then
  echo "Harbor retry missing Idempotent-Replay: true" >&2
  exit 1
fi
show_fund "$HARBOR" "Harbor SPV"
step "Issuing 80,000 to Luis"
status="$(call POST "$BASE/funds/$HARBOR/issues" '{"investor_id":"'"$LUIS"'","units":80000,"effective":"2024-09-01","actor":"ops"}' "close-luis-$RUN")"
expect_status "$status" 200 "Harbor issue Luis"
show_fund "$HARBOR" "Harbor SPV"
step "Issuing 40,000 to Mina"
status="$(call POST "$BASE/funds/$HARBOR/issues" '{"investor_id":"'"$MINA"'","units":40000,"effective":"2024-09-01","actor":"ops"}' "close-mina-$RUN")"
expect_status "$status" 200 "Harbor issue Mina"
show_fund "$HARBOR" "Harbor SPV"

step "Transferring 25,000 from Luis to Owen"
status="$(call POST "$BASE/funds/$HARBOR/transfers" '{"from_investor_id":"'"$LUIS"'","to_investor_id":"'"$OWEN"'","units":25000,"effective":"2024-11-12T16:45:00Z","actor":"ops"}' "secondary-owen-$RUN")"
expect_status "$status" 200 "Harbor secondary"
show_fund "$HARBOR" "Harbor SPV"
step "Rejecting transfer of 40,001 from Mina to Owen — unchanged"
status="$(call POST "$BASE/funds/$HARBOR/transfers" '{"from_investor_id":"'"$MINA"'","to_investor_id":"'"$OWEN"'","units":40001,"effective":"2024-11-12T16:45:01Z","actor":"ops"}' "mina-over-$RUN")"
expect_status "$status" 422 "Harbor overdraft"
show_fund "$HARBOR" "Harbor SPV"

step "Issuing 50,000 to Ruth"
status="$(call POST "$BASE/funds/$KILN/issues" '{"investor_id":"'"$RUTH"'","units":50000,"effective":"2025-02-01","actor":"ops"}' "close-priya-$RUN")"
expect_status "$status" 200 "Kiln issue Ruth"
if grep -q '^Idempotent-Replay:' "$hdr"; then
  echo "Kiln reused a Harbor key and was treated as a replay" >&2
  exit 1
fi
KILN_RUTH_ENTRY="$(json_get entry_id)"
show_fund "$KILN" "Kiln Collective"
if [[ "$KILN_RUTH_ENTRY" == "$HARBOR_PRIYA_ENTRY" ]]; then
  echo "Kiln and Harbor returned the same entry" >&2
  exit 1
fi
step "Issuing 30,000 to Samir"
status="$(call POST "$BASE/funds/$KILN/issues" '{"investor_id":"'"$SAMIR"'","units":30000,"effective":"2025-02-01","actor":"ops"}' "close-samir-$RUN")"
expect_status "$status" 200 "Kiln issue Samir"
show_fund "$KILN" "Kiln Collective"
step "Transferring 10,000 from Ruth to Noor"
status="$(call POST "$BASE/funds/$KILN/transfers" '{"from_investor_id":"'"$RUTH"'","to_investor_id":"'"$NOOR"'","units":10000,"effective":"2025-04-18T09:30:00Z","actor":"ops"}' "kiln-noor-$RUN")"
expect_status "$status" 200 "Kiln secondary"
KILN_XFER="$(json_get entry_id)"
show_fund "$KILN" "Kiln Collective"
step "Reversing transfer of 10,000 from Ruth to Noor"
status="$(call POST "$BASE/entries/$KILN_XFER/reversals" '{"effective":"2025-04-19","actor":"ops"}' "undo-kiln-$RUN")"
expect_status "$status" 200 "Kiln reversal"
show_fund "$KILN" "Kiln Collective"

python3 - "$BASE" "$FUND" "$HARBOR" "$KILN" "$RUN" <<'PY'
import json, sys, urllib.parse, urllib.request
base, northwind, harbor, kiln, run = sys.argv[1:]

def book(fund, as_of=None):
    url = f"{base}/funds/{fund}/owners"
    if as_of:
        url += "?" + urllib.parse.urlencode({"as_of": as_of})
    with urllib.request.urlopen(url) as res:
        body = json.load(res)
    owners = {row["name"]: row["units"] for row in body["owners"]}
    if body["issued_units"] + body["unissued_units"] != body["authorized_units"]:
        sys.exit(f"{fund} supply split: {body}")
    return owners, body

def expect(fund, as_of, owners, unissued, percent):
    got, body = book(fund, as_of)
    if got != owners or body["unissued_units"] != unissued or body["issued_percent"] != percent:
        sys.exit(f"{fund} as of {as_of}: got {got} unissued {body['unissued_units']} issued {body.get('issued_percent')}, want {owners} unissued {unissued} issued {percent}")

expect(northwind, "2024-06-16", {"Ada": 600000, "Ben": 400000}, 0, "100.00")
expect(harbor, "2024-10-01", {"Priya": 100000, "Luis": 80000, "Mina": 40000}, 30000, "88.00")
expect(harbor, "2024-11-12T16:45:00Z", {"Luis": 55000, "Mina": 40000, "Owen": 25000, "Priya": 100000}, 30000, "88.00")
expect(kiln, "2025-04-18T09:30:00Z", {"Noor": 10000, "Ruth": 40000, "Samir": 30000}, 0, "100.00")
expect(kiln, "2025-04-19", {"Ruth": 50000, "Samir": 30000}, 0, "100.00")

def requests(fund):
    with urllib.request.urlopen(f"{base}/funds/{fund}/requests") as res:
        return json.load(res)["requests"]

harbor_rows = requests(harbor)
kiln_rows = requests(kiln)
harbor_key = f"close-priya-{run}"
if [r["idempotency_key"] for r in harbor_rows].count(harbor_key) != 1:
    sys.exit(f"Harbor retry duplicated {harbor_key}")
if [r["idempotency_key"] for r in kiln_rows].count(harbor_key) != 1:
    sys.exit("Kiln did not accept the same key on its own fund")
if [r["seq"] for r in harbor_rows] != list(range(1, len(harbor_rows) + 1)):
    sys.exit(f"Harbor seq: {harbor_rows}")
if [r["seq"] for r in kiln_rows] != list(range(1, len(kiln_rows) + 1)):
    sys.exit(f"Kiln seq: {kiln_rows}")
print("\n  check: Harbor and Kiln owners match, and the two funds do not share entries")
PY

show_history "$FUND" "Northwind Collective"
show_history "$HARBOR" "Harbor SPV"
show_history "$KILN" "Kiln Collective"

echo
echo "** smoke ok **"
