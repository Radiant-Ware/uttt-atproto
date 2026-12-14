// Command indexer keeps the database in step with the network: it backfills what the
// followed accounts already wrote, then follows the Jetstream v2 live tail. Everything it
// writes is keyed on the record's AT-URI, so at-least-once delivery changes nothing.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gorilla/websocket"

	"github.com/radiant-ware/uttt-atproto/internal/feed"
	"github.com/radiant-ware/uttt-atproto/internal/lexicon"
	"github.com/radiant-ware/uttt-atproto/internal/pds"
	"github.com/radiant-ware/uttt-atproto/internal/store"
)

func main() {
	var (
		dbURL    = flag.String("db", os.Getenv("DATABASE_URL"), "Postgres URL")
		host     = flag.String("jetstream", "wss://jetstream.us-east.bsky.network", "Jetstream host")
		pdsURL   = flag.String("pds", "https://pds.wickd.xyz", "PDS to backfill from")
		dids     = flag.String("dids", "", "comma-separated DIDs to start from, in addition to the players table")
		mode     = flag.String("mode", "both", "backfill, tail, or both")
		quitOnce = flag.Bool("once", false, "backfill and exit (no tail)")
	)
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *dbURL == "" {
		die("no DATABASE_URL (pass -db)")
	}
	st, err := store.Open(ctx, *dbURL)
	if err != nil {
		die("%v", err)
	}
	defer st.Close()

	client := pds.New(*pdsURL)

	if *mode == "backfill" || *mode == "both" {
		for _, did := range splitList(*dids) {
			if err := st.AddPlayer(ctx, did); err != nil {
				die("%v", err)
			}
		}
		if err := backfill(ctx, st, client); err != nil {
			die("backfill: %v", err)
		}
		if *mode == "backfill" || *quitOnce {
			return
		}
	}

	if err := tail(ctx, st, *host); err != nil && !errors.Is(err, context.Canceled) {
		die("tail: %v", err)
	}
}

// tail follows the live stream, resuming from the stored cursor.
func tail(ctx context.Context, st *store.Store, host string) error {
	backoff := time.Second
	for ctx.Err() == nil {
		cursor, _, err := st.Cursor(ctx, "jetstream")
		if err != nil {
			return err
		}
		url := feed.SubscribeURL(host, cursor)
		conn, resp, err := websocket.DefaultDialer.DialContext(ctx, url, nil)
		if err != nil {
			// A cursor Jetstream will not accept is refused with a 4xx and retried forever,
			// which looks exactly like a network fault. It happens when the stream's sequence
			// is reset or a cursor arrives from another host. Nothing is lost by giving it up:
			// backfill reads the players' repositories, so records written in the gap are
			// still indexed.
			if cursor > 0 && resp != nil && resp.StatusCode >= 400 && resp.StatusCode < 500 {
				fmt.Fprintf(os.Stderr, "tail: cursor %d refused (HTTP %d); taking the live tail from now, backfill covers the gap\n", cursor, resp.StatusCode)
				if err := st.SaveCursor(ctx, "jetstream", 0); err != nil {
					return err
				}
				continue
			}
			fmt.Fprintf(os.Stderr, "tail: dial: %v (retrying in %s)\n", err, backoff)
			sleep(ctx, backoff)
			backoff = min(backoff*2, 30*time.Second)
			continue
		}
		fmt.Printf("tail: connected at cursor %d\n", cursor)
		backoff = time.Second
		// A cancelled context must reach a blocked ReadMessage: closing the socket is the only
		// way to unblock it, and without this a SIGTERM leaves the indexer hanging with an open
		// connection.
		stop := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				conn.Close()
			case <-stop:
			}
		}()
		// A heartbeat says the tailer is alive; the cursor cannot, because it only moves when
		// an event arrives and a quiet network would look like a dead indexer.
		beating := make(chan struct{})
		go func() {
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			if err := st.TouchHeartbeat(ctx); err != nil {
				fmt.Fprintf(os.Stderr, "tail: heartbeat: %v\n", err)
			}
			for {
				select {
				case <-beating:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := st.TouchHeartbeat(ctx); err != nil {
						fmt.Fprintf(os.Stderr, "tail: heartbeat: %v\n", err)
					}
				}
			}
		}()
		n, err := pump(ctx, st, conn)
		close(stop)
		close(beating)
		conn.Close()
		fmt.Printf("tail: %d events, then %v\n", n, err)
	}
	return ctx.Err()
}

func pump(ctx context.Context, st *store.Store, conn *websocket.Conn) (int, error) {
	count := 0
	for ctx.Err() == nil {
		_, frame, err := conn.ReadMessage()
		if err != nil {
			return count, err
		}
		env, err := feed.ParseEnvelope(frame)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tail: %v\n", err)
			continue
		}
		if env.Type != "message" {
			continue
		}
		ev, isCommit, err := feed.ParseCommit(env.Payload)
		if err != nil {
			fmt.Fprintf(os.Stderr, "tail: %v\n", err)
			continue
		}
		if !isCommit {
			handleAccount(ctx, st, env.Payload)
			continue
		}
		if err := apply(ctx, st, ev); err != nil {
			fmt.Fprintf(os.Stderr, "tail: %s: %v\n", ev.Key(), err)
		}
		if ev.Seq > 0 {
			if err := st.SaveCursor(ctx, "jetstream", ev.Seq); err != nil {
				return count, err
			}
		}
		count++
	}
	return count, ctx.Err()
}

// backfill reads every followed repository's receipts.
func backfill(ctx context.Context, st *store.Store, client *pds.Client) error {
	players, err := st.Players(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("backfill: %d players\n", len(players))
	var results int
	for _, did := range players {
		// Receipts are written by a player into their own repository, so they are found by
		// reading repositories.
		records, err := client.ListRecords(did, feed.CollectionResult)
		if err != nil {
			fmt.Fprintf(os.Stderr, "backfill %s results: %v\n", did, err)
		}
		for _, r := range records {
			var res lexicon.Result
			if err := json.Unmarshal(r.Value, &res); err != nil {
				fmt.Fprintf(os.Stderr, "backfill %s: bad result %s: %v\n", did, r.URI, err)
				continue
			}
			if _, err := st.PutResult(ctx, r.URI, r.CID, res); err != nil {
				return err
			}
			if err := st.AddPlayer(ctx, res.Opponent); err != nil {
				return err
			}
			results++
		}
	}
	fmt.Printf("backfill: indexed %d results\n", results)
	return nil
}

// apply writes one commit from the stream. Everything is keyed on the record's AT-URI, so
// at-least-once delivery changes nothing.
func apply(ctx context.Context, st *store.Store, ev feed.Event) error {
	if !feed.Wanted(ev.Collection) {
		return nil
	}
	if err := st.AddPlayer(ctx, ev.DID); err != nil {
		return err
	}
	switch ev.Operation {
	case "create", "update":
		var r lexicon.Result
		if err := json.Unmarshal(ev.Record, &r); err != nil {
			return fmt.Errorf("result record: %w", err)
		}
		// The opponent is a participant of the match even if they never published a receipt,
		// and backfill reads repositories rather than matches.
		if err := st.AddPlayer(ctx, r.Opponent); err != nil {
			return err
		}
		_, err := st.PutResult(ctx, ev.Key(), ev.CID, r)
		return err
	case "delete":
		return st.DeleteResult(ctx, ev.Key())
	}
	return nil
}

// handleAccount reacts to account events, which Jetstream delivers even to a filtered
// consumer. A deleted account's records are gone from the network, so they go from here
// too.
func handleAccount(ctx context.Context, st *store.Store, payload []byte) {
	var ev struct {
		DID    string `json:"did"`
		Active *bool  `json:"active"`
	}
	if err := json.Unmarshal(payload, &ev); err != nil || ev.DID == "" {
		return
	}
	if ev.Active != nil && *ev.Active {
		return
	}
	fmt.Printf("account %s is inactive; purging\n", ev.DID)
	if err := st.PurgeAccount(ctx, ev.DID); err != nil {
		fmt.Fprintf(os.Stderr, "tail: purge %s: %v\n", ev.DID, err)
	}
}

func splitATURI(uri string) (repo, collection, rkey string, err error) {
	rest := strings.TrimPrefix(uri, "at://")
	parts := strings.Split(rest, "/")
	if len(parts) != 3 {
		return "", "", "", fmt.Errorf("not an at-uri: %s", uri)
	}
	return parts[0], parts[1], parts[2], nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func die(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "indexer: "+format+"\n", args...)
	os.Exit(1)
}
