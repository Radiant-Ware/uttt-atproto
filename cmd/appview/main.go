// Command appview serves the three XRPC queries over state derived from the players'
// repositories. It holds no game state of its own: the database is an index of records,
// and every answer is a replay of what the players wrote.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/radiant-ware/uttt-atproto/internal/appview"
	"github.com/radiant-ware/uttt-atproto/internal/receipt"
	"github.com/radiant-ware/uttt-atproto/internal/store"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func main() {
	var (
		dbURL       = flag.String("db", os.Getenv("DATABASE_URL"), "Postgres URL")
		addr        = flag.String("addr", ":8090", "listen address")
		public      = flag.String("public-url", "https://uttt.wickd.xyz", "origin the client is served from (the client_id's origin)")
		web         = flag.String("web", "client/dist", "directory of the built browser client")
		rivetAPI    = flag.String("rivet-api", os.Getenv("RIVET_API"), "control plane URL, reachable only from here")
		rivetAdmin  = flag.String("rivet-admin-token", os.Getenv("RIVET_ADMIN_TOKEN"), "control plane admin token (never leaves the server)")
		rivetNS     = flag.String("rivet-namespace", envOr("RIVET_NAMESPACE", "default"), "control plane namespace")
		rivetPublic = flag.String("rivet-public-url", os.Getenv("RIVET_PUBLIC_URL"), "what the browser connects to")
		receiptKeys = flag.String("receipt-keys", os.Getenv("UTTT_RECEIPT_KEYS"), "k1=<base64url ed25519 key>,... that verify result receipts")
	)
	flag.Parse()
	if *dbURL == "" {
		log.Fatal("appview: no DATABASE_URL (pass -db)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(ctx, *dbURL)
	if err != nil {
		log.Fatalf("appview: %v", err)
	}
	defer st.Close()

	handler := appview.New(st)
	handler.PublicURL = strings.TrimSuffix(*public, "/")
	handler.WebDir = *web
	if *receiptKeys != "" {
		set, err := receipt.ParseKeySet(*receiptKeys)
		if err != nil {
			log.Fatalf("appview: receipt keys: %v", err)
		}
		handler.ReceiptKeys = set
		log.Printf("appview: %d receipt key(s) loaded", len(set))
	} else {
		log.Printf("appview: no UTTT_RECEIPT_KEYS; result receipts cannot be verified and will not be rated")
	}
	if *rivetAPI != "" && *rivetAdmin != "" {
		handler.Rivet = &appview.Rivet{
			API:        *rivetAPI,
			AdminToken: *rivetAdmin,
			Namespace:  *rivetNS,
			PublicURL:  *rivetPublic,
			Duration:   900,
		}
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		fmt.Printf("appview listening on %s\n", *addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("appview: %v", err)
		}
	}()

	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		log.Printf("appview: shutdown: %v", err)
	}
}
