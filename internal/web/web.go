// Package web serwuje interfejs HTML.
package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/robsztal/aws-ui/internal/aws"
	"github.com/robsztal/aws-ui/internal/session"
)

//go:embed templates static
var files embed.FS

// AWS to operacje, których potrzebuje UI.
type AWS interface {
	Login(context.Context, aws.Profile) error
	Instances(context.Context, aws.Scope) ([]aws.Instance, string, error)
	Pipelines(context.Context, aws.Scope) ([]aws.Pipeline, error)
	Pipeline(context.Context, aws.Scope, string) ([]aws.Stage, error)
}

type Server struct {
	aws      AWS
	tunnels  *session.Manager
	guard    *guard
	tmpl     *template.Template
	profiles func() ([]aws.Profile, error)
}

func New(a AWS, t *session.Manager, port int) (*Server, error) {
	tmpl, err := template.New("").Funcs(template.FuncMap{
		"when": func(t *time.Time) string {
			if t == nil {
				return "–"
			}
			return t.Local().Format("2006-01-02 15:04:05")
		},
		"statusClass": statusClass,
	}).ParseFS(files, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &Server{aws: a, tunnels: t, guard: newGuard(port), tmpl: tmpl, profiles: aws.Profiles}, nil
}

func statusClass(s string) string {
	switch s {
	case "Succeeded", "Online", string(session.Ready):
		return "ok"
	case "Failed", "ConnectionLost", "Abandoned":
		return "bad"
	case "InProgress", "Stopping", string(session.Starting):
		return "busy"
	}
	return "idle"
}

func (s *Server) LoginURL() string {
	return fmt.Sprintf("http://127.0.0.1:%d/login?token=%s", s.guard.port, s.guard.token)
}

func (s *Server) Handler() http.Handler {
	static, _ := fs.Sub(files, "static")
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.Handle("GET /{$}", http.RedirectHandler("/instances", http.StatusSeeOther))
	for _, tab := range []string{"instances", "tunnels", "pipelines"} {
		mux.HandleFunc("GET /"+tab, func(w http.ResponseWriter, r *http.Request) { s.page(w, r, tab) })
	}
	mux.HandleFunc("GET /fragments/instances", s.instances)
	mux.HandleFunc("GET /fragments/tunnels", s.tunnelList)
	mux.HandleFunc("GET /fragments/pipelines", s.pipelines)
	mux.HandleFunc("GET /fragments/pipeline", s.pipeline)
	mux.HandleFunc("POST /tunnels", s.startTunnel)
	mux.HandleFunc("POST /tunnels/{id}/remove", s.removeTunnel)
	mux.HandleFunc("POST /aws-login", s.awsLogin)
	return s.guard.wrap(mux)
}

// view to dane wspólne dla stron i fragmentów.
type view struct {
	Tab            string
	Profiles       []aws.Profile
	Profile        aws.Profile
	Region         string // wpisany przez użytkownika, może być pusty
	Target, Name   string
	Error, Warning string
	Data           any
}

func (v view) Scope() aws.Scope {
	if v.Region != "" {
		return aws.Scope{Profile: v.Profile.Name, Region: v.Region}
	}
	return aws.Scope{Profile: v.Profile.Name, Region: v.Profile.Region}
}

// Query przenosi wybrany profil i region do kolejnych linków.
func (v view) Query() template.URL {
	q := url.Values{"profile": {v.Profile.Name}}
	if v.Region != "" {
		q.Set("region", v.Region)
	}
	return template.URL(q.Encode())
}

func (v view) CanLogin() bool { return v.Profile.Login != aws.LoginNone }

var regionRe = regexp.MustCompile(`^[a-z]{2,4}(-[a-z]+)+-\d{1,2}$`)

// view czyta profil i region z żądania; przyjmuje wyłącznie istniejące profile.
func (s *Server) view(r *http.Request) (view, error) {
	v := view{Region: strings.TrimSpace(r.FormValue("region"))}
	var err error
	if v.Profiles, err = s.profiles(); err != nil {
		return v, err
	}
	if len(v.Profiles) == 0 {
		return v, errors.New("brak profili AWS, skonfiguruj pierwszy komendą: aws configure sso")
	}
	want := r.FormValue("profile")
	found := false
	for _, p := range v.Profiles {
		if p.Name == want || (want == "" && p.Name == "default") {
			v.Profile, found = p, true
		}
	}
	if !found {
		if want != "" {
			return v, fmt.Errorf("nie ma profilu %q", want)
		}
		v.Profile = v.Profiles[0]
	}
	if v.Region != "" && !regionRe.MatchString(v.Region) {
		v.Region = ""
		return v, errors.New("nieprawidłowy region")
	}
	return v, nil
}

func (s *Server) render(w http.ResponseWriter, name string, v view) {
	var b bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&b, name, v); err != nil {
		log.Println("szablon:", err)
		http.Error(w, "błąd szablonu", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	b.WriteTo(w)
}

func (s *Server) page(w http.ResponseWriter, r *http.Request, tab string) {
	v, err := s.view(r)
	v.Tab, v.Target, v.Name = tab, r.FormValue("target"), r.FormValue("name")
	if err != nil {
		v.Error = err.Error()
	}
	s.render(w, "page", v)
}

// fragment odpowiada zawsze kodem 200, bo htmx nie podmienia treści przy błędach HTTP.
func (s *Server) fragment(w http.ResponseWriter, r *http.Request, name string, load func(context.Context, *view) error) {
	v, err := s.view(r)
	v.Name = r.FormValue("name")
	if err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		err = load(ctx, &v)
	}
	if err != nil {
		v.Error = err.Error()
		name = "error"
	}
	s.render(w, name, v)
}

func (s *Server) instances(w http.ResponseWriter, r *http.Request) {
	s.fragment(w, r, "instances", func(ctx context.Context, v *view) (err error) {
		v.Data, v.Warning, err = s.aws.Instances(ctx, v.Scope())
		return err
	})
}

func (s *Server) pipelines(w http.ResponseWriter, r *http.Request) {
	s.fragment(w, r, "pipelines", func(ctx context.Context, v *view) (err error) {
		v.Data, err = s.aws.Pipelines(ctx, v.Scope())
		return err
	})
}

func (s *Server) pipeline(w http.ResponseWriter, r *http.Request) {
	s.fragment(w, r, "pipeline", func(ctx context.Context, v *view) (err error) {
		v.Data, err = s.aws.Pipeline(ctx, v.Scope(), v.Name)
		return err
	})
}

func (s *Server) tunnelList(w http.ResponseWriter, r *http.Request) {
	s.render(w, "tunnels", view{Data: s.tunnels.List()})
}

func (s *Server) startTunnel(w http.ResponseWriter, r *http.Request) {
	v, err := s.view(r)
	if err == nil {
		err = s.start(r, v.Scope())
	}
	out := view{Data: s.tunnels.List()}
	if err != nil {
		out.Error = err.Error()
	}
	s.render(w, "tunnel-result", out)
}

func (s *Server) start(r *http.Request, scope aws.Scope) error {
	if scope.Region == "" {
		return errors.New("profil nie ma domyślnego regionu, podaj region")
	}
	remote, err := strconv.Atoi(strings.TrimSpace(r.FormValue("remote_port")))
	if err != nil {
		return errors.New("podaj port zdalny")
	}
	local := 0
	if l := strings.TrimSpace(r.FormValue("local_port")); l != "" {
		if local, err = strconv.Atoi(l); err != nil {
			return errors.New("port lokalny musi być liczbą")
		}
	}
	return s.tunnels.Start(session.Request{
		Profile: scope.Profile, Region: scope.Region,
		Target: strings.TrimSpace(r.FormValue("target")), Host: strings.TrimSpace(r.FormValue("host")),
		RemotePort: remote, LocalPort: local,
	})
}

func (s *Server) removeTunnel(w http.ResponseWriter, r *http.Request) {
	if id, err := strconv.Atoi(r.PathValue("id")); err == nil {
		s.tunnels.Remove(id)
	}
	s.tunnelList(w, r)
}

func (s *Server) awsLogin(w http.ResponseWriter, r *http.Request) {
	v, err := s.view(r)
	if err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
		defer cancel()
		err = s.aws.Login(ctx, v.Profile)
	}
	if err != nil {
		v.Error = err.Error()
		s.render(w, "error", v)
		return
	}
	w.Header().Set("HX-Refresh", "true")
}
