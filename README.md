# Fund ownership ledger

An in-memory system of record for who owns a fund, and the journal that got it there. A fund is created with a fixed number of units. Investors buy units from the fund, and later sell units to each other. Every accepted command is one balanced entry. Retries of the same command do not move units twice.

The ledger lives in the process. Stopping the process drops it. There is no database, login, or UI.

The design notes are in [docs/INTENT.md](docs/INTENT.md).

## Build

```sh
go build -o ledgerd ./cmd/ledgerd
```

## Run

```sh
./ledgerd
```

Listens on `:8080`. Set `ADDR` to use another address, for example `ADDR=:9090 ./ledgerd`.

## Test

```sh
go test -race ./...
```

With the server already running:

```sh
./scripts/smoke.sh
```

`BASE_URL` overrides the default `http://127.0.0.1:8080`. The script fails immediately if `/health` is down. The walkthrough dates are in 2024, so the server clock needs to be after 16 June 2024.

## How a write moves

```mermaid
graph LR
  Client["Client or smoke.sh"] --> API["HTTP"]
  API --> Lock["One mutex"]
  Lock --> Check["Key then balances then time"]
  Check -->|reject| NoWrite["Return and append nothing"]
  Check -->|accept| Append["Append the request and the entry"]
  Append --> Read["Fold the journal for balances"]
```

```mermaid
graph TB
  Fund["Fund name and authorized units"] --> Treasury["Treasury holds unissued units"]
  Fund --> Journal["Append-only journal of entries"]
  Journal --> RequestLog["Request log of key hash seq and recorded time"]
  Journal --> Owners["Investor balances folded from the journal"]
```

```mermaid
graph LR
  Effective["Effective time from the client as a date or a second"] --> Entry["Entry and its seq"]
  Recorded["Recorded time set under the lock"] --> Entry
  Entry --> Order["The same second is ordered by seq"]
```

Treasury is where unissued units sit. It is not an owner. A date means the start of that UTC day. A timestamp is that UTC second. `seq` is the order the ledger accepted commands for that fund.

## Walkthrough

The same steps are executed by `scripts/smoke.sh`. This is the shape of the calls and the owner lines they produce. One million units are authorized. Ada buys 600,000 effective `2024-03-01`. Ben buys the other 400,000 that same day. Ada sells 100,000 to Cho effective `2024-06-15T14:30:05Z`.

```sh
curl -s localhost:8080/funds \
  -H 'Content-Type: application/json' \
  -d '{"name":"Northwind Collective","authorized_units":1000000}'

curl -s localhost:8080/investors \
  -H 'Content-Type: application/json' \
  -d '{"name":"Ada"}'

curl -s localhost:8080/funds/$FUND/issues \
  -H 'Content-Type: application/json' \
  -H "Idempotency-Key: issue-ada" \
  -d '{"investor_id":"'"$ADA"'","units":600000,"effective":"2024-03-01","actor":"ops"}'
```

Sending that issue again, with the same key and the same body, returns the original entry and sets `Idempotent-Replay: true`. The request log still has one row for it.

```sh
curl -s "localhost:8080/funds/$FUND/owners?as_of=2024-04-01"
curl -sG "localhost:8080/funds/$FUND/owners" --data-urlencode "as_of=2024-06-15T14:30:05Z"
curl -s "localhost:8080/funds/$FUND/history"
curl -s "localhost:8080/funds/$FUND/requests"
```

| As of | Ada | Ben | Cho | Unissued |
| --- | ---: | ---: | ---: | ---: |
| `2024-04-01` | 600,000 | 400,000 | 0 | 0 |
| `2024-06-15` (the date, start of that UTC day) | 600,000 | 400,000 | 0 | 0 |
| `2024-06-15T14:30:05Z` | 500,000 | 400,000 | 100,000 | 0 |

A transfer of 500,001 from Ada to Ben at `2024-06-15T14:30:06Z` is rejected. Owners stay on the last row. Reversing Cho's purchase effective `2024-06-16` leaves the 14:30:05 row in place and restores Ada to 600,000 from that next day. The original transfer stays in the history.
