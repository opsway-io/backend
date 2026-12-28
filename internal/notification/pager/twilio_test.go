package pager

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTwilioSendsSMSAndCalls(t *testing.T) {
	var paths, bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		if user != "AC1" || pass != "tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = r.ParseForm()
		paths = append(paths, r.URL.Path)
		bodies = append(bodies, r.Form.Get("Body")+r.Form.Get("Twiml"))
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	p := NewTwilio("AC1", "tok", "+4500000000")
	p.BaseURL = srv.URL
	if err := p.SendSMS(context.Background(), "+4511111111", "API down"); err != nil {
		t.Fatal(err)
	}
	if err := p.Call(context.Background(), "+4511111111", "API <down> & out"); err != nil {
		t.Fatal(err)
	}
	if paths[0] != "/2010-04-01/Accounts/AC1/Messages.json" || paths[1] != "/2010-04-01/Accounts/AC1/Calls.json" {
		t.Fatalf("unexpected paths %v", paths)
	}
	if !strings.Contains(bodies[1], "API &lt;down&gt; &amp; out") {
		t.Fatalf("TwiML not escaped: %s", bodies[1])
	}
}

func TestNilTwilioIsNotConfigured(t *testing.T) {
	var p *Twilio = NewTwilio("", "tok", "+45")
	if p != nil {
		t.Fatal("expected nil pager without credentials")
	}
	if err := p.SendSMS(context.Background(), "+45", "x"); err != ErrNotConfigured {
		t.Fatalf("expected ErrNotConfigured, got %v", err)
	}
}
