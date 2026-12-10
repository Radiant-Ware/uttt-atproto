package pds

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDoReturnsStructuredError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"InvalidSwap","message":"swap failed"}`))
	}))
	defer srv.Close()

	c := New(srv.URL)
	err := c.Do(http.MethodPost, "/xrpc/x", "", map[string]string{"a": "b"}, nil)
	var xe *Error
	if !errors.As(err, &xe) {
		t.Fatalf("got %T %v, want *pds.Error", err, err)
	}
	if xe.Code != "InvalidSwap" || xe.Status != 400 || xe.Message != "swap failed" {
		t.Fatalf("decoded %+v", xe)
	}
}

func TestListRecordsFollowsCursor(t *testing.T) {
	pages := []string{
		`{"records":[{"uri":"at://a/1"},{"uri":"at://b/2"}],"cursor":"next"}`,
		`{"records":[{"uri":"at://c/3"}]}`,
	}
	i := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("repo") != "did:plc:x" || r.URL.Query().Get("collection") != "net.radiantware.uttt.move" {
			t.Errorf("unexpected query: %s", r.URL.RawQuery)
		}
		if i > 0 && r.URL.Query().Get("cursor") != "next" {
			t.Errorf("second page without the cursor: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(pages[i]))
		i++
	}))
	defer srv.Close()

	got, err := New(srv.URL).ListRecords("did:plc:x", "net.radiantware.uttt.move")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[2].URI != "at://c/3" || i != 2 {
		t.Fatalf("got %d records over %d pages", len(got), i)
	}
}

func TestCreateRecordRejectsEmptyRef(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"uri":"","cid":""}`))
	}))
	defer srv.Close()
	_, err := New(srv.URL).CreateRecord(&Account{DID: "did:plc:x", Token: "t"}, "c", map[string]any{})
	if err == nil {
		t.Fatal("empty uri/cid accepted")
	}
}

func TestPutRecordSendsExplicitRkey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["rkey"] != "net.radiantware.uttt.game" {
			t.Errorf("rkey is %v", body["rkey"])
		}
		_, _ = w.Write([]byte(`{"uri":"at://did:plc:x/com.atproto.lexicon.schema/net.radiantware.uttt.game","cid":"bafy"}`))
	}))
	defer srv.Close()
	ref, err := New(srv.URL).PutRecord(&Account{DID: "did:plc:x", Token: "t"},
		"com.atproto.lexicon.schema", "net.radiantware.uttt.game", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if ref.CID != "bafy" {
		t.Fatalf("ref %+v", ref)
	}
}

func TestResolveLexicon(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("nsid") != "net.radiantware.uttt.game" {
			t.Errorf("nsid is %q", r.URL.Query().Get("nsid"))
		}
		if r.Header.Get("Authorization") != "Bearer t" {
			t.Errorf("resolution must be authenticated: %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"uri":"at://did:plc:x/com.atproto.lexicon.schema/net.radiantware.uttt.game","cid":"bafy","schema":{"lexicon":1}}`))
	}))
	defer srv.Close()
	uri, cid, schema, err := New(srv.URL).ResolveLexicon(&Account{Token: "t"}, "net.radiantware.uttt.game")
	if err != nil {
		t.Fatal(err)
	}
	if uri == "" || cid != "bafy" || len(schema) == 0 {
		t.Fatalf("got %q %q %s", uri, cid, schema)
	}
}

func TestSplitURI(t *testing.T) {
	for uri, want := range map[string]string{
		"at://did:plc:x/net.radiantware.uttt.move/3abc": "3abc",
	} {
		coll, rkey, err := splitURI(uri)
		if err != nil || rkey != want || coll != "net.radiantware.uttt.move" {
			t.Fatalf("%s -> %q %q %v", uri, coll, rkey, err)
		}
	}
	if _, _, err := splitURI("https://example.com/x"); err == nil {
		t.Fatal("non-AT-URI accepted")
	}
}
