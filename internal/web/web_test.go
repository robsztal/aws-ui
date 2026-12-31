package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/robsztal/aws-ui/internal/aws"
	"github.com/robsztal/aws-ui/internal/session"
)

type fakeAWS struct {
	err   error
	scope aws.Scope
}

func (f *fakeAWS) Login(context.Context, aws.Profile) error { return f.err }
func (f *fakeAWS) Instances(_ context.Context, s aws.Scope) ([]aws.Instance, string, error) {
	f.scope = s
	return []aws.Instance{{ID: "i-0123456789abcdef0", Name: "<b>bastion</b>", Ping: "Online", Online: true}}, "", f.err
}
func (f *fakeAWS) Pipelines(context.Context, aws.Scope) ([]aws.Pipeline, error) {
	now := time.Now()
	return []aws.Pipeline{{Name: "deploy", Status: "Failed", Started: &now}}, f.err
}
func (f *fakeAWS) Pipeline(context.Context, aws.Scope, string) ([]aws.Stage, error) {
	return []aws.Stage{{Name: "Build", Status: "InProgress", Actions: []aws.Action{{Name: "test", URL: "javascript:alert(1)"}}}}, f.err
}

func server(t *testing.T) (*Server, *fakeAWS) {
	t.Helper()
	f := &fakeAWS{}
	s, err := New(f, session.NewManager(nil), 8765)
	if err != nil {
		t.Fatal(err)
	}
	s.profiles = func() ([]aws.Profile, error) {
		return []aws.Profile{{Name: "default", Region: "eu-west-1", Login: aws.LoginSSO}, {Name: "prod"}}, nil
	}
	return s, f
}

func do(s *Server, method, path, body string, change func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "127.0.0.1:8765"
	r.Header.Set("Origin", "http://127.0.0.1:8765")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(&http.Cookie{Name: s.guard.cookie, Value: s.guard.token})
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestGuard(t *testing.T) {
	s, _ := server(t)
	for name, c := range map[string]struct {
		method, path string
		change       func(*http.Request)
		want         int
	}{
		"ok":            {"GET", "/instances", nil, 200},
		"obcy host":     {"GET", "/instances", func(r *http.Request) { r.Host = "evil.test:8765" }, 403},
		"brak cookie":   {"GET", "/instances", func(r *http.Request) { r.Header.Del("Cookie") }, 403},
		"obcy origin":   {"POST", "/tunnels", func(r *http.Request) { r.Header.Set("Origin", "http://evil.test") }, 403},
		"brak origin":   {"POST", "/tunnels", func(r *http.Request) { r.Header.Del("Origin") }, 403},
		"zły token":     {"GET", "/login?token=x", nil, 403},
		"dobry token":   {"GET", "/login?token=" + s.guard.token, func(r *http.Request) { r.Header.Del("Cookie") }, 303},
		"static chroni": {"GET", "/static/app.js", func(r *http.Request) { r.Header.Del("Cookie") }, 403},
	} {
		if got := do(s, c.method, c.path, "", c.change).Code; got != c.want {
			t.Errorf("%s: %d, chcę %d", name, got, c.want)
		}
	}
}

func TestPages(t *testing.T) {
	s, f := server(t)
	for path, want := range map[string]string{
		"/instances": "Instancje SSM",
		"/tunnels?profile=prod&target=i-1&region=us-east-1":     `value="i-1"`,
		"/pipelines?name=a%26b":                                 "name=a%26b",
		"/instances?profile=nie-ma":                             "nie ma profilu",
		"/fragments/instances?region=--x":                       "nieprawidłowy region",
		"/fragments/instances":                                  "&lt;b&gt;bastion",
		"/fragments/pipelines?profile=default&region=us-east-1": "profile=default&amp;region=us-east-1&amp;name=deploy",
		"/fragments/pipeline?name=deploy":                       "#ZgotmplZ",
		"/fragments/tunnels":                                    "Brak tuneli",
	} {
		w := do(s, "GET", path, "", nil)
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d, brak %q w:\n%s", path, w.Code, want, w.Body)
		}
	}
	do(s, "GET", "/fragments/instances", "", nil)
	if f.scope != (aws.Scope{Profile: "default", Region: "eu-west-1"}) {
		t.Errorf("scope: %+v", f.scope)
	}
}

func TestErrorsAndLogin(t *testing.T) {
	s, f := server(t)
	f.err = errors.New("token expired")
	if b := do(s, "GET", "/fragments/pipelines", "", nil).Body.String(); !strings.Contains(b, "token expired") || !strings.Contains(b, "Zaloguj profil default") {
		t.Error(b)
	}
	if b := do(s, "GET", "/fragments/pipelines?profile=prod", "", nil).Body.String(); strings.Contains(b, "Zaloguj") {
		t.Error("przycisk logowania dla profilu bez logowania")
	}
	f.err = nil
	if do(s, "POST", "/aws-login", "profile=default", nil).Header().Get("HX-Refresh") != "true" {
		t.Error("brak odświeżenia po logowaniu")
	}
	if b := do(s, "POST", "/tunnels", "target=zle&remote_port=1", nil).Body.String(); !strings.Contains(b, "nieprawidłowe ID") {
		t.Error(b)
	}
}
