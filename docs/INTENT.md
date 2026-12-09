# Intent

## 1. Interpretation and scope

The product answers who owns the fund. Payouts, tax documents, and regulatory reports depend on that answer. I read "trust how it got there" as three rules. History is never edited. Every change keeps its evidence. An earlier effective date is not the day the entry was booked.

Built: a fund with a fixed number of units, investors, issuance, transfer, and reversal. Ownership can be read now, on a civil date, or at a UTC second. The journal is append-only. A named transaction list says who moved units, when it took effect, and when it was recorded. Repeating an accepted command does not move units twice.

Left out, and why:

- Database, login, and UI. The assignment does not expect them. The record lives in memory and dies with the process.
- Prices and payments. They explain money. They do not decide who holds the units.
- Approvals, restrictions, and eligibility. Those decide whether a transfer may happen. This ledger records a transfer that did.
- Changing the authorized supply after opening. The context is a fixed number of units.
- Asking what the books showed on the day an entry was recorded. Each entry stores that time. Ownership is asked by effective time only.

## 2. Data model and invariants

A fund has a name, a fixed total, and an append-only journal. Investors are global. A name is trimmed and not unique, so the same name twice is two investors. Creating a fund or an investor is not a journal entry and is not idempotent. A retried create is a second record.

Unissued units sit in treasury. Treasury is not an investor. An issue moves units from treasury to an investor. A transfer is between investors and cannot touch treasury. A reversal appends the opposite postings and points at the original, which stays. An entry can be reversed once. A reversal cannot. Units return to treasury only by reversing a whole entry.

Every entry is two postings that sum to zero. Units are integers. Effective time is a civil date, the start of that UTC day, or an exact UTC second. Offsets and fractional seconds are rejected. It may precede the fund. It may not fall after the recorded time. Recorded time is the UTC second of acceptance and does not move backward. Sequence numbers start at 1 per fund and do not skip. That is acceptance order. Ownership order is effective time, then sequence number.

Balances are not stored. A read folds the journal. Owners are investors with a positive balance, sorted by name. A zero row is omitted. Each percentage is that investor's units over the authorized total, two decimals, halves rounded up. It is not a share of units outstanding. Raw history uses account ids. The transaction list names the investors.

These always hold:

1. Investor balances plus unissued units equal the authorized total. Both sides of an entry are written together, or not at all.
2. No balance goes negative in effective order. A shortfall before the latest effective time is `negative_history`. Any other shortfall, including two events in the same second, is `insufficient_units`. A refusal appends nothing.
3. History only grows. A mistake is a new reversal linked to the entry it cancels.
4. One accepted request is one entry. The key is per fund and is shared by issue, transfer, and reversal. The same key and command return the original entry. A different command on that key is `idempotency_conflict`. A rejected command does not keep the key. The same key on two funds is two entries.

## 3. Key decisions

**Memory, not a database.** The assignment allows this and does not ask for durability. One process mutex makes the append atomic. A restart loses the record. The alternative was SQLite. I rejected it. A database was not expected, and the entry shape would not have changed. A durable version appends these same entries and folds them again.

**One mutex, and idempotency stored only on success.** Per-account locks can deadlock, and the order then depends on which account was locked first. One lock caps throughput and makes the sequence number the order. The key is claimed in that locked section only after the command is accepted. Stripe stores the error and returns it on retry. I do not. A wrong amount must not pin the key. Identity is the canonical fields, not the raw JSON. Extra spaces on the actor still match. Extra spaces on the memo do not.

**Two times, not one.** One timestamp is simpler, but a transfer signed on 31 March and entered on 4 April would name the wrong quarter-end owner. The client supplies the effective time. The server supplies the recorded time. A backdated entry is checked through the whole effective order, because today's balance can look fine while an earlier day goes negative.

**Fold on every read.** The alternative was a stored balance map, updated on each write. A stored map can drift from the journal. Folding on read cannot. Every ownership read replays that fund's history.

## 4. Verification

`go test -race ./...` exits 0. It covers a successful issue, transfer, and reversal, with both postings checked. Refusals do not write, and the invalid commands are sent twice: a second reversal, reversing a reversal, an overdraft, a future time, a fractional second, and the same key with a different body. Retries return the original entry. A rejected key can be reused. The same key on two funds is two entries. Thirty-two goroutines issue once. Twenty cannot overdraw the same 10 units. One recorded second is ordered by sequence number, and a backward clock does not move it. A July transfer and a backdated reversal are refused when an earlier day would go negative, even though today's balance would allow them. Northwind is asserted, including Cho at 14:30:05 on 15 June 2024 and the next day's reversal leaving that second in place. Readers run during writes. Folds sum to the authorized total. Percentages 60.00 and 33.33 are checked.

`scripts/smoke.sh` does not start the server. It walks Northwind, Harbor SPV, and Kiln Collective, prints each investor's percentage after every command, and prints the history. The last run exited 0.

## 5. AI usage

Grok researched SPV records and Go locking, and drafted the service, the tests, and an early version of this document. I wrote the plan from the assignment and corrected it before implementation. The first design used SQLite. I rejected that because in-memory storage is allowed and no database is expected.

The tests were drafted with Grok. I used them to check that each command does what it claims, and that a bad command leaves the journal unchanged. I also corrected the display. The percentage belongs on each investor, as units over the authorized total, not as one figure on the fund.

I rewrote this document. These are the claims I will defend.

## 6. What comes next

1. Postgres for the same entries, with the fund row locked and updates and deletes blocked. The balance check still replays effective order.
2. A verified actor and a second approver. A valid command posts immediately today.
3. One investor across their funds, and a frozen snapshot for each distribution.
4. Inheritance, redemption, and unit splits. Specific-unit tax basis is not here.

A restart loses everything. That breaks first. Folding the whole history on every read is next, once one fund has many thousands of entries. Raw history names accounts by id, so that list alone does not show the legal name.
