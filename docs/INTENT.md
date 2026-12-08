# Intent

## 1. Interpretation and scope

Augment pools investors into a fund, usually an SPV, whose ownership is a fixed number of units. The startup's cap table shows the vehicle as one holder. The record operations, tax, and regulators use is the one inside the vehicle: which investors hold the units.

This service is that register. It creates a fund, registers investors, issues units from the fund, transfers units between investors, reverses a posted entry, and reads ownership now or at an earlier effective time. It also returns the journal and the log of accepted requests.

Cash, capital calls, fees, carry, distributions, and K-1 math are out. They need this timeline and they are a different ledger. So are the portfolio company's cap table, KYC, documents, manager approval, a second unit class, fractional units, authentication, a UI, and any database. The assignment allows in-memory storage and does not ask for a database or a deployment. The process is the system of record until it stops.

A partnership has to know when an interest changed, not only who holds it at year end. Under Treas. Reg. § 1.706-4 the default is to close the books when an interest changes, and a transfer can be booked after it became effective. Each entry keeps an effective time and a recorded time.

## 2. Data model and invariants

A fund starts with its whole supply in a treasury account. Treasury is not an investor. An issue, a transfer, and a reversal are the same shape: one journal entry, two postings, quantities sum to zero. An issue debits treasury. A transfer moves units between investors. A reversal appends the opposite postings and points at the original. The original is not edited. An entry can be reversed once. A reversal cannot be reversed.

Units are `int64`. There are no floats. Current positions are the fold of every posting, plus opening treasury. "As of T" uses only entries whose effective instant is at or before T. A date means the start of that UTC day. A timestamp means that UTC second. Sub-second input is rejected.

`recorded_at` is the UTC second the ledger accepted the command, taken under the lock. It does not move backward if the clock steps back. `seq` starts at 1 per fund and increases by one per accepted command. Two entries can share a recorded second. `seq` is the order. Ownership sorts by effective instant, then `seq`.

The request log stores the idempotency key, a hash of the body, `seq`, `recorded_at`, and the entry id. The same key and body return the original entry. The same key and a different body is rejected. A failed command stores nothing.

After every call:

1. An entry's two postings sum to zero, and the amount is positive.
2. At every effective instant, balances sum to the authorized units, treasury included.
3. No balance is negative at any effective instant, including between entries already stored.
4. Entries and accepted requests are append-only.
5. One successful key produces one entry, however many times it arrives.
6. A refusal leaves the journal, the request log, and the positions unchanged.
7. `seq` has no gaps, and `recorded_at` does not decrease along it.
8. A transfer cannot touch treasury. An issue credits a registered investor.

One mutex covers every read and every write. The check and the append finish before the lock is released.

## 3. Key decisions

**Memory, not a database.** The assignment allows it and does not ask for durability. The mutex makes the append atomic. The journal is a slice that only grows. A restart loses the record. A durable version would append these same entries and rebuild positions. It would not need a new shape of entry.

**Treasury, not a mutable cap table and not mint-on-issue.** A balance updated in place can drift from the story of how it got there. Minting on subscription makes issuance a different conservation rule from transfer. With treasury, units are neither created nor destroyed after the fund exists. Unissued supply is a real balance and is reported separately, not as an owner.

**One mutex, and idempotency stored only on success.** Per-account locks can deadlock, and the order then depends on which account was locked first. One lock is a throughput ceiling and a simple proof that `seq` is the order. The key is checked in that same section, before the append. Failures are not stored, so a wrong amount does not pin that key to the error. Concurrent retries of one success key serialize. One append wins.

**A date or a second, plus `recorded_at` and `seq`.** Nanoseconds from the wall clock pretend to an order the business did not give, and two commits can still share a timestamp. A civil date stays a date. The clock says when the command was accepted. It is not the sequence.

## 4. Verification

`go test -race ./...` exits 0, including the concurrent tests.

Each of issue, transfer, and reversal has a success test on both postings. A second reversal writes nothing, and so does reversing a reversal. Invalid commands, including an overdraft, a future time, a fractional second, and the same key with a different body, are sent twice and leave counts and balances unchanged. Retries of each command return the original entry. Thirty-two goroutines with one issue key produce one entry. Twenty goroutines transferring the same 10 units produce one success. A frozen clock shares `recorded_at` across two entries, and history follows `seq`. A clock step backward does not move `recorded_at`. A July debit that today's balance would allow is refused, because a June transfer already spent the earlier units. The README walkthrough is asserted: the start of 15 June 2024 still shows Ada at 600,000, 14:30:05 shows Cho at 100,000, and a reversal the next day does not rewrite that second. Readers run during writes. Positions are rebuilt from the journal and compared to the stored map.

`scripts/smoke.sh` repeats that walkthrough against a process that is already listening. I ran it against `go run ./cmd/ledgerd`. It exited 0.

## 5. AI usage

Grok was used in this session to research SPV ownership records and Go locking practice, and to draft the service, the tests, and this document. The first design used SQLite. That was rejected because the assignment says in-memory storage is fine and no database is expected. The wall clock was not treated as a sufficient order, because two entries can share a recorded second, so `seq` decides. Replace this paragraph with your own account of what you checked by hand before you submit.

## 6. What comes next

The process stops and the record is gone. That breaks first. The next step is an append-only log of these same entries, replayed into the same positions.

Fractional units or a second class break the single `int64` balance. "What had we recorded on the day we filed?" needs a query on `recorded_at`, which is stored and not yet a read of its own. Manager approval breaks the rule that a valid transfer posts immediately. The balance check would run at post time. A second process breaks the mutex. Tax basis on specific units breaks the aggregate balance. Cash in these accounts would mix two units of measure, and the conservation check would lie.
