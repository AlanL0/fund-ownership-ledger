// Package ledger is an in-memory system of record for fund unit ownership.
//
// One mutex covers every read and every write. The journal only grows.
// A failed command returns before anything is appended. seq is the acceptance
// order. recorded_at is the UTC second of acceptance, and it does not move
// backward. effective_at is when ownership changes, and it may be earlier.
package ledger

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/bits"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AlanL0/fund-ownership-ledger/internal/domain"
)

const (
	kindIssue    = "issue"
	kindTransfer = "transfer"
	kindReversal = "reversal"
)

// errConservation means a posting pair or a replay broke the unit total.
// It is a programming fault, not a client error.
var errConservation = errors.New("conservation")

// Ledger stores funds, investors, the journal, and the accepted-request log.
type Ledger struct {
	mu sync.Mutex

	now   func() time.Time
	newID func() string

	funds     map[string]fund
	investors map[string]investor
	entries   map[string][]entry
	index     map[string]loc
	requests  map[string]request
	reversed  map[string]string
	nextSeq   map[string]int64
	lastRec   map[string]time.Time
}

type fund struct {
	id         string
	name       string
	authorized int64
}

type investor struct {
	id   string
	name string
}

type posting struct {
	account string
	units   int64
}

type entry struct {
	id        string
	fundID    string
	kind      string
	effective domain.Effective
	recorded  time.Time
	seq       int64
	actor     string
	memo      string
	key       string
	reverses  string
	postings  [2]posting
}

type loc struct {
	fundID string
	i      int
}

type request struct {
	fundID  string
	key     string
	hash    string
	entryID string
}

// Fund is a vehicle with a fixed unit supply.
type Fund struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	AuthorizedUnits int64  `json:"authorized_units"`
}

// Investor is a person or entity that can hold units.
type Investor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Posting is one side of a balanced entry. The two sides of an entry sum to zero.
type Posting struct {
	AccountID string `json:"account_id"`
	Units     int64  `json:"units"`
}

// Entry is an immutable journal record.
type Entry struct {
	ID                 string    `json:"entry_id"`
	FundID             string    `json:"fund_id"`
	Kind               string    `json:"kind"`
	EffectiveAt        string    `json:"effective_at"`
	EffectivePrecision string    `json:"effective_precision"`
	RecordedAt         string    `json:"recorded_at"`
	Seq                int64     `json:"seq"`
	Actor              string    `json:"actor"`
	Memo               string    `json:"memo,omitempty"`
	IdempotencyKey     string    `json:"idempotency_key"`
	ReversesEntryID    string    `json:"reverses_entry_id,omitempty"`
	Postings           []Posting `json:"postings"`
}

// Transaction is one accepted entry, named for a person reading the fund.
// From is the account whose units decreased. To is the account that received them.
// The list is acceptance order. EffectiveAt is when ownership changes.
// RecordedAt is when the ledger accepted the entry.
type Transaction struct {
	Seq                int64  `json:"seq"`
	EntryID            string `json:"entry_id"`
	Kind               string `json:"kind"`
	Units              int64  `json:"units"`
	FromID             string `json:"from_id"`
	FromName           string `json:"from_name"`
	ToID               string `json:"to_id"`
	ToName             string `json:"to_name"`
	EffectiveAt        string `json:"effective_at"`
	EffectivePrecision string `json:"effective_precision"`
	RecordedAt         string `json:"recorded_at"`
	Actor              string `json:"actor"`
	Memo               string `json:"memo,omitempty"`
	ReversesEntryID    string `json:"reverses_entry_id,omitempty"`
	ReversesSeq        int64  `json:"reverses_seq,omitempty"`
}

// Request is one accepted command, in acceptance order.
type Request struct {
	IdempotencyKey string `json:"idempotency_key"`
	RequestHash    string `json:"request_hash"`
	Seq            int64  `json:"seq"`
	RecordedAt     string `json:"recorded_at"`
	EntryID        string `json:"entry_id"`
}

// Owner is an investor with a positive balance.
// Percent is that investor's units divided by the fund's authorized units.
type Owner struct {
	InvestorID string `json:"investor_id"`
	Name       string `json:"name"`
	Units      int64  `json:"units"`
	Percent    string `json:"percent"`
}

// Ownership is who holds the issued units at a moment.
type Ownership struct {
	FundID          string  `json:"fund_id"`
	Scope           string  `json:"scope"`
	AsOf            string  `json:"as_of,omitempty"`
	AuthorizedUnits int64   `json:"authorized_units"`
	IssuedUnits     int64   `json:"issued_units"`
	UnissuedUnits   int64   `json:"unissued_units"`
	IssuedPercent   string  `json:"issued_percent"`
	Owners          []Owner `json:"owners"`
}

// IssueCmd buys units from the fund.
type IssueCmd struct {
	FundID         string
	InvestorID     string
	Units          int64
	Effective      string
	IdempotencyKey string
	Actor          string
	Memo           string
}

// TransferCmd moves units between investors.
type TransferCmd struct {
	FundID         string
	FromInvestorID string
	ToInvestorID   string
	Units          int64
	Effective      string
	IdempotencyKey string
	Actor          string
	Memo           string
}

// ReverseCmd appends the opposite of an entry. The original stays.
type ReverseCmd struct {
	EntryID        string
	Effective      string
	IdempotencyKey string
	Actor          string
	Memo           string
}

// New returns an empty ledger. now may be nil, in which case the clock is time.Now.
// now must not call back into the ledger.
func New(now func() time.Time) *Ledger {
	if now == nil {
		now = time.Now
	}
	return &Ledger{
		now:       now,
		newID:     randomID,
		funds:     map[string]fund{},
		investors: map[string]investor{},
		entries:   map[string][]entry{},
		index:     map[string]loc{},
		requests:  map[string]request{},
		reversed:  map[string]string{},
		nextSeq:   map[string]int64{},
		lastRec:   map[string]time.Time{},
	}
}

// CreateFund opens a fund. Every unit starts in treasury.
func (l *Ledger) CreateFund(name string, authorized int64) (Fund, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	name = strings.TrimSpace(name)
	if name == "" {
		return Fund{}, domain.ErrInvalidName
	}
	if authorized <= 0 {
		return Fund{}, domain.ErrInvalidAmount
	}
	id := l.newID()
	l.funds[id] = fund{id: id, name: name, authorized: authorized}
	l.entries[id] = nil
	return Fund{ID: id, Name: name, AuthorizedUnits: authorized}, nil
}

// RegisterInvestor adds a holder. The same name may be registered twice.
func (l *Ledger) RegisterInvestor(name string) (Investor, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	name = strings.TrimSpace(name)
	if name == "" {
		return Investor{}, domain.ErrInvalidName
	}
	id := l.newID()
	l.investors[id] = investor{id: id, name: name}
	return Investor{ID: id, Name: name}, nil
}

// Issue moves units from treasury to an investor.
func (l *Ledger) Issue(cmd IssueCmd) (Entry, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ready(cmd.IdempotencyKey, cmd.Actor, cmd.Units); err != nil {
		return Entry{}, false, err
	}
	eff, err := domain.ParseEffective(cmd.Effective)
	if err != nil {
		return Entry{}, false, err
	}
	f, ok := l.funds[cmd.FundID]
	if !ok {
		return Entry{}, false, domain.ErrNotFound
	}
	if cmd.InvestorID == domain.TreasuryID {
		return Entry{}, false, domain.ErrInvalidParty
	}
	if _, ok := l.investors[cmd.InvestorID]; !ok {
		return Entry{}, false, domain.ErrNotFound
	}
	hash := requestHash("issue", cmd.FundID, cmd.InvestorID, itoa(cmd.Units), eff.Canon, strings.TrimSpace(cmd.Actor), cmd.Memo)
	if e, replay, err := l.lookup(cmd.FundID, cmd.IdempotencyKey, hash); err != nil || replay {
		return e, replay, err
	}
	return l.commit(f, kindIssue, cmd.IdempotencyKey, hash, strings.TrimSpace(cmd.Actor), cmd.Memo, "", eff, [2]posting{
		{account: domain.TreasuryID, units: -cmd.Units},
		{account: cmd.InvestorID, units: cmd.Units},
	})
}

// Transfer moves units from one investor to another.
func (l *Ledger) Transfer(cmd TransferCmd) (Entry, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ready(cmd.IdempotencyKey, cmd.Actor, cmd.Units); err != nil {
		return Entry{}, false, err
	}
	eff, err := domain.ParseEffective(cmd.Effective)
	if err != nil {
		return Entry{}, false, err
	}
	f, ok := l.funds[cmd.FundID]
	if !ok {
		return Entry{}, false, domain.ErrNotFound
	}
	if cmd.FromInvestorID == cmd.ToInvestorID || cmd.FromInvestorID == domain.TreasuryID || cmd.ToInvestorID == domain.TreasuryID {
		return Entry{}, false, domain.ErrInvalidParty
	}
	if _, ok := l.investors[cmd.FromInvestorID]; !ok {
		return Entry{}, false, domain.ErrNotFound
	}
	if _, ok := l.investors[cmd.ToInvestorID]; !ok {
		return Entry{}, false, domain.ErrNotFound
	}
	hash := requestHash("transfer", cmd.FundID, cmd.FromInvestorID, cmd.ToInvestorID, itoa(cmd.Units), eff.Canon, strings.TrimSpace(cmd.Actor), cmd.Memo)
	if e, replay, err := l.lookup(cmd.FundID, cmd.IdempotencyKey, hash); err != nil || replay {
		return e, replay, err
	}
	return l.commit(f, kindTransfer, cmd.IdempotencyKey, hash, strings.TrimSpace(cmd.Actor), cmd.Memo, "", eff, [2]posting{
		{account: cmd.FromInvestorID, units: -cmd.Units},
		{account: cmd.ToInvestorID, units: cmd.Units},
	})
}

// Reverse appends the opposite postings of an issue or a transfer.
func (l *Ledger) Reverse(cmd ReverseCmd) (Entry, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if strings.TrimSpace(cmd.IdempotencyKey) == "" {
		return Entry{}, false, domain.ErrIdempotencyKey
	}
	if strings.TrimSpace(cmd.Actor) == "" {
		return Entry{}, false, domain.ErrInvalidParty
	}
	eff, err := domain.ParseEffective(cmd.Effective)
	if err != nil {
		return Entry{}, false, err
	}
	loc, ok := l.index[cmd.EntryID]
	if !ok {
		return Entry{}, false, domain.ErrNotFound
	}
	orig := l.entries[loc.fundID][loc.i]
	f := l.funds[orig.fundID]
	hash := requestHash("reversal", orig.fundID, orig.id, eff.Canon, strings.TrimSpace(cmd.Actor), cmd.Memo)
	if e, replay, err := l.lookup(orig.fundID, cmd.IdempotencyKey, hash); err != nil || replay {
		return e, replay, err
	}
	if orig.kind == kindReversal {
		return Entry{}, false, domain.ErrNotReversible
	}
	if _, done := l.reversed[orig.id]; done {
		return Entry{}, false, domain.ErrAlreadyReversed
	}
	opp := [2]posting{
		{account: orig.postings[0].account, units: -orig.postings[0].units},
		{account: orig.postings[1].account, units: -orig.postings[1].units},
	}
	view, replay, err := l.commit(f, kindReversal, cmd.IdempotencyKey, hash, strings.TrimSpace(cmd.Actor), cmd.Memo, orig.id, eff, opp)
	if err != nil {
		return Entry{}, false, err
	}
	l.reversed[orig.id] = view.ID
	return view, replay, nil
}

// Owners folds the journal. asOf nil includes every accepted entry.
// A date or a second includes entries whose effective instant is at or before it.
// IssuedPercent is issued/authorized, two decimal places, half up.
func (l *Ledger) Owners(fundID string, asOf *domain.Effective) (Ownership, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, ok := l.funds[fundID]
	if !ok {
		return Ownership{}, domain.ErrNotFound
	}
	out := Ownership{
		FundID:          fundID,
		AuthorizedUnits: f.authorized,
		Scope:           "current",
	}
	var until *time.Time
	if asOf != nil {
		until = &asOf.At
		out.Scope = "as_of"
		out.AsOf = asOf.Canon
	}
	bal, err := l.fold(f, nil, until)
	if err != nil {
		return Ownership{}, err
	}
	unissued := bal[domain.TreasuryID]
	out.UnissuedUnits = unissued
	out.IssuedUnits = f.authorized - unissued
	out.IssuedPercent = issuedPercent(out.IssuedUnits, f.authorized)
	for id, inv := range l.investors {
		units := bal[id]
		if units <= 0 {
			continue
		}
		out.Owners = append(out.Owners, Owner{
			InvestorID: id,
			Name:       inv.name,
			Units:      units,
			Percent:    issuedPercent(units, f.authorized),
		})
	}
	sort.Slice(out.Owners, func(i, j int) bool {
		if out.Owners[i].Name != out.Owners[j].Name {
			return out.Owners[i].Name < out.Owners[j].Name
		}
		return out.Owners[i].InvestorID < out.Owners[j].InvestorID
	})
	if out.Owners == nil {
		out.Owners = []Owner{}
	}
	return out, nil
}

// History returns the fund's entries in acceptance order.
func (l *Ledger) History(fundID string) ([]Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.funds[fundID]; !ok {
		return nil, domain.ErrNotFound
	}
	src := l.entries[fundID]
	out := make([]Entry, len(src))
	for i, e := range src {
		out[i] = e.view()
	}
	return out, nil
}

// Transactions returns the same entries as History, with investor names and both times.
func (l *Ledger) Transactions(fundID string) ([]Transaction, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.funds[fundID]; !ok {
		return nil, domain.ErrNotFound
	}
	src := l.entries[fundID]
	out := make([]Transaction, len(src))
	for i, e := range src {
		from, to := e.postings[0], e.postings[1]
		if from.units > 0 {
			from, to = to, from
		}
		tx := Transaction{
			Seq:                e.seq,
			EntryID:            e.id,
			Kind:               e.kind,
			Units:              to.units,
			FromID:             from.account,
			FromName:           l.partyName(from.account),
			ToID:               to.account,
			ToName:             l.partyName(to.account),
			EffectiveAt:        e.effective.Canon,
			EffectivePrecision: e.effective.Precision,
			RecordedAt:         formatRecorded(e.recorded),
			Actor:              e.actor,
			Memo:               e.memo,
			ReversesEntryID:    e.reverses,
		}
		if e.reverses != "" {
			if loc, ok := l.index[e.reverses]; ok {
				tx.ReversesSeq = l.entries[loc.fundID][loc.i].seq
			}
		}
		out[i] = tx
	}
	return out, nil
}

func (l *Ledger) partyName(id string) string {
	if id == domain.TreasuryID {
		return domain.TreasuryID
	}
	if inv, ok := l.investors[id]; ok {
		return inv.name
	}
	return id
}

// Requests returns accepted commands in acceptance order.
func (l *Ledger) Requests(fundID string) ([]Request, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.funds[fundID]; !ok {
		return nil, domain.ErrNotFound
	}
	var out []Request
	for _, e := range l.entries[fundID] {
		rec := l.requests[reqKey(fundID, e.key)]
		out = append(out, Request{
			IdempotencyKey: e.key,
			RequestHash:    rec.hash,
			Seq:            e.seq,
			RecordedAt:     formatRecorded(e.recorded),
			EntryID:        e.id,
		})
	}
	if out == nil {
		out = []Request{}
	}
	return out, nil
}

func (l *Ledger) commit(f fund, kind, key, hash, actor, memo, reverses string, eff domain.Effective, posts [2]posting) (Entry, bool, error) {
	if posts[0].units+posts[1].units != 0 || posts[0].units == 0 {
		return Entry{}, false, errConservation
	}
	recorded := l.recordedAt(f.id)
	if eff.At.After(recorded) {
		return Entry{}, false, domain.ErrInvalidTime
	}
	seq := l.nextSeq[f.id] + 1
	e := entry{
		id:        l.newID(),
		fundID:    f.id,
		kind:      kind,
		effective: eff,
		recorded:  recorded,
		seq:       seq,
		actor:     actor,
		memo:      memo,
		key:       key,
		reverses:  reverses,
		postings:  posts,
	}
	if _, err := l.fold(f, &e, nil); err != nil {
		return Entry{}, false, err
	}
	l.entries[f.id] = append(l.entries[f.id], e)
	l.index[e.id] = loc{fundID: f.id, i: len(l.entries[f.id]) - 1}
	l.requests[reqKey(f.id, key)] = request{fundID: f.id, key: key, hash: hash, entryID: e.id}
	l.nextSeq[f.id] = seq
	l.lastRec[f.id] = recorded
	return e.view(), false, nil
}

func (l *Ledger) lookup(fundID, key, hash string) (Entry, bool, error) {
	rec, ok := l.requests[reqKey(fundID, key)]
	if !ok {
		return Entry{}, false, nil
	}
	if rec.hash != hash {
		return Entry{}, false, domain.ErrIdempotencyConflict
	}
	loc := l.index[rec.entryID]
	return l.entries[loc.fundID][loc.i].view(), true, nil
}

// fold replays effective order. extra, when set, is the entry being considered
// and is not stored yet. until, when set, drops later effective instants.
// A negative balance before the latest existing effective instant is history.
// A negative balance otherwise is an insufficient balance.
func (l *Ledger) fold(f fund, extra *entry, until *time.Time) (map[string]int64, error) {
	list := append([]entry{}, l.entries[f.id]...)
	var latest time.Time
	var hasLatest bool
	for _, e := range list {
		if !hasLatest || e.effective.At.After(latest) {
			latest = e.effective.At
			hasLatest = true
		}
	}
	if extra != nil {
		list = append(list, *extra)
	}
	sort.Slice(list, func(i, j int) bool {
		if !list[i].effective.At.Equal(list[j].effective.At) {
			return list[i].effective.At.Before(list[j].effective.At)
		}
		return list[i].seq < list[j].seq
	})
	bal := map[string]int64{domain.TreasuryID: f.authorized}
	for _, e := range list {
		if until != nil && e.effective.At.After(*until) {
			continue
		}
		for _, p := range e.postings {
			next := bal[p.account] + p.units
			if next < 0 {
				if extra == nil {
					return nil, errConservation
				}
				if hasLatest && extra.effective.At.Before(latest) {
					return nil, domain.ErrNegativeHistory
				}
				return nil, domain.ErrInsufficientUnits
			}
			bal[p.account] = next
		}
	}
	var sum int64
	out := map[string]int64{}
	for account, units := range bal {
		sum += units
		if units != 0 || account == domain.TreasuryID {
			out[account] = units
		}
	}
	if sum != f.authorized {
		return nil, errConservation
	}
	return out, nil
}

func (l *Ledger) recordedAt(fundID string) time.Time {
	now := l.now().UTC().Truncate(time.Second)
	if prev, ok := l.lastRec[fundID]; ok && now.Before(prev) {
		return prev
	}
	return now
}

func (e entry) view() Entry {
	return Entry{
		ID:                 e.id,
		FundID:             e.fundID,
		Kind:               e.kind,
		EffectiveAt:        e.effective.Canon,
		EffectivePrecision: e.effective.Precision,
		RecordedAt:         formatRecorded(e.recorded),
		Seq:                e.seq,
		Actor:              e.actor,
		Memo:               e.memo,
		IdempotencyKey:     e.key,
		ReversesEntryID:    e.reverses,
		Postings: []Posting{
			{AccountID: e.postings[0].account, Units: e.postings[0].units},
			{AccountID: e.postings[1].account, Units: e.postings[1].units},
		},
	}
}

func ready(key, actor string, units int64) error {
	if strings.TrimSpace(key) == "" {
		return domain.ErrIdempotencyKey
	}
	if strings.TrimSpace(actor) == "" {
		return domain.ErrInvalidParty
	}
	if units <= 0 {
		return domain.ErrInvalidAmount
	}
	return nil
}

func reqKey(fundID, key string) string {
	return fundID + "\x00" + key
}

func requestHash(parts ...string) string {
	h := sha256.New()
	var n [8]byte
	for _, p := range parts {
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func formatRecorded(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05Z")
}

// issuedPercent is issued/authorized as a percentage with two decimal places.
// Half rounds away from zero. The units stay integers; the scale is 10,000.
func issuedPercent(issued, authorized int64) string {
	if authorized <= 0 || issued <= 0 {
		return "0.00"
	}
	if issued >= authorized {
		return "100.00"
	}
	const scale = 10000
	hi, lo := bits.Mul64(uint64(issued), scale)
	lo, carry := bits.Add64(lo, uint64(authorized)/2, 0)
	hi, _ = bits.Add64(hi, 0, carry)
	quo, _ := bits.Div64(hi, lo, uint64(authorized))
	bps := int64(quo)
	return fmt.Sprintf("%d.%02d", bps/100, bps%100)
}

func itoa(n int64) string {
	return fmt.Sprintf("%d", n)
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
