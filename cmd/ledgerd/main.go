package main

import (
	"log"
	"net/http"
	"os"

	"github.com/AlanL0/fund-ownership-ledger/internal/httpapi"
	"github.com/AlanL0/fund-ownership-ledger/internal/ledger"
)

func main() {
	addr := ":8080"
	if v := os.Getenv("ADDR"); v != "" {
		addr = v
	}
	log.Printf("fund ownership ledger listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, httpapi.Handler(ledger.New(nil))))
}
