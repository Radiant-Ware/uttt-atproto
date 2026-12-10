package pds

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"accessJwt":"jwt","did":"did:plc:x","handle":"thing-x.pds.wickd.xyz"}`))
	}))
	defer srv.Close()
	a := &Account{Handle: "thing-x", Password: "pw"}
	if err := New(srv.URL).Login(a); err != nil {
		t.Fatal(err)
	}
	if a.Token != "jwt" || a.DID != "did:plc:x" || a.Handle != "thing-x.pds.wickd.xyz" {
		t.Fatalf("account %+v", a)
	}
}

func TestLoginWithoutTokenFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"did":"did:plc:x"}`))
	}))
	defer srv.Close()
	if err := New(srv.URL).Login(&Account{Handle: "h", Password: "p"}); err == nil {
		t.Fatal("login without a token succeeded")
	}
}

func TestDeleteRecord(t *testing.T) {
	var gotPath, gotRkey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var body map[string]string
		_ = jsonDecode(r.Body, &body)
		gotRkey = body["rkey"]
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	err := New(srv.URL).DeleteRecord(&Account{DID: "did:plc:x", Token: "t"},
		"at://did:plc:x/net.radiantware.uttt.move/3abc")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/xrpc/com.atproto.repo.deleteRecord" || gotRkey != "3abc" {
		t.Fatalf("path %q rkey %q", gotPath, gotRkey)
	}
	if err := New(srv.URL).DeleteRecord(&Account{}, "nonsense"); err == nil {
		t.Fatal("non-AT-URI accepted by DeleteRecord")
	}
}

func TestAuthorOf(t *testing.T) {
	if got := AuthorOf("at://did:plc:abc/net.radiantware.uttt.move/3k"); got != "did:plc:abc" {
		t.Fatalf("AuthorOf = %q", got)
	}
}

func TestNewTrimsTrailingSlash(t *testing.T) {
	if got := New("https://pds.example/").Base; got != "https://pds.example" {
		t.Fatalf("Base = %q", got)
	}
}

func TestErrorFormatting(t *testing.T) {
	if got := (&Error{Status: 500, Code: "InternalServerError"}).Error(); got == "" {
		t.Fatal("empty error string")
	}
	if got := (&Error{Status: 400, Code: "X", Message: "why"}).Error(); got != "X (400): why" {
		t.Fatalf("got %q", got)
	}
}

func TestDoWithoutJSONErrorBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("<html>gateway</html>"))
	}))
	defer srv.Close()
	err := New(srv.URL).Do(http.MethodGet, "/xrpc/x", "", nil, nil)
	xe, ok := err.(*Error)
	if !ok || xe.Code == "" || xe.Status != 502 {
		t.Fatalf("got %#v", err)
	}
}

func TestDoNetworkError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // nothing listening now
	if err := New(url).Do(http.MethodGet, "/xrpc/x", "", nil, nil); err == nil {
		t.Fatal("request to a closed server returned no error")
	}
}

func TestDoDecodesIntoOut(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"did":"did:plc:x"}`))
	}))
	defer srv.Close()
	var out struct {
		DID string `json:"did"`
	}
	if err := New(srv.URL).Do(http.MethodGet, "/xrpc/x", "", nil, &out); err != nil || out.DID != "did:plc:x" {
		t.Fatalf("out %+v err %v", out, err)
	}
}
