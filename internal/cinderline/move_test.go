package cinderline

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The contract's own example.
func TestProofOfTheContract(t *testing.T) {
	if got, want := proof("cinderline-example-secret", strings.Repeat("a", 64), "new.cinderline.dev"), "7185b4da4353b6a75b8fae12aa92e8de96e3dda47c28ccfe092c8e889695b9fb"; got != want {
		t.Errorf("proof = %s, want the contract's %s", got, want)
	}
}

// Without an id there is nothing to ask a proof for, and nothing is sent.
func TestProveNeedsATokenWithAnID(t *testing.T) {
	for _, token := range []string{"", "secret", "|secret", "x|secret", "0|secret", "42|"} {
		if err := New("https://old.example.com", token, "1").Prove(context.Background(), http.DefaultClient, "new.example.com"); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: %v", token, err)
		}
	}
}

// Only a 401 with the code is a moved workspace; its report stays queued. A
// refused token and a move that is still busy are what they were.
func TestMovedIsTheCodedRefusal(t *testing.T) {
	for _, c := range []struct {
		status             int
		body               string
		moved, undelivered bool
	}{
		{401, `{"message":"m","code":"workspace_moved","moved_to":"https://new.cinderline.dev"}`, true, true},
		{401, `{"message":"Unauthenticated."}`, false, false},
		{403, `{"message":"m","code":"workspace_moved","moved_to":"https://new.cinderline.dev"}`, false, false},
		{503, `{"message":"being moved"}`, false, true},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
			_, _ = io.WriteString(w, c.body)
		}))
		_, err := New(srv.URL, "42|secret", "1").Next(context.Background(), "A-1", NextRequest{})
		srv.Close()
		var m *MovedError
		if errors.As(err, &m) != c.moved || c.moved && m.To != "https://new.cinderline.dev" || Undelivered(err) != c.undelivered {
			t.Errorf("%d %s: %v, undelivered %v", c.status, c.body, err, Undelivered(err))
		}
	}
}
