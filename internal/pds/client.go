// Package pds is a small client for the subset of the Personal Data Server XRPC
// API this project uses: session login, record create/put/list/delete, and
// lexicon resolution. It is deliberately hand-written rather than generated so
// the service has no dependency beyond the standard library.
package pds

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Account is one repository owner plus the credential used to write to it.
type Account struct {
	Handle   string
	Password string
	DID      string
	Token    string
}

// Client talks to one PDS.
type Client struct {
	Base string
	HTTP *http.Client
}

// New returns a client with a sane timeout.
func New(base string) *Client {
	return &Client{
		Base: strings.TrimRight(base, "/"),
		HTTP: &http.Client{Timeout: 30 * time.Second},
	}
}

// Error is an error response from the PDS, kept structured because callers
// branch on Code (InvalidSwap, RepoNotFound, LexiconNotFound, ...).
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("%s (%d)", e.Code, e.Status)
	}
	return fmt.Sprintf("%s (%d): %s", e.Code, e.Status, e.Message)
}

// Do performs one XRPC call. body is JSON-encoded when non-nil; out receives the
// decoded response when non-nil.
func (c *Client) Do(method, path, token string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.Base+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "uttt-atproto/0.1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(payload, &e)
		if e.Error == "" {
			e.Error = http.StatusText(resp.StatusCode)
		}
		return &Error{Status: resp.StatusCode, Code: e.Error, Message: e.Message}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(payload, out)
}

// Login exchanges a handle and (app) password for a session on the account.
func (c *Client) Login(a *Account) error {
	var out struct {
		AccessJwt string `json:"accessJwt"`
		DID       string `json:"did"`
		Handle    string `json:"handle"`
	}
	err := c.Do(http.MethodPost, "/xrpc/com.atproto.server.createSession", "",
		map[string]string{"identifier": a.Handle, "password": a.Password}, &out)
	if err != nil {
		return fmt.Errorf("login %s: %w", a.Handle, err)
	}
	if out.AccessJwt == "" || out.DID == "" {
		return errors.New("login returned no token or DID")
	}
	a.Token, a.DID = out.AccessJwt, out.DID
	if out.Handle != "" {
		a.Handle = out.Handle
	}
	return nil
}

// Ref identifies a written record.
type Ref struct {
	URI              string `json:"uri"`
	CID              string `json:"cid"`
	ValidationStatus string `json:"validationStatus"`
}

// CreateRecord writes a record with a server-generated TID as its key.
func (c *Client) CreateRecord(a *Account, collection string, record any) (Ref, error) {
	var out Ref
	err := c.Do(http.MethodPost, "/xrpc/com.atproto.repo.createRecord", a.Token,
		map[string]any{"repo": a.DID, "collection": collection, "record": record}, &out)
	if err != nil {
		return out, fmt.Errorf("createRecord %s: %w", collection, err)
	}
	if out.URI == "" || out.CID == "" {
		return out, errors.New("createRecord returned an empty uri or cid")
	}
	return out, nil
}

// PutRecord writes a record at a chosen key, which is what Lexicon publishing
// needs: the record key is the NSID, not a TID.
func (c *Client) PutRecord(a *Account, collection, rkey string, record any) (Ref, error) {
	var out Ref
	err := c.Do(http.MethodPost, "/xrpc/com.atproto.repo.putRecord", a.Token,
		map[string]any{"repo": a.DID, "collection": collection, "rkey": rkey, "record": record}, &out)
	if err != nil {
		return out, fmt.Errorf("putRecord %s/%s: %w", collection, rkey, err)
	}
	if out.URI == "" || out.CID == "" {
		return out, errors.New("putRecord returned an empty uri or cid")
	}
	return out, nil
}

// Entry is one record as listRecords returns it.
type Entry struct {
	URI   string          `json:"uri"`
	CID   string          `json:"cid"`
	Value json.RawMessage `json:"value"`
}

// ListRecords returns every record of a collection in a repository, following
// the pagination cursor.
func (c *Client) ListRecords(repo, collection string) ([]Entry, error) {
	var all []Entry
	cursor := ""
	for {
		q := url.Values{}
		q.Set("repo", repo)
		q.Set("collection", collection)
		q.Set("limit", "100")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page struct {
			Records []Entry `json:"records"`
			Cursor  string  `json:"cursor"`
		}
		if err := c.Do(http.MethodGet, "/xrpc/com.atproto.repo.listRecords?"+q.Encode(), "", nil, &page); err != nil {
			return nil, fmt.Errorf("listRecords %s: %w", collection, err)
		}
		all = append(all, page.Records...)
		if page.Cursor == "" || len(page.Records) == 0 {
			return all, nil
		}
		cursor = page.Cursor
	}
}

// GetRecord fetches one record by repository, collection and key.
func (c *Client) GetRecord(repo, collection, rkey string) (Entry, error) {
	q := url.Values{}
	q.Set("repo", repo)
	q.Set("collection", collection)
	q.Set("rkey", rkey)
	var out Entry
	if err := c.Do(http.MethodGet, "/xrpc/com.atproto.repo.getRecord?"+q.Encode(), "", nil, &out); err != nil {
		return out, fmt.Errorf("getRecord %s/%s/%s: %w", repo, collection, rkey, err)
	}
	return out, nil
}

// DeleteRecord removes the record an AT-URI names.
func (c *Client) DeleteRecord(a *Account, uri string) error {
	collection, rkey, err := splitURI(uri)
	if err != nil {
		return err
	}
	if err := c.Do(http.MethodPost, "/xrpc/com.atproto.repo.deleteRecord", a.Token,
		map[string]string{"repo": a.DID, "collection": collection, "rkey": rkey}, nil); err != nil {
		return fmt.Errorf("deleteRecord %s: %w", uri, err)
	}
	return nil
}

// ResolveLexicon asks the PDS to resolve an NSID through its authority DNS
// record and the repository it names. Resolution is not hierarchical, so this
// only succeeds for an NSID whose authority record and schema record agree.
func (c *Client) ResolveLexicon(a *Account, nsid string) (uri, cid string, schema json.RawMessage, err error) {
	q := url.Values{}
	q.Set("nsid", nsid)
	var out struct {
		URI    string          `json:"uri"`
		CID    string          `json:"cid"`
		Schema json.RawMessage `json:"schema"`
	}
	if err := c.Do(http.MethodGet, "/xrpc/com.atproto.lexicon.resolveLexicon?"+q.Encode(), a.Token, nil, &out); err != nil {
		return "", "", nil, err
	}
	return out.URI, out.CID, out.Schema, nil
}

// splitURI splits at://<did>/<collection>/<rkey>.
func splitURI(uri string) (collection, rkey string, err error) {
	rest := strings.TrimPrefix(uri, "at://")
	parts := strings.Split(rest, "/")
	if len(parts) != 3 {
		return "", "", fmt.Errorf("not an at-uri: %s", uri)
	}
	return parts[1], parts[2], nil
}

// AuthorOf returns the repository DID of an AT-URI.
func AuthorOf(uri string) string {
	rest := strings.TrimPrefix(uri, "at://")
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		return rest[:i]
	}
	return rest
}
