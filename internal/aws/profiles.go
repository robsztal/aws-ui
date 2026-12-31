// Package aws czyta profile z ~/.aws i odpytuje usługi AWS.
package aws

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Login mówi, którą komendą CLI odświeża się poświadczenia profilu.
type Login int

const (
	LoginNone    Login = iota // klucze statyczne, role, credential_process
	LoginSSO                  // aws sso login
	LoginConsole              // aws login
)

type Profile struct {
	Name   string
	Region string
	Login  Login
}

// Profiles zwraca profile z plików config i credentials, posortowane po nazwie.
func Profiles() ([]Profile, error) {
	found := map[string]*Profile{}
	for _, f := range []struct {
		env, name string
		config    bool
	}{{"AWS_CONFIG_FILE", "config", true}, {"AWS_SHARED_CREDENTIALS_FILE", "credentials", false}} {
		path := os.Getenv(f.env)
		if path == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, err
			}
			path = filepath.Join(home, ".aws", f.name)
		}
		file, err := os.Open(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		err = parse(file, f.config, found)
		file.Close()
		if err != nil {
			return nil, err
		}
	}
	out := make([]Profile, 0, len(found))
	for _, p := range found {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func parse(r io.Reader, config bool, found map[string]*Profile) error {
	var cur *Profile
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(sc.Text(), "\ufeff"))
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			cur = nil
			end := strings.IndexByte(line, ']')
			if end < 0 {
				continue
			}
			name := strings.TrimSpace(line[1:end])
			if config && name != "default" {
				// Pozostałe sekcje, np. sso-session i services, to nie profile.
				fields := strings.Fields(name)
				if len(fields) < 2 || fields[0] != "profile" {
					continue
				}
				name = strings.Trim(strings.TrimSpace(strings.TrimPrefix(name, "profile")), `"'`)
			}
			if found[name] == nil {
				found[name] = &Profile{Name: name}
			}
			cur = found[name]
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || cur == nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "region":
			cur.Region = strings.TrimSpace(value)
		case "sso_session", "sso_start_url":
			cur.Login = LoginSSO
		case "login_session":
			cur.Login = LoginConsole
		}
	}
	return sc.Err()
}
