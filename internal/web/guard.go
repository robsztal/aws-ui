package web

import (
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"net/http"
	"strings"
)

// guard wpuszcza tylko przeglądarkę otwartą linkiem startowym. Sprawdzanie
// Host chroni przed DNS rebinding, a Origin przed żądaniami z obcych stron.
type guard struct {
	token, cookie string
	hosts         map[string]bool
	port          int
}

func newGuard(port int) *guard {
	return &guard{
		token: rand.Text(), port: port,
		// Ciasteczka nie rozróżniają portów, stąd port w nazwie.
		cookie: fmt.Sprintf("aws-ui-%d", port),
		hosts:  map[string]bool{fmt.Sprintf("127.0.0.1:%d", port): true, fmt.Sprintf("localhost:%d", port): true},
	}
}

func (g *guard) valid(token string) bool {
	return subtle.ConstantTimeCompare([]byte(token), []byte(g.token)) == 1
}

func (g *guard) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")

		if !g.hosts[r.Host] {
			http.Error(w, "niedozwolony Host", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if !g.hosts[strings.TrimPrefix(r.Header.Get("Origin"), "http://")] {
				http.Error(w, "niedozwolony Origin", http.StatusForbidden)
				return
			}
		}
		if r.URL.Path == "/login" && r.Method == http.MethodGet {
			if !g.valid(r.URL.Query().Get("token")) {
				http.Error(w, "nieprawidłowy token", http.StatusForbidden)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: g.cookie, Value: g.token, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		if c, err := r.Cookie(g.cookie); err != nil || !g.valid(c.Value) {
			http.Error(w, "Brak dostępu. Otwórz link wypisany w terminalu przy starcie aws-ui.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
