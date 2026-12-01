package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestRemoteRuleSetRedirectDoesNotForwardCredentials(t *testing.T) {
	received := make(chan http.Header, 1)
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Clone()
		fmt.Fprint(w, `{"version":1,"rules":[{"domain":"example.com"}]}`)
	}))
	defer destination.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusFound)
	}))
	defer source.Close()
	address, err := url.Parse(source.URL + "?token=example-token")
	if err != nil {
		t.Fatal(err)
	}
	address.User = url.UserPassword("user", "example-password")
	if _, err := FetchRemoteRuleSet(context.Background(), address.String()); err != nil {
		t.Fatal(err)
	}
	headers := <-received
	if headers.Get("Referer") != "" || headers.Get("Authorization") != "" {
		t.Fatal("redirected request forwarded source credentials")
	}
}
