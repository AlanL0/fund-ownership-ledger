package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/AlanL0/fund-ownership-ledger/internal/ledger"
)

func TestIssueRetryAndOverdraft(t *testing.T) {
	at, err := time.Parse(time.RFC3339, "2026-01-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(ledger.New(func() time.Time { return at }))

	fund := postJSON(t, h, "/funds", "", map[string]any{"name": "Northwind Collective", "authorized_units": 1000})
	if fund.Code != http.StatusOK {
		t.Fatalf("create fund: %d %s", fund.Code, fund.Body)
	}
	var created struct {
		ID string `json:"id"`
	}
	decode(t, fund, &created)
	inv := postJSON(t, h, "/investors", "", map[string]any{"name": "Ada"})
	var ada struct {
		ID string `json:"id"`
	}
	decode(t, inv, &ada)

	body := map[string]any{"investor_id": ada.ID, "units": 100, "effective": "2024-03-01", "actor": "ops"}
	first := postJSON(t, h, "/funds/"+created.ID+"/issues", "issue-ada", body)
	if first.Code != http.StatusOK {
		t.Fatalf("issue: %d %s", first.Code, first.Body)
	}
	if first.Header.Get("Idempotent-Replay") != "" {
		t.Fatal("first issue was marked as a replay")
	}
	var entry struct {
		ID  string `json:"entry_id"`
		Seq int64  `json:"seq"`
	}
	decode(t, first, &entry)

	second := postJSON(t, h, "/funds/"+created.ID+"/issues", "issue-ada", body)
	if second.Code != http.StatusOK || second.Header.Get("Idempotent-Replay") != "true" {
		t.Fatalf("retry: %d header %q body %s", second.Code, second.Header.Get("Idempotent-Replay"), second.Body)
	}
	var replayed struct {
		ID string `json:"entry_id"`
	}
	decode(t, second, &replayed)
	if replayed.ID != entry.ID {
		t.Fatalf("retry id %s want %s", replayed.ID, entry.ID)
	}

	hist := get(t, h, "/funds/"+created.ID+"/history")
	var journal struct {
		Entries []struct {
			ID string `json:"entry_id"`
		} `json:"entries"`
	}
	decode(t, hist, &journal)
	if len(journal.Entries) != 1 {
		t.Fatalf("history len %d", len(journal.Entries))
	}

	tx := get(t, h, "/funds/"+created.ID+"/transactions")
	var timeline struct {
		Transactions []struct {
			Kind      string `json:"kind"`
			Units     int64  `json:"units"`
			FromName  string `json:"from_name"`
			ToName    string `json:"to_name"`
			Effective string `json:"effective_at"`
			Recorded  string `json:"recorded_at"`
		} `json:"transactions"`
	}
	decode(t, tx, &timeline)
	if len(timeline.Transactions) != 1 {
		t.Fatalf("transactions: %+v", timeline.Transactions)
	}
	got := timeline.Transactions[0]
	if got.Kind != "issue" || got.Units != 100 || got.FromName != "treasury" || got.ToName != "Ada" || got.Effective != "2024-03-01" || got.Recorded != "2026-01-01T00:00:00Z" {
		t.Fatalf("transaction: %+v", got)
	}

	over := postJSON(t, h, "/funds/"+created.ID+"/issues", "too-many", map[string]any{
		"investor_id": ada.ID, "units": 901, "effective": "2024-03-02", "actor": "ops",
	})
	if over.Code != http.StatusUnprocessableEntity {
		t.Fatalf("overdraft status %d %s", over.Code, over.Body)
	}
	hist = get(t, h, "/funds/"+created.ID+"/history")
	decode(t, hist, &journal)
	if len(journal.Entries) != 1 {
		t.Fatalf("overdraft wrote history: %d", len(journal.Entries))
	}

	missing := postJSON(t, h, "/funds/"+created.ID+"/issues", "", body)
	if missing.Code != http.StatusBadRequest {
		t.Fatalf("missing key: %d %s", missing.Code, missing.Body)
	}

	clash := postJSON(t, h, "/funds/"+created.ID+"/issues", "issue-ada", map[string]any{
		"investor_id": ada.ID, "units": 50, "effective": "2024-03-01", "actor": "ops",
	})
	if clash.Code != http.StatusConflict || !bytes.Contains(clash.Body, []byte(`"idempotency_conflict"`)) {
		t.Fatalf("conflict: %d %s", clash.Code, clash.Body)
	}
	hist = get(t, h, "/funds/"+created.ID+"/history")
	decode(t, hist, &journal)
	if len(journal.Entries) != 1 {
		t.Fatalf("conflict wrote history: %d", len(journal.Entries))
	}
}

func TestHealth(t *testing.T) {
	h := Handler(ledger.New(nil))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"ok"`)) {
		t.Fatalf("health: %d %s", rec.Code, rec.Body)
	}
}

type response struct {
	Code   int
	Header http.Header
	Body   []byte
}

func postJSON(t *testing.T, h http.Handler, path, key string, body any) response {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return response{Code: rec.Code, Header: rec.Header(), Body: rec.Body.Bytes()}
}

func get(t *testing.T, h http.Handler, path string) response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
	}
	return response{Code: rec.Code, Header: rec.Header(), Body: rec.Body.Bytes()}
}

func decode(t *testing.T, res response, dst any) {
	t.Helper()
	if err := json.Unmarshal(res.Body, dst); err != nil {
		t.Fatalf("decode %s: %v", res.Body, err)
	}
}
