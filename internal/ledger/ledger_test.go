package ledger

import (
	"errors"
	"fmt"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/AlanL0/fund-ownership-ledger/internal/domain"
)

func newAt(t *testing.T, recorded string) *Ledger {
	t.Helper()
	at, err := time.Parse(time.RFC3339, recorded)
	if err != nil {
		t.Fatal(err)
	}
	return New(func() time.Time { return at })
}

func fundWith(t *testing.T, l *Ledger, adaUnits int64) (fundID, ada, ben, cho string) {
	t.Helper()
	f, err := l.CreateFund("Northwind Collective", 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	adaInv, err := l.RegisterInvestor("Ada")
	if err != nil {
		t.Fatal(err)
	}
	benInv, err := l.RegisterInvestor("Ben")
	if err != nil {
		t.Fatal(err)
	}
	choInv, err := l.RegisterInvestor("Cho")
	if err != nil {
		t.Fatal(err)
	}
	if adaUnits > 0 {
		if _, _, err := l.Issue(IssueCmd{
			FundID: f.ID, InvestorID: adaInv.ID, Units: adaUnits,
			Effective: "2024-01-01", IdempotencyKey: "seed-ada", Actor: "ops",
		}); err != nil {
			t.Fatal(err)
		}
	}
	return f.ID, adaInv.ID, benInv.ID, choInv.ID
}

func TestIssue(t *testing.T) {
	l := newAt(t, "2026-01-01T00:00:00Z")
	fundID, ada, _, _ := fundWith(t, l, 0)
	e, replay, err := l.Issue(IssueCmd{
		FundID: fundID, InvestorID: ada, Units: 600_000,
		Effective: "2024-03-01", IdempotencyKey: "issue-ada", Actor: "ops",
	})
	if err != nil || replay {
		t.Fatalf("issue: replay=%v err=%v", replay, err)
	}
	if e.Kind != kindIssue || e.Seq != 1 || e.EffectivePrecision != domain.PrecisionDay {
		t.Fatalf("entry: %+v", e)
	}
	if e.Postings[0].Units != -600_000 || e.Postings[1].Units != 600_000 {
		t.Fatalf("postings: %+v", e.Postings)
	}
	if e.Postings[0].Units+e.Postings[1].Units != 0 {
		t.Fatal("postings do not balance")
	}
	own, err := l.Owners(fundID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if own.UnissuedUnits != 400_000 || len(own.Owners) != 1 || own.Owners[0].Units != 600_000 {
		t.Fatalf("owners: %+v", own)
	}
	checkFund(t, l, fundID)
}

func TestTransfer(t *testing.T) {
	l := newAt(t, "2026-01-01T00:00:00Z")
	fundID, ada, _, cho := fundWith(t, l, 600_000)
	e, replay, err := l.Transfer(TransferCmd{
		FundID: fundID, FromInvestorID: ada, ToInvestorID: cho, Units: 100_000,
		Effective: "2024-06-15T14:30:05Z", IdempotencyKey: "xfer-1", Actor: "ops",
	})
	if err != nil || replay {
		t.Fatalf("transfer: replay=%v err=%v", replay, err)
	}
	if e.Kind != kindTransfer || e.EffectivePrecision != domain.PrecisionSecond {
		t.Fatalf("entry: %+v", e)
	}
	own := mustOwners(t, l, fundID, "2024-06-15T14:30:05Z")
	got := ownerUnits(own)
	if got["Ada"] != 500_000 || got["Cho"] != 100_000 {
		t.Fatalf("owners: %+v", own.Owners)
	}
	checkFund(t, l, fundID)
}

func TestReversal(t *testing.T) {
	l := newAt(t, "2026-01-01T00:00:00Z")
	fundID, ada, _, cho := fundWith(t, l, 600_000)
	moved, _, err := l.Transfer(TransferCmd{
		FundID: fundID, FromInvestorID: ada, ToInvestorID: cho, Units: 100_000,
		Effective: "2024-06-15T14:30:05Z", IdempotencyKey: "xfer-1", Actor: "ops",
	})
	if err != nil {
		t.Fatal(err)
	}
	before := historyIDs(t, l, fundID)
	rev, replay, err := l.Reverse(ReverseCmd{
		EntryID: moved.ID, Effective: "2024-06-16", IdempotencyKey: "rev-1", Actor: "ops",
	})
	if err != nil || replay {
		t.Fatalf("reverse: replay=%v err=%v", replay, err)
	}
	if rev.ReversesEntryID != moved.ID || rev.Kind != kindReversal {
		t.Fatalf("reversal: %+v", rev)
	}
	if rev.Postings[0].Units != -moved.Postings[0].Units || rev.Postings[1].Units != -moved.Postings[1].Units {
		t.Fatalf("opposite postings: orig %+v rev %+v", moved.Postings, rev.Postings)
	}
	after := historyIDs(t, l, fundID)
	if len(after) != len(before)+1 || after[0] != before[0] || after[1] != moved.ID {
		t.Fatalf("original left the history: before %v after %v", before, after)
	}
	// The transfer still stands on its effective second. The reversal is the next day.
	mid := ownerUnits(mustOwners(t, l, fundID, "2024-06-15T14:30:05Z"))
	if mid["Ada"] != 500_000 || mid["Cho"] != 100_000 {
		t.Fatalf("as-of transfer: %v", mid)
	}
	end := ownerUnits(mustOwners(t, l, fundID, "2024-06-16"))
	if end["Ada"] != 600_000 || end["Cho"] != 0 {
		t.Fatalf("as-of reversal: %v", end)
	}
	checkFund(t, l, fundID)
}

func TestReverseTwiceAndReversalOfReversalDoNotWrite(t *testing.T) {
	l := newAt(t, "2026-01-01T00:00:00Z")
	fundID, _, _, _ := fundWith(t, l, 100)
	issued := historyIDs(t, l, fundID)[0]
	rev, _, err := l.Reverse(ReverseCmd{
		EntryID: issued, Effective: "2024-02-01", IdempotencyKey: "rev-1", Actor: "ops",
	})
	if err != nil {
		t.Fatal(err)
	}
	baseline := takeSnap(l, fundID)
	_, _, err = l.Reverse(ReverseCmd{
		EntryID: issued, Effective: "2024-02-01", IdempotencyKey: "rev-2", Actor: "ops",
	})
	if !errors.Is(err, domain.ErrAlreadyReversed) {
		t.Fatalf("second reversal: %v", err)
	}
	_, _, err = l.Reverse(ReverseCmd{
		EntryID: rev.ID, Effective: "2024-02-02", IdempotencyKey: "rev-3", Actor: "ops",
	})
	if !errors.Is(err, domain.ErrNotReversible) {
		t.Fatalf("reversal of reversal: %v", err)
	}
	if got := takeSnap(l, fundID); !sameSnap(baseline, got) {
		t.Fatalf("state changed\nbefore %+v\nafter  %+v", baseline, got)
	}
}

func TestInvalidCommandsDoNotChangeState(t *testing.T) {
	l := newAt(t, "2026-01-01T00:00:00Z")
	fundID, ada, ben, cho := fundWith(t, l, 100)
	baseline := takeSnap(l, fundID)

	attempts := []struct {
		name string
		run  func() error
	}{
		{"zero units", func() error {
			_, _, err := l.Issue(IssueCmd{FundID: fundID, InvestorID: ada, Units: 0, Effective: "2024-03-01", IdempotencyKey: "bad-zero", Actor: "ops"})
			return err
		}},
		{"negative units", func() error {
			_, _, err := l.Transfer(TransferCmd{FundID: fundID, FromInvestorID: ada, ToInvestorID: ben, Units: -5, Effective: "2024-03-01", IdempotencyKey: "bad-neg", Actor: "ops"})
			return err
		}},
		{"unknown fund", func() error {
			_, _, err := l.Issue(IssueCmd{FundID: "missing", InvestorID: ada, Units: 1, Effective: "2024-03-01", IdempotencyKey: "bad-fund", Actor: "ops"})
			return err
		}},
		{"unknown investor", func() error {
			_, _, err := l.Issue(IssueCmd{FundID: fundID, InvestorID: "missing", Units: 1, Effective: "2024-03-01", IdempotencyKey: "bad-inv", Actor: "ops"})
			return err
		}},
		{"treasury as investor", func() error {
			_, _, err := l.Transfer(TransferCmd{FundID: fundID, FromInvestorID: domain.TreasuryID, ToInvestorID: ada, Units: 1, Effective: "2024-03-01", IdempotencyKey: "bad-tre", Actor: "ops"})
			return err
		}},
		{"transfer to self", func() error {
			_, _, err := l.Transfer(TransferCmd{FundID: fundID, FromInvestorID: ada, ToInvestorID: ada, Units: 1, Effective: "2024-03-01", IdempotencyKey: "bad-self", Actor: "ops"})
			return err
		}},
		{"more units than held", func() error {
			_, _, err := l.Transfer(TransferCmd{FundID: fundID, FromInvestorID: ada, ToInvestorID: ben, Units: 101, Effective: "2026-01-01T00:00:00Z", IdempotencyKey: "bad-over", Actor: "ops"})
			return err
		}},
		{"future effective", func() error {
			_, _, err := l.Transfer(TransferCmd{FundID: fundID, FromInvestorID: ada, ToInvestorID: ben, Units: 1, Effective: "2027-01-01", IdempotencyKey: "bad-future", Actor: "ops"})
			return err
		}},
		{"fractional second", func() error {
			_, _, err := l.Issue(IssueCmd{FundID: fundID, InvestorID: cho, Units: 1, Effective: "2024-03-01T00:00:00.5Z", IdempotencyKey: "bad-frac", Actor: "ops"})
			return err
		}},
		{"empty key", func() error {
			_, _, err := l.Issue(IssueCmd{FundID: fundID, InvestorID: ada, Units: 1, Effective: "2024-03-01", Actor: "ops"})
			return err
		}},
		{"empty actor", func() error {
			_, _, err := l.Issue(IssueCmd{FundID: fundID, InvestorID: ada, Units: 1, Effective: "2024-03-01", IdempotencyKey: "bad-actor", Actor: " "})
			return err
		}},
		{"unknown reversal", func() error {
			_, _, err := l.Reverse(ReverseCmd{EntryID: "missing", Effective: "2024-04-01", IdempotencyKey: "bad-rev", Actor: "ops"})
			return err
		}},
		{"same key different body", func() error {
			_, _, err := l.Issue(IssueCmd{FundID: fundID, InvestorID: ada, Units: 50, Effective: "2024-01-01", IdempotencyKey: "seed-ada", Actor: "ops"})
			return err
		}},
	}

	for pass := 0; pass < 2; pass++ {
		for _, attempt := range attempts {
			err := attempt.run()
			if err == nil {
				t.Fatalf("pass %d %s succeeded", pass, attempt.name)
			}
			if got := takeSnap(l, fundID); !sameSnap(baseline, got) {
				t.Fatalf("pass %d %s changed state\nbefore %+v\nafter  %+v", pass, attempt.name, baseline, got)
			}
		}
	}
	// The overdraft must be the insufficient-units code, not a history rewrite.
	_, _, err := l.Transfer(TransferCmd{
		FundID: fundID, FromInvestorID: ada, ToInvestorID: ben, Units: 101,
		Effective: "2026-01-01T00:00:00Z", IdempotencyKey: "bad-over-code", Actor: "ops",
	})
	if !errors.Is(err, domain.ErrInsufficientUnits) {
		t.Fatalf("overdraft error: %v", err)
	}
	if got := takeSnap(l, fundID); !sameSnap(baseline, got) {
		t.Fatal("overdraft changed state")
	}
}

func TestRetryReturnsOriginalEntry(t *testing.T) {
	l := newAt(t, "2026-01-01T00:00:00Z")
	fundID, ada, ben, cho := fundWith(t, l, 0)

	first, replay, err := l.Issue(IssueCmd{
		FundID: fundID, InvestorID: ada, Units: 600_000,
		Effective: "2024-03-01", IdempotencyKey: "issue-ada", Actor: "ops",
	})
	if err != nil || replay {
		t.Fatal(err, replay)
	}
	second, replay, err := l.Issue(IssueCmd{
		FundID: fundID, InvestorID: ada, Units: 600_000,
		Effective: "2024-03-01", IdempotencyKey: "issue-ada", Actor: "ops",
	})
	if err != nil || !replay || second.ID != first.ID || second.Seq != first.Seq {
		t.Fatalf("issue retry: replay=%v err=%v first=%s second=%s", replay, err, first.ID, second.ID)
	}

	moved, _, err := l.Transfer(TransferCmd{
		FundID: fundID, FromInvestorID: ada, ToInvestorID: cho, Units: 10,
		Effective: "2024-04-01", IdempotencyKey: "xfer", Actor: "ops",
	})
	if err != nil {
		t.Fatal(err)
	}
	again, replay, err := l.Transfer(TransferCmd{
		FundID: fundID, FromInvestorID: ada, ToInvestorID: cho, Units: 10,
		Effective: "2024-04-01", IdempotencyKey: "xfer", Actor: "ops",
	})
	if err != nil || !replay || again.ID != moved.ID {
		t.Fatalf("transfer retry: %+v replay=%v err=%v", again, replay, err)
	}

	rev, _, err := l.Reverse(ReverseCmd{
		EntryID: moved.ID, Effective: "2024-05-01", IdempotencyKey: "rev", Actor: "ops",
	})
	if err != nil {
		t.Fatal(err)
	}
	revAgain, replay, err := l.Reverse(ReverseCmd{
		EntryID: moved.ID, Effective: "2024-05-01", IdempotencyKey: "rev", Actor: "ops",
	})
	if err != nil || !replay || revAgain.ID != rev.ID {
		t.Fatalf("reversal retry: %+v replay=%v err=%v", revAgain, replay, err)
	}

	reqs, err := l.Requests(fundID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 3 {
		t.Fatalf("requests: %+v", reqs)
	}
	own := ownerUnits(mustOwners(t, l, fundID, ""))
	if own["Ada"] != 600_000 || own["Cho"] != 0 || own["Ben"] != 0 {
		t.Fatalf("balances after retries: %v (ben %s)", own, ben)
	}
	checkFund(t, l, fundID)
}

func TestConcurrentRetryIssuesOnce(t *testing.T) {
	l := newAt(t, "2026-01-01T00:00:00Z")
	fundID, ada, _, _ := fundWith(t, l, 0)
	const n = 32
	type result struct {
		e      Entry
		replay bool
		err    error
	}
	out := make([]result, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			e, replay, err := l.Issue(IssueCmd{
				FundID: fundID, InvestorID: ada, Units: 25,
				Effective: "2024-03-01", IdempotencyKey: "same-key", Actor: "ops",
			})
			out[i] = result{e, replay, err}
		}(i)
	}
	wg.Wait()
	var originals int
	var id string
	for _, r := range out {
		if r.err != nil {
			t.Fatal(r.err)
		}
		if id == "" {
			id = r.e.ID
		}
		if r.e.ID != id || r.e.Seq != 1 {
			t.Fatalf("divergent entry: %+v", r.e)
		}
		if !r.replay {
			originals++
		}
	}
	if originals != 1 {
		t.Fatalf("originals = %d, want 1", originals)
	}
	own := ownerUnits(mustOwners(t, l, fundID, ""))
	if own["Ada"] != 25 {
		t.Fatalf("ada units = %d", own["Ada"])
	}
	reqs, err := l.Requests(fundID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 1 {
		t.Fatalf("requests = %d", len(reqs))
	}
	checkFund(t, l, fundID)
}

func TestConcurrentTransfersDoNotOverdraw(t *testing.T) {
	l := newAt(t, "2026-01-01T00:00:00Z")
	f, err := l.CreateFund("Northwind Collective", 10)
	if err != nil {
		t.Fatal(err)
	}
	ada, err := l.RegisterInvestor("Ada")
	if err != nil {
		t.Fatal(err)
	}
	ben, err := l.RegisterInvestor("Ben")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Issue(IssueCmd{
		FundID: f.ID, InvestorID: ada.ID, Units: 10,
		Effective: "2024-01-01", IdempotencyKey: "seed", Actor: "ops",
	}); err != nil {
		t.Fatal(err)
	}
	const n = 20
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, errs[i] = l.Transfer(TransferCmd{
				FundID: f.ID, FromInvestorID: ada.ID, ToInvestorID: ben.ID, Units: 10,
				Effective: "2024-02-01", IdempotencyKey: fmt.Sprintf("race-%d", i), Actor: "ops",
			})
		}(i)
	}
	wg.Wait()
	var ok int
	for _, err := range errs {
		if err == nil {
			ok++
			continue
		}
		if !errors.Is(err, domain.ErrInsufficientUnits) && !errors.Is(err, domain.ErrNegativeHistory) {
			t.Fatal(err)
		}
	}
	if ok != 1 {
		t.Fatalf("successes = %d, want 1", ok)
	}
	own := ownerUnits(mustOwners(t, l, f.ID, ""))
	if own["Ada"] != 0 || own["Ben"] != 10 {
		t.Fatalf("owners %v", own)
	}
	cur, err := l.Owners(f.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cur.IssuedUnits+cur.UnissuedUnits != 10 {
		t.Fatalf("supply split: %+v", cur)
	}
	checkFund(t, l, f.ID)
}

func TestSameRecordedSecondOrdersBySeq(t *testing.T) {
	l := newAt(t, "2026-01-01T00:00:00Z")
	fundID, ada, ben, _ := fundWith(t, l, 0)
	first, _, err := l.Issue(IssueCmd{
		FundID: fundID, InvestorID: ada, Units: 1,
		Effective: "2024-03-01", IdempotencyKey: "a", Actor: "ops",
	})
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := l.Issue(IssueCmd{
		FundID: fundID, InvestorID: ben, Units: 1,
		Effective: "2024-03-01", IdempotencyKey: "b", Actor: "ops",
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.RecordedAt != second.RecordedAt {
		t.Fatalf("clock was frozen, recorded %s vs %s", first.RecordedAt, second.RecordedAt)
	}
	if first.Seq != 1 || second.Seq != 2 {
		t.Fatalf("seq %d %d", first.Seq, second.Seq)
	}
	hist, err := l.History(fundID)
	if err != nil {
		t.Fatal(err)
	}
	if hist[0].ID != first.ID || hist[1].ID != second.ID {
		t.Fatal("history did not follow seq")
	}
}

func TestRecordedAtDoesNotMoveBackward(t *testing.T) {
	at := time.Date(2026, 6, 2, 0, 0, 0, 0, time.UTC)
	l := New(func() time.Time { return at })
	f, err := l.CreateFund("Northwind Collective", 100)
	if err != nil {
		t.Fatal(err)
	}
	ada, err := l.RegisterInvestor("Ada")
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := l.Issue(IssueCmd{
		FundID: f.ID, InvestorID: ada.ID, Units: 1,
		Effective: "2024-01-01", IdempotencyKey: "a", Actor: "ops",
	})
	if err != nil {
		t.Fatal(err)
	}
	at = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	second, _, err := l.Issue(IssueCmd{
		FundID: f.ID, InvestorID: ada.ID, Units: 1,
		Effective: "2024-01-02", IdempotencyKey: "b", Actor: "ops",
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.RecordedAt != first.RecordedAt || second.Seq != 2 {
		t.Fatalf("backward clock changed the order evidence: %+v %+v", first, second)
	}
}

func TestBackdatedTransferRejectsNegativeHistory(t *testing.T) {
	l := newAt(t, "2026-01-01T00:00:00Z")
	fundID, ada, _, _ := fundWith(t, l, 0)
	bobInv, err := l.RegisterInvestor("Bob")
	if err != nil {
		t.Fatal(err)
	}
	carolInv, err := l.RegisterInvestor("Carol")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Issue(IssueCmd{
		FundID: fundID, InvestorID: ada, Units: 10,
		Effective: "2024-01-01", IdempotencyKey: "i1", Actor: "ops",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Transfer(TransferCmd{
		FundID: fundID, FromInvestorID: ada, ToInvestorID: bobInv.ID, Units: 10,
		Effective: "2024-06-01", IdempotencyKey: "t1", Actor: "ops",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Issue(IssueCmd{
		FundID: fundID, InvestorID: ada, Units: 10,
		Effective: "2024-08-01", IdempotencyKey: "i2", Actor: "ops",
	}); err != nil {
		t.Fatal(err)
	}
	// Ada currently holds 10, so a current-balance check would allow a transfer of 1.
	// The June transfer already spent the January units, so a July debit of 1 goes negative.
	if got := ownerUnits(mustOwners(t, l, fundID, "")); got["Ada"] != 10 {
		t.Fatalf("precondition ada=%d", got["Ada"])
	}
	baseline := takeSnap(l, fundID)
	_, _, err = l.Transfer(TransferCmd{
		FundID: fundID, FromInvestorID: ada, ToInvestorID: carolInv.ID, Units: 1,
		Effective: "2024-07-01", IdempotencyKey: "backdated", Actor: "ops",
	})
	if !errors.Is(err, domain.ErrNegativeHistory) {
		t.Fatalf("error: %v", err)
	}
	if got := takeSnap(l, fundID); !sameSnap(baseline, got) {
		t.Fatalf("rejected command was stored\nbefore %+v\nafter %+v", baseline, got)
	}
}

func TestWalkthroughAsOf(t *testing.T) {
	l := newAt(t, "2026-12-08T00:00:00Z")
	f, err := l.CreateFund("Northwind Collective", 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	ada, err := l.RegisterInvestor("Ada")
	if err != nil {
		t.Fatal(err)
	}
	ben, err := l.RegisterInvestor("Ben")
	if err != nil {
		t.Fatal(err)
	}
	cho, err := l.RegisterInvestor("Cho")
	if err != nil {
		t.Fatal(err)
	}
	empty := mustOwners(t, l, f.ID, "")
	if empty.UnissuedUnits != 1_000_000 || len(empty.Owners) != 0 {
		t.Fatalf("new fund: %+v", empty)
	}
	issued, _, err := l.Issue(IssueCmd{
		FundID: f.ID, InvestorID: ada.ID, Units: 600_000,
		Effective: "2024-03-01", IdempotencyKey: "issue-ada", Actor: "ops",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, replay, err := l.Issue(IssueCmd{
		FundID: f.ID, InvestorID: ada.ID, Units: 600_000,
		Effective: "2024-03-01", IdempotencyKey: "issue-ada", Actor: "ops",
	}); err != nil || !replay {
		t.Fatalf("retry replay=%v err=%v", replay, err)
	}
	if _, _, err := l.Issue(IssueCmd{
		FundID: f.ID, InvestorID: ben.ID, Units: 400_000,
		Effective: "2024-03-01", IdempotencyKey: "issue-ben", Actor: "ops",
	}); err != nil {
		t.Fatal(err)
	}
	moved, _, err := l.Transfer(TransferCmd{
		FundID: f.ID, FromInvestorID: ada.ID, ToInvestorID: cho.ID, Units: 100_000,
		Effective: "2024-06-15T14:30:05Z", IdempotencyKey: "xfer-cho", Actor: "ops",
	})
	if err != nil {
		t.Fatal(err)
	}

	april := ownerUnits(mustOwners(t, l, f.ID, "2024-04-01"))
	if april["Ada"] != 600_000 || april["Ben"] != 400_000 || april["Cho"] != 0 {
		t.Fatalf("2024-04-01: %v", april)
	}
	morning := ownerUnits(mustOwners(t, l, f.ID, "2024-06-15"))
	if morning["Ada"] != 600_000 || morning["Cho"] != 0 {
		t.Fatalf("start of 2024-06-15, before 14:30:05: %v", morning)
	}
	afternoon := ownerUnits(mustOwners(t, l, f.ID, "2024-06-15T14:30:05Z"))
	if afternoon["Ada"] != 500_000 || afternoon["Ben"] != 400_000 || afternoon["Cho"] != 100_000 {
		t.Fatalf("2024-06-15T14:30:05Z: %v", afternoon)
	}

	baseline := takeSnap(l, f.ID)
	_, _, err = l.Transfer(TransferCmd{
		FundID: f.ID, FromInvestorID: ada.ID, ToInvestorID: ben.ID, Units: 500_001,
		Effective: "2024-06-15T14:30:06Z", IdempotencyKey: "too-many", Actor: "ops",
	})
	if !errors.Is(err, domain.ErrInsufficientUnits) && !errors.Is(err, domain.ErrNegativeHistory) {
		t.Fatalf("overdraft: %v", err)
	}
	if got := takeSnap(l, f.ID); !sameSnap(baseline, got) {
		t.Fatal("overdraft changed state")
	}

	if _, _, err := l.Reverse(ReverseCmd{
		EntryID: moved.ID, Effective: "2024-06-16", IdempotencyKey: "undo-xfer", Actor: "ops",
	}); err != nil {
		t.Fatal(err)
	}
	still := ownerUnits(mustOwners(t, l, f.ID, "2024-06-15T14:30:05Z"))
	if still["Cho"] != 100_000 || still["Ada"] != 500_000 {
		t.Fatalf("reversal must not rewrite the transfer instant: %v", still)
	}
	nextDay := ownerUnits(mustOwners(t, l, f.ID, "2024-06-16"))
	if nextDay["Ada"] != 600_000 || nextDay["Ben"] != 400_000 || nextDay["Cho"] != 0 {
		t.Fatalf("2024-06-16: %v", nextDay)
	}
	if issued.Seq != 1 {
		t.Fatalf("first seq: %d", issued.Seq)
	}
	checkFund(t, l, f.ID)
}

func TestReadersDuringWrites(t *testing.T) {
	l := newAt(t, "2026-01-01T00:00:00Z")
	f, err := l.CreateFund("Northwind Collective", 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	ada, err := l.RegisterInvestor("Ada")
	if err != nil {
		t.Fatal(err)
	}
	ben, err := l.RegisterInvestor("Ben")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Issue(IssueCmd{
		FundID: f.ID, InvestorID: ada.ID, Units: 500_000,
		Effective: "2024-01-01", IdempotencyKey: "ada", Actor: "ops",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.Issue(IssueCmd{
		FundID: f.ID, InvestorID: ben.ID, Units: 500_000,
		Effective: "2024-01-01", IdempotencyKey: "ben", Actor: "ops",
	}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for r := 0; r < 2; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				if _, err := l.Owners(f.ID, nil); err != nil {
					t.Error(err)
					return
				}
				if _, err := l.History(f.ID); err != nil {
					t.Error(err)
					return
				}
				if _, err := l.Requests(f.ID); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			from, to := ada.ID, ben.ID
			if i%2 == 1 {
				from, to = ben.ID, ada.ID
			}
			if _, _, err := l.Transfer(TransferCmd{
				FundID: f.ID, FromInvestorID: from, ToInvestorID: to, Units: 1,
				Effective: "2024-02-01", IdempotencyKey: fmt.Sprintf("m-%d", i), Actor: "ops",
			}); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	wg.Wait()
	own := ownerUnits(mustOwners(t, l, f.ID, ""))
	if own["Ada"] != 500_000 || own["Ben"] != 500_000 {
		t.Fatalf("owners after round trips: %v", own)
	}
	checkFund(t, l, f.ID)
}

type snap struct {
	entries  int
	requests int
	pos      map[string]int64
}

func takeSnap(l *Ledger, fundID string) snap {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, rec := range l.requests {
		if rec.fundID == fundID {
			n++
		}
	}
	return snap{entries: len(l.entries[fundID]), requests: n, pos: maps.Clone(l.positions[fundID])}
}

func sameSnap(a, b snap) bool {
	return a.entries == b.entries && a.requests == b.requests && maps.Equal(a.pos, b.pos)
}

func checkFund(t *testing.T, l *Ledger, fundID string) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	f, ok := l.funds[fundID]
	if !ok {
		t.Fatal("missing fund")
	}
	got, err := l.fold(f, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, l.positions[fundID]) {
		t.Fatalf("positions drifted\nstored %v\nfold   %v", l.positions[fundID], got)
	}
	var sum int64
	for _, units := range got {
		sum += units
	}
	if sum != f.authorized {
		t.Fatalf("sum %d authorized %d", sum, f.authorized)
	}
	entries := l.entries[fundID]
	reqs := 0
	for _, rec := range l.requests {
		if rec.fundID == fundID {
			reqs++
		}
	}
	if reqs != len(entries) {
		t.Fatalf("requests %d entries %d", reqs, len(entries))
	}
	for i, e := range entries {
		if e.seq != int64(i+1) {
			t.Fatalf("seq gap at %d: %d", i, e.seq)
		}
		if e.postings[0].units+e.postings[1].units != 0 {
			t.Fatalf("unbalanced entry %s", e.id)
		}
		if i > 0 && e.recorded.Before(entries[i-1].recorded) {
			t.Fatal("recorded_at moved backward")
		}
	}
}

func mustOwners(t *testing.T, l *Ledger, fundID, asOf string) Ownership {
	t.Helper()
	var eff *domain.Effective
	if asOf != "" {
		parsed, err := domain.ParseEffective(asOf)
		if err != nil {
			t.Fatal(err)
		}
		eff = &parsed
	}
	own, err := l.Owners(fundID, eff)
	if err != nil {
		t.Fatal(err)
	}
	return own
}

func ownerUnits(own Ownership) map[string]int64 {
	out := map[string]int64{}
	for _, o := range own.Owners {
		out[o.Name] = o.Units
	}
	return out
}

func historyIDs(t *testing.T, l *Ledger, fundID string) []string {
	t.Helper()
	hist, err := l.History(fundID)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(hist))
	for i, e := range hist {
		ids[i] = e.ID
	}
	return ids
}
