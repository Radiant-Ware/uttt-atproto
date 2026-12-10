// Command lexicons publishes this project's Lexicon schemas as
// com.atproto.lexicon.schema records, and checks that they resolve.
//
// A schema resolves only when both halves agree: a DNS TXT record at the
// NSID's authority domain naming a DID, and a record with the NSID as its key
// in that DID's repository. Publishing to any other account therefore leaves
// resolution broken, which -check shows.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/radiant-ware/uttt-atproto/internal/pds"
)

const schemaCollection = "com.atproto.lexicon.schema"

var errNotPublished = errors.New("no schema record at the DID the authority record names")

type lexiconFile struct {
	Lexicon     int             `json:"lexicon"`
	ID          string          `json:"id"`
	Description string          `json:"description,omitempty"`
	Defs        json.RawMessage `json:"defs"`
}

func main() {
	var (
		credsPath = flag.String("creds", "secrets/owner.env", "credentials file (KEY=VALUE)")
		prefix    = flag.String("prefix", "OWNER", "credential prefix: <PREFIX>_HANDLE and <PREFIX>_APP_PASSWORD")
		dir       = flag.String("dir", "lexicons", "directory holding the Lexicon JSON files")
		pdsURL    = flag.String("pds", "", "PDS base URL (default: PDS in the credentials file)")
		handle    = flag.String("handle", "", "account handle (default: <PREFIX>_HANDLE in the credentials file)")
		doPublish = flag.Bool("publish", false, "write the schema records")
		doDelete  = flag.Bool("delete", false, "delete the schema records")
		doResolve = flag.Bool("resolve", true, "resolve each NSID by hand: DNS TXT, DID document, record")
	)
	flag.Parse()

	files, err := collect(*dir)
	if err != nil {
		die("%v", err)
	}
	if len(files) == 0 {
		die("no Lexicon JSON files under %s", *dir)
	}

	creds, err := loadCreds(*credsPath)
	if err != nil {
		die("%v", err)
	}
	h, password := *handle, creds[*prefix+"_APP_PASSWORD"]
	if h == "" {
		h = creds[*prefix+"_HANDLE"]
	}
	if h == "" || password == "" {
		die("%s needs %s_HANDLE (or -handle) and %s_APP_PASSWORD", *credsPath, *prefix, *prefix)
	}
	base := *pdsURL
	if base == "" {
		base = creds["PDS"]
	}
	if base == "" {
		die("%s needs PDS (or -pds)", *credsPath)
	}
	c := pds.New(base)
	a := &pds.Account{Handle: h, Password: password}
	if err := c.Login(a); err != nil {
		die("%v", err)
	}
	fmt.Printf("publishing as %s (%s); authority record %s\n", a.Handle, a.DID, creds["LEXICON_TXT"])
	if creds["LEXICON_TXT"] != "" && !strings.Contains(creds["LEXICON_TXT"], a.DID) {
		fmt.Printf("WARNING: %s does not name %s, so nothing published here will resolve\n",
			creds["LEXICON_TXT"], a.DID)
	}

	written := map[string]string{} // nsid -> uri
	for _, f := range files {
		if *doPublish {
			ref, err := c.PutRecord(a, schemaCollection, f.ID, map[string]any{
				"$type":       schemaCollection,
				"lexicon":     f.Lexicon,
				"id":          f.ID,
				"description": f.Description,
				"defs":        f.Defs,
			})
			if err != nil {
				die("%v", err)
			}
			written[f.ID] = ref.URI
			fmt.Printf("published %-38s %s\n", f.ID, ref.URI)
		}
		if *doResolve {
			uri, cid, err := resolve(f.ID)
			switch {
			case err == nil:
				fmt.Printf("resolves  %-38s %s %s\n", f.ID, uri, cid)
			case errors.Is(err, errNotPublished):
				fmt.Printf("not yet   %-38s %v\n", f.ID, err)
			default:
				fmt.Printf("error     %-38s %v\n", f.ID, err)
			}
		}
	}

	if *doDelete {
		for _, f := range files {
			uri, ok := written[f.ID]
			if !ok {
				uri = fmt.Sprintf("at://%s/%s/%s", a.DID, schemaCollection, f.ID)
			}
			if err := c.DeleteRecord(a, uri); err != nil {
				fmt.Fprintf(os.Stderr, "lexicons: %v\n", err)
				continue
			}
			fmt.Printf("deleted   %s\n", uri)
		}
	}
}

func collect(dir string) ([]lexiconFile, error) {
	var out []lexiconFile
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || filepath.Ext(path) != ".json" || info.Name() == "build.json" {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var f lexiconFile
		if err := json.Unmarshal(raw, &f); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if f.ID == "" || len(f.Defs) == 0 {
			return fmt.Errorf("%s: needs id and defs", path)
		}
		out = append(out, f)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, err
}

func loadCreds(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	creds := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		creds[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return creds, nil
}

func die(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "lexicons: "+format+"\n", args...)
	os.Exit(1)
}

// resolve performs the resolution the spec describes, step by step, instead of
// trusting a service to do it: TXT at _lexicon.<authority domain>, the DID it
// names, that DID's PDS, and the schema record keyed by the NSID. The PDS this
// project uses does not implement com.atproto.lexicon.resolveLexicon, and doing
// it here is the same work a resolver does.
func resolve(nsid string) (uri, cid string, err error) {
	authority, err := authorityDomain(nsid)
	if err != nil {
		return "", "", err
	}
	txts, err := net.DefaultResolver.LookupTXT(context.Background(), "_lexicon."+authority)
	if err != nil {
		return "", "", fmt.Errorf("TXT _lexicon.%s: %w", authority, err)
	}
	var did string
	for _, t := range txts {
		if v, ok := strings.CutPrefix(t, "did="); ok {
			did = v
		}
	}
	if did == "" {
		return "", "", fmt.Errorf("no did= record at _lexicon.%s", authority)
	}
	endpoint, err := pdsEndpoint(did)
	if err != nil {
		return "", "", err
	}
	var rec struct {
		URI   string          `json:"uri"`
		CID   string          `json:"cid"`
		Value json.RawMessage `json:"value"`
	}
	q := url.Values{}
	q.Set("repo", did)
	q.Set("collection", schemaCollection)
	q.Set("rkey", nsid)
	c := pds.New(endpoint)
	path := "/xrpc/com.atproto.repo.getRecord?" + q.Encode()
	if err := c.Do(http.MethodGet, path, "", nil, &rec); err != nil {
		var xe *pds.Error
		if errors.As(err, &xe) && xe.Code == "RecordNotFound" {
			return "", "", fmt.Errorf("%w: %s at %s", errNotPublished, nsid, endpoint)
		}
		return "", "", err
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Value, &body); err != nil {
		return "", "", fmt.Errorf("schema record %s: %w", rec.URI, err)
	}
	if body.ID != nsid {
		return "", "", fmt.Errorf("record at %s says id %q", rec.URI, body.ID)
	}
	return rec.URI, rec.CID, nil
}

// authorityDomain turns an NSID into the domain its authority record lives at:
// net.radiantware.uttt.game -> uttt.radiantware.net.
func authorityDomain(nsid string) (string, error) {
	parts := strings.Split(nsid, ".")
	if len(parts) < 3 {
		return "", fmt.Errorf("%q is not an NSID with an authority section", nsid)
	}
	authority := parts[:len(parts)-1]
	var rev []string
	for i := len(authority) - 1; i >= 0; i-- {
		rev = append(rev, authority[i])
	}
	return strings.Join(rev, "."), nil
}

// pdsEndpoint finds the #atproto_pds service in a DID document. did:plc is
// resolved through the PLC directory; other methods are not supported here.
func pdsEndpoint(did string) (string, error) {
	var urlStr string
	switch {
	case strings.HasPrefix(did, "did:plc:"):
		urlStr = "https://plc.directory/" + did
	case strings.HasPrefix(did, "did:web:"):
		host := strings.ReplaceAll(strings.TrimPrefix(did, "did:web:"), ":", "/")
		urlStr = "https://" + host + "/.well-known/did.json"
	default:
		return "", fmt.Errorf("unsupported DID method in %q", did)
	}
	raw, err := httpGet(urlStr)
	if err != nil {
		return "", err
	}
	var doc struct {
		Service []struct {
			ID              string `json:"id"`
			Type            string `json:"type"`
			ServiceEndpoint string `json:"serviceEndpoint"`
		} `json:"service"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", err
	}
	for _, s := range doc.Service {
		if s.ID == "#atproto_pds" || s.Type == "AtprotoPersonalDataServer" {
			return s.ServiceEndpoint, nil
		}
	}
	return "", fmt.Errorf("no #atproto_pds service in %s", did)
}

func httpGet(u string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "uttt-atproto/0.1")
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	return body, nil
}
