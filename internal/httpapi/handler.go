// Package httpapi is the HTTP front of the in-memory ledger.
package httpapi

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/AlanL0/fund-ownership-ledger/internal/domain"
	"github.com/AlanL0/fund-ownership-ledger/internal/ledger"
)

// Handler serves the ledger. The process keeps the ledger in memory.
func Handler(l *ledger.Ledger) http.Handler {
	s := &server{ledger: l}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("POST /funds", s.createFund)
	mux.HandleFunc("POST /investors", s.registerInvestor)
	mux.HandleFunc("POST /funds/{fundID}/issues", s.issue)
	mux.HandleFunc("POST /funds/{fundID}/transfers", s.transfer)
	mux.HandleFunc("POST /entries/{entryID}/reversals", s.reverse)
	mux.HandleFunc("GET /funds/{fundID}/owners", s.owners)
	mux.HandleFunc("GET /funds/{fundID}/history", s.history)
	mux.HandleFunc("GET /funds/{fundID}/transactions", s.transactions)
	mux.HandleFunc("GET /funds/{fundID}/requests", s.requests)
	return mux
}

type server struct {
	ledger *ledger.Ledger
}

func (s *server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *server) createFund(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name            string `json:"name"`
		AuthorizedUnits int64  `json:"authorized_units"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, err)
		return
	}
	fund, err := s.ledger.CreateFund(body.Name, body.AuthorizedUnits)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, fund)
}

func (s *server) registerInvestor(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, err)
		return
	}
	inv, err := s.ledger.RegisterInvestor(body.Name)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, inv)
}

func (s *server) issue(w http.ResponseWriter, r *http.Request) {
	var body struct {
		InvestorID string `json:"investor_id"`
		Units      int64  `json:"units"`
		Effective  string `json:"effective"`
		Actor      string `json:"actor"`
		Memo       string `json:"memo"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, err)
		return
	}
	entry, replay, err := s.ledger.Issue(ledger.IssueCmd{
		FundID:         r.PathValue("fundID"),
		InvestorID:     body.InvestorID,
		Units:          body.Units,
		Effective:      body.Effective,
		IdempotencyKey: r.Header.Get("Idempotency-Key"),
		Actor:          body.Actor,
		Memo:           body.Memo,
	})
	writeEntry(w, entry, replay, err)
}

func (s *server) transfer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		From      string `json:"from_investor_id"`
		To        string `json:"to_investor_id"`
		Units     int64  `json:"units"`
		Effective string `json:"effective"`
		Actor     string `json:"actor"`
		Memo      string `json:"memo"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, err)
		return
	}
	entry, replay, err := s.ledger.Transfer(ledger.TransferCmd{
		FundID:         r.PathValue("fundID"),
		FromInvestorID: body.From,
		ToInvestorID:   body.To,
		Units:          body.Units,
		Effective:      body.Effective,
		IdempotencyKey: r.Header.Get("Idempotency-Key"),
		Actor:          body.Actor,
		Memo:           body.Memo,
	})
	writeEntry(w, entry, replay, err)
}

func (s *server) reverse(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Effective string `json:"effective"`
		Actor     string `json:"actor"`
		Memo      string `json:"memo"`
	}
	if err := readJSON(w, r, &body); err != nil {
		writeErr(w, err)
		return
	}
	entry, replay, err := s.ledger.Reverse(ledger.ReverseCmd{
		EntryID:        r.PathValue("entryID"),
		Effective:      body.Effective,
		IdempotencyKey: r.Header.Get("Idempotency-Key"),
		Actor:          body.Actor,
		Memo:           body.Memo,
	})
	writeEntry(w, entry, replay, err)
}

func (s *server) owners(w http.ResponseWriter, r *http.Request) {
	var asOf *domain.Effective
	if raw := r.URL.Query().Get("as_of"); raw != "" {
		parsed, err := domain.ParseEffective(raw)
		if err != nil {
			writeErr(w, err)
			return
		}
		asOf = &parsed
	}
	own, err := s.ledger.Owners(r.PathValue("fundID"), asOf)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, own)
}

func (s *server) history(w http.ResponseWriter, r *http.Request) {
	hist, err := s.ledger.History(r.PathValue("fundID"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": hist})
}

func (s *server) transactions(w http.ResponseWriter, r *http.Request) {
	rows, err := s.ledger.Transactions(r.PathValue("fundID"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"transactions": rows})
}

func (s *server) requests(w http.ResponseWriter, r *http.Request) {
	reqs, err := s.ledger.Requests(r.PathValue("fundID"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": reqs})
}

func writeEntry(w http.ResponseWriter, entry ledger.Entry, replay bool, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	if replay {
		w.Header().Set("Idempotent-Replay", "true")
	}
	writeJSON(w, http.StatusOK, entry)
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return domain.ErrInvalidBody
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Printf("write response: %v", err)
	}
}

func writeErr(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	code := "internal"
	switch {
	case errors.Is(err, domain.ErrNotFound):
		status, code = http.StatusNotFound, domain.ErrNotFound.Error()
	case errors.Is(err, domain.ErrInvalidAmount),
		errors.Is(err, domain.ErrInvalidTime),
		errors.Is(err, domain.ErrInvalidParty),
		errors.Is(err, domain.ErrInvalidName),
		errors.Is(err, domain.ErrInvalidBody),
		errors.Is(err, domain.ErrIdempotencyKey):
		status = http.StatusBadRequest
		code = err.Error()
	case errors.Is(err, domain.ErrIdempotencyConflict):
		status, code = http.StatusConflict, domain.ErrIdempotencyConflict.Error()
	case errors.Is(err, domain.ErrInsufficientUnits),
		errors.Is(err, domain.ErrNegativeHistory),
		errors.Is(err, domain.ErrAlreadyReversed),
		errors.Is(err, domain.ErrNotReversible):
		status = http.StatusUnprocessableEntity
		code = err.Error()
	default:
		log.Printf("ledger: %v", err)
	}
	writeJSON(w, status, map[string]string{"error": code})
}
