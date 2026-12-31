package claim

// Elasticsearch for keyword search (NFR-ES, architecture §7). ES is a derived index: it answers "which claims match
// these words, in which order", never anything else. The rows shown come from PostgreSQL (ESSearcher.hydrate), so
// counts, fold status and verdict are always the database's. The index can be dropped and rebuilt from PostgreSQL at
// any time (Rebuild).
//
// Layout: the alias <ns>_yt_claims (conventions §13) points at one concrete index <alias>_v<n>. Writers write to the
// alias with require_alias, so a missing alias is an error and never an auto-created index with a guessed mapping.
// Every document carries claims.version as its external version: a write with an older version is rejected by ES,
// so a slow writer (the rebuild's bulk load, a redelivered event) never overwrites newer data.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/AryaII/yourtrust/server/internal/claim/claimdb"
	"github.com/AryaII/yourtrust/server/internal/platform/ns"
	"github.com/AryaII/yourtrust/server/internal/platform/oapi"
)

// ClaimsIndex is the base name of the claims alias; ns.NS.Index adds the dev namespace (events/topics.yaml yt_claims).
const ClaimsIndex = "yt_claims"

// ClaimsAlias returns the alias of the claims index in namespace n.
func ClaimsAlias(n ns.NS) string { return n.Index(ClaimsIndex) }

// claimsIndexBody is the settings and mapping of a concrete claims index. The title is cut with ik_max_word when
// indexed (every word the dictionary knows, overlapping) and with ik_smart when searched (the coarsest cut), the
// combination the IK plugin recommends. dynamic=strict: a document with a field the mapping does not know is refused,
// so a code change cannot silently grow the mapping (a mapping cannot be changed in place, only by Rebuild).
// One shard, no replica: single-node dev ES; production values are an ops setting (architecture §12).
const claimsIndexBody = `{
  "settings": {"number_of_shards": 1, "number_of_replicas": 0},
  "mappings": {
    "dynamic": "strict",
    "properties": {
      "id":            {"type": "keyword"},
      "title":         {"type": "text", "analyzer": "ik_max_word", "search_analyzer": "ik_smart"},
      "domain":        {"type": "keyword"},
      "status":        {"type": "keyword"},
      "verdict_state": {"type": "keyword"},
      "created_at":    {"type": "date"}
    }
  }
}`

// IndexDoc is one claims document. Only fields that change together with claims.version are indexed (title and
// domain never change; status and verdict_state change only in the claim's own state changes, which bump version):
// counters and hot_score change without a version bump and are read from PostgreSQL at query time instead.
type IndexDoc struct {
	ID           string    `json:"id"`
	Title        string    `json:"title"`
	Domain       string    `json:"domain"`
	Status       string    `json:"status"`
	VerdictState string    `json:"verdict_state"`
	CreatedAt    time.Time `json:"created_at"`
	Version      int64     `json:"-"` // claims.version, the external version
}

// ESClient is a thin JSON-over-HTTP layer on the official client (its transport, product check and node handling).
type ESClient struct {
	c *elasticsearch.Client
}

// NewESClient returns a client for url. Retries are off: a search has a PostgreSQL fallback and the indexer has the
// consumer's retry loop, so a retry inside the client would only add latency. Dial and header timeouts bound a
// hanging node; callers bound the whole call with their context.
func NewESClient(url string) (*ESClient, error) {
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: time.Second}).DialContext,
		ResponseHeaderTimeout: 10 * time.Second,
		MaxIdleConnsPerHost:   32,
	}
	c, err := elasticsearch.NewClient(elasticsearch.Config{Addresses: []string{url}, Transport: tr, DisableRetry: true})
	if err != nil {
		return nil, fmt.Errorf("es: client: %w", err)
	}
	return &ESClient{c: c}, nil
}

// ESError is a non-2xx answer of Elasticsearch.
type ESError struct {
	Status int
	Type   string // error.type, e.g. resource_already_exists_exception
	Reason string
}

func (e *ESError) Error() string { return fmt.Sprintf("es: %d %s: %s", e.Status, e.Type, e.Reason) }

// HTTPStatus implements kafka.HTTPStatusError: a 502, 503 or 504 from Elasticsearch is an infrastructure error for a
// consumer (events/README.md rule 3), retried without counting towards the dead letter; other statuses count.
func (e *ESError) HTTPStatus() int { return e.Status }

// esErrType returns the ES error type of err ("" when err is not an ESError).
func esErrType(err error) string {
	var e *ESError
	if errors.As(err, &e) {
		return e.Type
	}
	return ""
}

// ESPermanent reports whether err is an ES answer that the same request can never turn into a success: a 4xx other
// than 404 (a missing index or alias may come back), 408, 409 and 429. Examples: strict_dynamic_mapping_exception,
// mapper_parsing_exception, illegal_argument_exception. The indexer skips such a message (logged at ERROR) instead of
// blocking its partition; `make es-reindex` repairs the index after the code or mapping is fixed.
func ESPermanent(err error) bool {
	var e *ESError
	if !errors.As(err, &e) || e.Status < 400 || e.Status > 499 {
		return false
	}
	switch e.Status {
	case http.StatusNotFound, http.StatusRequestTimeout, http.StatusConflict, http.StatusTooManyRequests:
		return false
	}
	return true
}

// ErrSearchDatabase marks a search that failed in PostgreSQL (reading the rows of the ES hits), not in ES: it must
// not open the ES breaker.
var ErrSearchDatabase = errors.New("search: database")

// do sends one request and decodes a 2xx JSON answer into out (nil = discard). Any other status is an *ESError.
func (c *ESClient) do(ctx context.Context, method, path string, body io.Reader, contentType string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, path, body)
	if err != nil {
		return fmt.Errorf("es: request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := c.c.Perform(req)
	if err != nil {
		return fmt.Errorf("es: %s %s: %w", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var e struct {
			Error struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			} `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&e)
		return &ESError{Status: res.StatusCode, Type: e.Error.Type, Reason: e.Error.Reason}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, res.Body)
		return nil
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		return fmt.Errorf("es: %s %s: decode: %w", method, path, err)
	}
	return nil
}

func (c *ESClient) doJSON(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		switch v := in.(type) {
		case string:
			body = strings.NewReader(v)
		default:
			b, err := json.Marshal(in)
			if err != nil {
				return fmt.Errorf("es: encode: %w", err)
			}
			body = bytes.NewReader(b)
		}
	}
	return c.do(ctx, method, path, body, "application/json", out)
}

// ---------------------------------------------------------------------------------------------------------------
// Index management and writes

// ESIndex writes the claims documents of one alias.
type ESIndex struct {
	ES    *ESClient
	Alias string
	// afterLoad, when set, runs in Rebuild after the full scan and before the alias swap (tests: a claim created
	// while the rebuild runs).
	afterLoad func()
}

// initialIndex is the concrete index EnsureAlias creates on an empty cluster. A fixed name makes EnsureAlias safe to
// run from several processes at once: the second create answers resource_already_exists and changes nothing.
func (x ESIndex) initialIndex() string { return x.Alias + "_v1" }

// EnsureAlias creates the first concrete index with the alias when the alias does not exist yet. It never touches an
// existing alias (Rebuild replaces it).
func (x ESIndex) EnsureAlias(ctx context.Context) error {
	ok, err := x.aliasExists(ctx)
	if err != nil || ok {
		return err
	}
	err = x.createIndex(ctx, x.initialIndex(), true)
	if t := esErrType(err); t == "resource_already_exists_exception" || t == "invalid_alias_name_exception" {
		// created meanwhile by another process (or the alias name is a concrete index, which aliasExists would not
		// report: surface that as an error below)
		ok, err2 := x.aliasExists(ctx)
		if err2 != nil {
			return err2
		}
		if ok {
			return nil
		}
	}
	return err
}

func (x ESIndex) aliasExists(ctx context.Context) (bool, error) {
	err := x.ES.do(ctx, http.MethodHead, "/_alias/"+x.Alias, nil, "", nil)
	var e *ESError
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return false, nil
	}
	return err == nil, err
}

// createIndex creates a concrete index with the claims mapping, with the alias when withAlias.
func (x ESIndex) createIndex(ctx context.Context, name string, withAlias bool) error {
	var body map[string]any
	if err := json.Unmarshal([]byte(claimsIndexBody), &body); err != nil {
		return fmt.Errorf("es: index body: %w", err)
	}
	if withAlias {
		body["aliases"] = map[string]any{x.Alias: map[string]any{}}
	}
	return x.ES.doJSON(ctx, http.MethodPut, "/"+name, body, nil)
}

// AliasTargets returns the concrete indices the alias points at (empty when the alias does not exist).
func (x ESIndex) AliasTargets(ctx context.Context) ([]string, error) {
	var out map[string]json.RawMessage
	err := x.ES.doJSON(ctx, http.MethodGet, "/_alias/"+x.Alias, nil, &out)
	var e *ESError
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(out))
	for k := range out {
		names = append(names, k)
	}
	return names, nil
}

// BulkResult counts the outcome of a bulk write.
type BulkResult struct {
	Written int // created or updated
	Stale   int // refused because ES already holds the same or a newer version (version_conflict_engine_exception)
}

// Index writes docs to the alias (or to a concrete index when target is not empty) with external versions. A stale
// document is not an error (counted in Stale); any other per-item failure is.
func (x ESIndex) Index(ctx context.Context, docs []IndexDoc) (BulkResult, error) {
	return x.bulk(ctx, x.Alias, true, docs)
}

func (x ESIndex) bulk(ctx context.Context, target string, requireAlias bool, docs []IndexDoc) (BulkResult, error) {
	var res BulkResult
	if len(docs) == 0 {
		return res, nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf) // one JSON value per line (NDJSON)
	for _, d := range docs {
		meta := map[string]any{"index": map[string]any{
			"_id": d.ID, "version": d.Version, "version_type": "external",
		}}
		if err := enc.Encode(meta); err != nil {
			return res, fmt.Errorf("es: bulk encode: %w", err)
		}
		if err := enc.Encode(d); err != nil {
			return res, fmt.Errorf("es: bulk encode: %w", err)
		}
	}
	path := "/" + target + "/_bulk"
	if requireAlias {
		path += "?require_alias=true"
	}
	var out bulkResponse
	if err := x.ES.do(ctx, http.MethodPost, path, &buf, "application/x-ndjson", &out); err != nil {
		return res, err
	}
	return out.result()
}

// bulkResponse is the part of a _bulk answer the writer reads.
type bulkResponse struct {
	Errors bool `json:"errors"`
	Items  []map[string]struct {
		ID     string `json:"_id"`
		Status int    `json:"status"`
		Error  *struct {
			Type   string `json:"type"`
			Reason string `json:"reason"`
		} `json:"error"`
	} `json:"items"`
}

// result counts the items; the first item that failed for another reason than a stale version is the error.
func (b bulkResponse) result() (BulkResult, error) {
	var res BulkResult
	var first error
	for _, it := range b.Items {
		for _, r := range it {
			switch {
			case r.Error == nil && r.Status >= 200 && r.Status < 300:
				res.Written++
			case r.Error != nil && r.Error.Type == "version_conflict_engine_exception":
				res.Stale++
			default:
				if first == nil {
					e := &ESError{Status: r.Status}
					if r.Error != nil {
						e.Type, e.Reason = r.Error.Type, r.Error.Reason
					}
					first = fmt.Errorf("es: bulk item %s: %w", r.ID, e)
				}
			}
		}
	}
	return res, first
}

// ---------------------------------------------------------------------------------------------------------------
// Reading documents from PostgreSQL (the source the index is rebuilt from)

const claimDocColumns = `id, title, domain::text, status, verdict_state, version, created_at`

func scanDocs(rows pgx.Rows) ([]IndexDoc, error) {
	defer rows.Close()
	var out []IndexDoc
	for rows.Next() {
		var d IndexDoc
		var v int32
		if err := rows.Scan(&d.ID, &d.Title, &d.Domain, &d.Status, &d.VerdictState, &v, &d.CreatedAt); err != nil {
			return nil, err
		}
		d.Version = int64(v)
		d.CreatedAt = d.CreatedAt.UTC()
		out = append(out, d)
	}
	return out, rows.Err()
}

// IndexDocByID reads the document of one claim; pgx.ErrNoRows when the claim does not exist.
func IndexDocByID(ctx context.Context, q claimdb.DBTX, id string) (IndexDoc, error) {
	rows, err := q.Query(ctx, `SELECT `+claimDocColumns+` FROM claims WHERE id = $1`, id)
	if err != nil {
		return IndexDoc{}, err
	}
	docs, err := scanDocs(rows)
	if err != nil {
		return IndexDoc{}, err
	}
	if len(docs) == 0 {
		return IndexDoc{}, pgx.ErrNoRows
	}
	return docs[0], nil
}

// claimDocsAfter reads one keyset page of documents in id order (the rebuild's full scan).
func claimDocsAfter(ctx context.Context, q claimdb.DBTX, after string, limit int) ([]IndexDoc, error) {
	rows, err := q.Query(ctx, `SELECT `+claimDocColumns+` FROM claims WHERE id > $1 ORDER BY id LIMIT $2`, after, limit)
	if err != nil {
		return nil, err
	}
	return scanDocs(rows)
}

// claimDocsUpdatedSince reads the documents changed at or after since (the rebuild's catch-up pass): a new claim has
// updated_at = created_at, and every change of an indexed field bumps version and updated_at.
func claimDocsUpdatedSince(ctx context.Context, q claimdb.DBTX, since time.Time, after string, limit int) ([]IndexDoc, error) {
	rows, err := q.Query(ctx, `SELECT `+claimDocColumns+` FROM claims WHERE updated_at >= $1 AND id > $2
		ORDER BY id LIMIT $3`, since, after, limit)
	if err != nil {
		return nil, err
	}
	return scanDocs(rows)
}

// ---------------------------------------------------------------------------------------------------------------
// Rebuild

// RebuildBatch is the number of claims per bulk request of a rebuild.
const RebuildBatch = 500

// rebuildCatchUpMargin is how far before the start of the bulk load the catch-up pass looks: it covers clock skew
// between this process and PostgreSQL and transactions that started before the load and committed during it.
const rebuildCatchUpMargin = 2 * time.Minute

// RebuildStats reports what a rebuild did.
type RebuildStats struct {
	Index     string   // the new concrete index
	Loaded    int      // documents written by the full scan
	CaughtUp  int      // documents written by the catch-up pass after the swap
	Removed   []string // indices the alias pointed at before, now deleted
	PGClaims  int64    // claims in PostgreSQL after the rebuild
	ESClaims  int64    // documents in the index after the rebuild
	StartedAt time.Time
}

// Rebuild builds a new concrete index from PostgreSQL and moves the alias to it in one atomic _aliases call, so
// searches see the old index until the new one is complete (zero downtime; architecture §7 "alias + reindex").
//
//  1. create <alias>_v<unix ms> with the current mapping, without the alias;
//  2. load every claim in id order, RebuildBatch per bulk request, with external versions;
//  3. refresh, then swap the alias: remove it from every <alias>_v* index and add it to the new one in one request
//     (if the answer is lost, the new index is deleted only when the alias does not point at it);
//  4. catch up: rewrite through the alias every claim updated since the load started (minus a margin). The indexer
//     kept writing to the old index during steps 1–3; external versions make this pass safe to overlap with it;
//  5. delete every other <alias>_v* index and compare the counts.
//
// Running it twice in a row gives the same index content. now is the wall clock of the caller.
func (x ESIndex) Rebuild(ctx context.Context, pool *pgxpool.Pool, now time.Time) (RebuildStats, error) {
	st := RebuildStats{StartedAt: now, Index: x.Alias + "_v" + strconv.FormatInt(now.UnixMilli(), 10)}
	if err := x.createIndex(ctx, st.Index, false); err != nil {
		return st, fmt.Errorf("rebuild: create %s: %w", st.Index, err)
	}
	cleanup := func() { _ = x.ES.do(context.WithoutCancel(ctx), http.MethodDelete, "/"+st.Index, nil, "", nil) }

	after := ""
	for {
		docs, err := claimDocsAfter(ctx, pool, after, RebuildBatch)
		if err != nil {
			cleanup()
			return st, fmt.Errorf("rebuild: read claims: %w", err)
		}
		if len(docs) == 0 {
			break
		}
		r, err := x.bulk(ctx, st.Index, false, docs)
		if err != nil {
			cleanup()
			return st, fmt.Errorf("rebuild: bulk: %w", err)
		}
		st.Loaded += r.Written
		after = docs[len(docs)-1].ID
	}
	if err := x.ES.do(ctx, http.MethodPost, "/"+st.Index+"/_refresh", nil, "", nil); err != nil {
		cleanup()
		return st, fmt.Errorf("rebuild: refresh: %w", err)
	}
	if x.afterLoad != nil {
		x.afterLoad()
	}

	// Remove the alias from EVERY <alias>_v* index, not only from the ones read at the start: an EnsureAlias of the
	// indexer may have created <alias>_v1 with the alias during the load (first deploy), and an alias on two indices
	// has no write index (every require_alias write would fail). Then add it to the new one, atomically.
	actions := []any{
		map[string]any{"remove": map[string]any{"index": x.Alias + "_v*", "alias": x.Alias, "must_exist": false}},
		map[string]any{"add": map[string]any{"index": st.Index, "alias": x.Alias}},
	}
	if err := x.ES.doJSON(ctx, http.MethodPost, "/_aliases", map[string]any{"actions": actions}, nil); err != nil {
		// The swap may have succeeded with its answer lost (timeout): delete the new index only when the alias
		// certainly does not point at it, or the live alias would vanish with it.
		if now, err2 := x.AliasTargets(context.WithoutCancel(ctx)); err2 == nil && !slices.Contains(now, st.Index) {
			cleanup()
		}
		return st, fmt.Errorf("rebuild: swap alias: %w", err)
	}

	since := now.Add(-rebuildCatchUpMargin)
	after = ""
	for {
		docs, err := claimDocsUpdatedSince(ctx, pool, since, after, RebuildBatch)
		if err != nil {
			return st, fmt.Errorf("rebuild: catch-up read: %w", err)
		}
		if len(docs) == 0 {
			break
		}
		r, err := x.Index(ctx, docs)
		if err != nil {
			return st, fmt.Errorf("rebuild: catch-up bulk: %w", err)
		}
		st.CaughtUp += r.Written
		after = docs[len(docs)-1].ID
	}

	// Delete every <alias>_v* index except the new one: the old targets, an index an EnsureAlias created during the
	// load, and leftovers of an earlier rebuild that failed after its swap. Two rebuilds at once are not supported
	// (the second deletes the first's index, which then fails loudly).
	leftovers, err := x.versionIndices(ctx)
	if err != nil {
		return st, err
	}
	for _, o := range leftovers {
		if o == st.Index {
			continue
		}
		if err := x.ES.do(ctx, http.MethodDelete, "/"+o, nil, "", nil); err != nil && esErrType(err) != "index_not_found_exception" {
			return st, fmt.Errorf("rebuild: delete old index %s: %w", o, err)
		}
		st.Removed = append(st.Removed, o)
	}
	slices.Sort(st.Removed)

	if err := x.ES.do(ctx, http.MethodPost, "/"+x.Alias+"/_refresh", nil, "", nil); err != nil {
		return st, fmt.Errorf("rebuild: refresh alias: %w", err)
	}
	if st.ESClaims, err = x.Count(ctx); err != nil {
		return st, err
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM claims`).Scan(&st.PGClaims); err != nil {
		return st, fmt.Errorf("rebuild: count claims: %w", err)
	}
	return st, nil
}

// versionIndices lists the concrete indices named <alias>_v* (sorted).
func (x ESIndex) versionIndices(ctx context.Context) ([]string, error) {
	var out []struct {
		Index string `json:"index"`
	}
	if err := x.ES.doJSON(ctx, http.MethodGet, "/_cat/indices/"+x.Alias+"_v*?format=json&h=index", nil, &out); err != nil {
		if esErrType(err) == "index_not_found_exception" {
			return nil, nil
		}
		return nil, fmt.Errorf("es: list indices: %w", err)
	}
	names := make([]string, 0, len(out))
	for _, o := range out {
		names = append(names, o.Index)
	}
	slices.Sort(names)
	return names, nil
}

// Count returns the number of documents behind the alias.
func (x ESIndex) Count(ctx context.Context) (int64, error) {
	var out struct {
		Count int64 `json:"count"`
	}
	if err := x.ES.doJSON(ctx, http.MethodGet, "/"+x.Alias+"/_count", nil, &out); err != nil {
		return 0, fmt.Errorf("es: count: %w", err)
	}
	return out.Count, nil
}

// ---------------------------------------------------------------------------------------------------------------
// Search

// ErrSearchNotApplicable tells FallbackSearcher to answer from PostgreSQL without counting a failure: the query is one
// ES is not the right tool for (no keyword: the newest claims are an index scan; a single character: IK does not
// index single characters reliably, pg_trgm's substring test does).
var ErrSearchNotApplicable = errors.New("search: not an Elasticsearch query")

// DefaultESSearchTimeout bounds the Elasticsearch request of one search; above it the request falls back (read P99
// target 200 ms, architecture §1). It does not include reading the rows (CI-O-016): with a shared budget, a wait for a
// pool connection used ES's time and looked like ES failing.
const DefaultESSearchTimeout = 500 * time.Millisecond

// DefaultHydrateTimeout bounds reading the rows of the hits from PostgreSQL (a primary-key read of at most a page,
// most of it waiting for a connection when the pool is busy). Failing it is ErrSearchDatabase.
const DefaultHydrateTimeout = time.Second

// ESSearcher answers keyword searches from Elasticsearch, then reads the rows from PostgreSQL.
type ESSearcher struct {
	ES             *ESClient
	Alias          string
	Pool           claimdb.DBTX
	Timeout        time.Duration // the ES request; 0 = DefaultESSearchTimeout
	HydrateTimeout time.Duration // reading the rows; 0 = DefaultHydrateTimeout
}

// esQuery builds the search body. Every word of a short query must match; from three words on, 75% must (the "2<75%"
// rule), so a long sentence pasted from a page still finds the claim that shares most of its words. An exact phrase
// ranks higher. Only normal claims (E26), optionally in one domain. Ties: newest first, then id, so paging is stable.
func esQuery(q SearchQuery) map[string]any {
	filter := []any{map[string]any{"term": map[string]any{"status": "normal"}}}
	if q.Domain != nil {
		filter = append(filter, map[string]any{"term": map[string]any{"domain": *q.Domain}})
	}
	if q.States != nil { // verdict_filter (CI-C-010 (1)): verdict_state is a keyword field
		filter = append(filter, map[string]any{"terms": map[string]any{"verdict_state": q.States}})
	}
	return map[string]any{
		"from": (q.Page - 1) * q.PageSize, "size": q.PageSize, "track_total_hits": true, "_source": false,
		"query": map[string]any{"bool": map[string]any{
			"must":   []any{map[string]any{"match": map[string]any{"title": map[string]any{"query": q.Q, "minimum_should_match": "2<75%"}}}},
			"should": []any{map[string]any{"match_phrase": map[string]any{"title": map[string]any{"query": q.Q, "boost": 2}}}},
			"filter": filter,
		}},
		"sort": []any{map[string]any{"_score": "desc"}, map[string]any{"created_at": "desc"}, map[string]any{"id": "desc"}},
	}
}

// Search implements Searcher.
func (s ESSearcher) Search(ctx context.Context, q SearchQuery) (SearchResult, error) {
	var res SearchResult
	if utf8.RuneCountInString(q.Q) < 2 {
		return res, ErrSearchNotApplicable
	}
	if q.Page < 1 || q.PageSize < 1 || q.PageSize > MaxPageSize || q.Page*q.PageSize > MaxSearchDepth {
		return res, fmt.Errorf("search: page %d × %d out of range", q.Page, q.PageSize)
	}
	to := s.Timeout
	if to <= 0 {
		to = DefaultESSearchTimeout
	}
	esCtx, cancel := context.WithTimeout(ctx, to)
	defer cancel()

	var out struct {
		Hits struct {
			Total struct {
				Value int64 `json:"value"`
			} `json:"total"`
			Hits []struct {
				ID string `json:"_id"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := s.ES.doJSON(esCtx, http.MethodPost, "/"+s.Alias+"/_search", esQuery(q), &out); err != nil {
		return res, err
	}
	cancel()
	res.Total = out.Hits.Total.Value
	ids := make([]string, 0, len(out.Hits.Hits))
	for _, h := range out.Hits.Hits {
		ids = append(ids, h.ID)
	}
	hto := s.HydrateTimeout
	if hto <= 0 {
		hto = DefaultHydrateTimeout
	}
	hctx, hcancel := context.WithTimeout(ctx, hto)
	defer hcancel()
	items, err := s.hydrate(hctx, ids, q.States)
	if err != nil {
		return res, err
	}
	res.Items = items
	return res, nil
}

// hydrate reads the rows of ids from PostgreSQL and keeps the ES order. A claim folded since it was indexed is left
// out (ClaimSummariesByIDs reads normal claims only), so the page may be shorter than page_size for up to the
// indexing delay; total stays ES's count. A claim whose verdict_state left states since it was indexed is left out
// the same way, so a verdict_filter page never shows a row of another state.
func (s ESSearcher) hydrate(ctx context.Context, ids, states []string) ([]oapi.ClaimSummary, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := claimdb.New(s.Pool).ClaimSummariesByIDs(ctx, claimdb.ClaimSummariesByIDsParams{Ids: ids, Lim: int32(len(ids))}) //nolint:gosec // ≤ MaxPageSize
	if err != nil {
		return nil, fmt.Errorf("%w: read claims: %w", ErrSearchDatabase, err)
	}
	byID := make(map[string]claimdb.ClaimSummariesByIDsRow, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	out := make([]oapi.ClaimSummary, 0, len(rows))
	for _, id := range ids {
		if r, ok := byID[id]; ok && inStates(states, r.VerdictState) {
			out = append(out, summary(claimdb.InsertClaimRow(r)))
		}
	}
	return out, nil
}
