package netclient

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"testing"
)

func TestPairedClientReusesVerifiedTLSAndRejectsRedirects(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.Version != tls.VersionTLS13 {
			t.Errorf("unexpected TLS version: %v", r.TLS.Version)
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/destination", http.StatusTemporaryRedirect)
			return
		}
		if r.URL.Path == "/destination" {
			t.Error("paired client followed redirect")
		}
		fmt.Fprint(w, `{"status":"ok"}`)
	}))
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
	server.StartTLS()
	defer server.Close()
	client, err := New(server.URL, "test", "guest")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(server.Certificate().Raw)
	if err := client.UsePinnedCertificate(hex.EncodeToString(digest[:])); err != nil {
		t.Fatal(err)
	}
	defer client.HTTP.CloseIdleConnections()
	for i := range 2 {
		reused := false
		ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused },
		})
		var response map[string]string
		if _, err := client.Request(ctx, http.MethodGet, "/ready", nil, &response); err != nil {
			t.Fatal(err)
		}
		if reused != (i == 1) || response["status"] != "ok" {
			t.Fatalf("request %d reused=%t response=%v", i, reused, response)
		}
	}
	if status, err := client.Request(context.Background(), http.MethodGet, "/redirect", nil, nil); err == nil || status != http.StatusTemporaryRedirect {
		t.Fatalf("redirect status=%d error=%v", status, err)
	}
}
