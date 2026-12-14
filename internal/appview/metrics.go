package appview

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// counters is what this process knows about itself. The gauges come from the database at
// scrape time; keeping the two apart means a scrape never has to explain itself.
type counters struct {
	mu        sync.Mutex
	requests  map[string]int64
	codes     map[int]int64
	throttled int64
	tokens    int64
	since     time.Time
}

func newCounters() *counters {
	return &counters{requests: map[string]int64{}, codes: map[int]int64{}, since: time.Now()}
}

func (c *counters) request(route string, code int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests[route]++
	c.codes[code]++
}

func (c *counters) throttledOnce() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.throttled++
}

func (c *counters) tokenIssued() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tokens++
}

// route names an endpoint in a way that stays low-cardinality: a label per method, never per
// game or player. A metric with a DID in it is a metric that will blow up.
func route(path string) string {
	switch {
	case strings.HasPrefix(path, "/xrpc/"):
		return "xrpc"
	case path == "/api/rivet-token":
		return "token"
	case path == "/metrics":
		return "metrics"
	case path == "/healthz":
		return "health"
	case path == "/.well-known/did.json":
		return "did"
	case path == "/receipt-key.json":
		return "receipt_key"
	case path == "/config.js":
		return "config"
	case strings.Contains(path, "client-metadata"):
		return "metadata"
	default:
		return "client"
	}
}

// statusRecorder remembers the code a handler wrote, so one defer at the top of ServeHTTP can
// count the response without every handler remembering to.
type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wrote {
		r.status = code
		r.wrote = true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if !r.wrote {
		r.status = http.StatusOK
		r.wrote = true
	}
	return r.ResponseWriter.Write(b)
}

// code is the response's status, defaulting to 200 for handlers that only ever write a body.
func (r *statusRecorder) code() int {
	if r.status == 0 {
		return http.StatusOK
	}
	return r.status
}

// serveMetrics writes the Prometheus text format. Sorted, so a scrape diffs cleanly; gauges
// that need the database are omitted with a comment rather than reported as zero, because a
// zero would read as "the index is empty" when it means "the index could not be read".
func (s *Server) serveMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")

	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	s.metrics.mu.Lock()
	routes := make([]string, 0, len(s.metrics.requests))
	for k := range s.metrics.requests {
		routes = append(routes, k)
	}
	sort.Strings(routes)
	codes := make([]int, 0, len(s.metrics.codes))
	for k := range s.metrics.codes {
		codes = append(codes, k)
	}
	sort.Ints(codes)
	line("# TYPE uttt_requests_total counter")
	for _, k := range routes {
		line(`uttt_requests_total{route=%q} %d`, k, s.metrics.requests[k])
	}
	line("# TYPE uttt_responses_total counter")
	for _, c := range codes {
		line(`uttt_responses_total{code=%q} %d`, strconv.Itoa(c), s.metrics.codes[c])
	}
	throttled, tokens, since := s.metrics.throttled, s.metrics.tokens, s.metrics.since
	s.metrics.mu.Unlock()

	line("# TYPE uttt_throttled_total counter")
	line("uttt_throttled_total %d", throttled)
	line("# TYPE uttt_tokens_issued_total counter")
	line("uttt_tokens_issued_total %d", tokens)
	line("# TYPE uttt_receipt_keys gauge")
	line("uttt_receipt_keys %d", len(s.ReceiptKeys))
	line("# TYPE uttt_uptime_seconds gauge")
	line("uttt_uptime_seconds %d", int64(time.Since(since).Seconds()))
	line("# TYPE uttt_up gauge")
	line("uttt_up 1")

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	counts, err := s.src.Counts(ctx)
	if err != nil {
		line("# index gauges unavailable: %s", strings.ReplaceAll(err.Error(), "\n", " "))
	} else {
		age := s.now().Sub(counts.CursorUpdated)
		line("# TYPE uttt_results gauge")
		line("uttt_results %d", counts.Results)
		line("# TYPE uttt_players gauge")
		line("uttt_players %d", counts.Players)
		line("# TYPE uttt_indexer_cursor_seq gauge")
		line("uttt_indexer_cursor_seq %d", counts.CursorSeq)
		line("# TYPE uttt_indexer_cursor_age_seconds gauge")
		line("uttt_indexer_cursor_age_seconds %d", int64(age.Seconds()))
	}
	_, _ = w.Write([]byte(b.String()))
}

// healthz answers 503 when the index cannot be read or the tail has stopped moving. A health
// endpoint that always says yes is a health endpoint nobody reads.
func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	counts, err := s.src.Counts(ctx)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, "database: %v\n", err)
		return
	}
	age := s.now().Sub(counts.CursorUpdated)
	// The tail reconnects with a backoff of up to 30 seconds; a minute of silence means the
	// indexer is down rather than between attempts.
	if counts.CursorSeq > 0 && age > time.Minute {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, "indexer: no event for %s (cursor %d)\n", age.Round(time.Second), counts.CursorSeq)
		return
	}
	fmt.Fprintf(w, "ok\nresults=%d players=%d cursor=%d\n", counts.Results, counts.Players, counts.CursorSeq)
}
