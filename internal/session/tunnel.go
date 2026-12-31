// Package session prowadzi tunele SSM jako procesy "aws ssm start-session".
package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Request struct {
	Profile, Region, Target string
	Host                    string // pusty = port na samej instancji
	RemotePort, LocalPort   int    // LocalPort 0 = dowolny wolny
}

type State string

const (
	Starting State = "uruchamianie"
	Ready    State = "działa"
	Ended    State = "zakończony"
)

type Tunnel struct {
	Request
	ID     int
	State  State
	Output string
}

func (t Tunnel) Active() bool { return t.State != Ended }

type entry struct {
	Tunnel
	sessionID string
	proc      *process
	done      chan struct{}
}

// Terminate zamyka sesję po stronie AWS.
type Terminate func(ctx context.Context, profile, region, sessionID string) error

type Manager struct {
	mu        sync.Mutex
	next      int
	closed    bool
	items     map[int]*entry
	terminate Terminate
	command   func(Request) *exec.Cmd
}

func NewManager(t Terminate) *Manager {
	return &Manager{items: map[int]*entry{}, terminate: t, command: awsCommand}
}

var (
	targetRe  = regexp.MustCompile(`^(i|mi)-[0-9a-f]{8,17}$`)
	hostRe    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.:_-]{0,252})$`)
	sessionRe = regexp.MustCompile(`Starting session with SessionId: (\S+)`)
)

func (r Request) validate() error {
	switch {
	case !targetRe.MatchString(r.Target):
		return errors.New("nieprawidłowe ID instancji")
	case r.Host != "" && !hostRe.MatchString(r.Host):
		return errors.New("nieprawidłowy host docelowy")
	case r.RemotePort < 1 || r.RemotePort > 65535:
		return errors.New("port zdalny musi być z zakresu 1-65535")
	case r.LocalPort < 0 || r.LocalPort > 65535:
		return errors.New("port lokalny musi być z zakresu 1-65535")
	}
	return nil
}

func awsArgs(r Request) []string {
	doc := "AWS-StartPortForwardingSession"
	params := map[string][]string{
		"portNumber":      {strconv.Itoa(r.RemotePort)},
		"localPortNumber": {strconv.Itoa(r.LocalPort)},
	}
	if r.Host != "" {
		doc += "ToRemoteHost"
		params["host"] = []string{r.Host}
	}
	js, _ := json.Marshal(params)
	return []string{"ssm", "start-session", "--target", r.Target, "--document-name", doc,
		"--parameters", string(js), "--profile", r.Profile, "--region", r.Region}
}

func awsCommand(r Request) *exec.Cmd { return exec.Command("aws", awsArgs(r)...) }

func (m *Manager) Start(r Request) error {
	if err := r.validate(); err != nil {
		return err
	}
	// Zajęty port wykrywamy od razu, zamiast czekać na błąd z pluginu.
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", r.LocalPort))
	if err != nil {
		return fmt.Errorf("port lokalny %d jest niedostępny", r.LocalPort)
	}
	r.LocalPort = ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("program jest zamykany")
	}
	for _, e := range m.items {
		if e.Active() && e.LocalPort == r.LocalPort {
			return fmt.Errorf("port lokalny %d jest już użyty przez inny tunel", r.LocalPort)
		}
	}
	m.next++
	e := &entry{Tunnel: Tunnel{Request: r, ID: m.next, State: Starting}, done: make(chan struct{})}
	cmd := m.command(r)
	out := &output{m: m, e: e}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = 2 * time.Second
	e.proc, err = startProcess(cmd)
	if err != nil {
		return fmt.Errorf("nie udało się uruchomić AWS CLI: %w", err)
	}
	m.items[e.ID] = e
	go func() {
		err := cmd.Wait()
		e.proc.release()
		m.mu.Lock()
		e.State = Ended
		if strings.TrimSpace(e.Output) == "" && err != nil {
			e.Output = err.Error()
		}
		m.mu.Unlock()
		close(e.done)
	}()
	return nil
}

// output zbiera końcówkę wyjścia procesu i wyłapuje z niej stan sesji.
type output struct {
	m *Manager
	e *entry
}

const maxOutput = 4096

func (o *output) Write(p []byte) (int, error) {
	o.m.mu.Lock()
	defer o.m.mu.Unlock()
	o.e.Output += string(p)
	if o.e.sessionID == "" {
		// Wymagamy końca linii, żeby nie wziąć uciętego ID.
		if i := strings.LastIndexByte(o.e.Output, '\n'); i >= 0 {
			if g := sessionRe.FindStringSubmatch(o.e.Output[:i]); g != nil {
				o.e.sessionID = g[1]
			}
		}
	}
	if o.e.State == Starting && strings.Contains(o.e.Output, "Waiting for connections") {
		o.e.State = Ready
	}
	if n := len(o.e.Output); n > maxOutput {
		o.e.Output = strings.ToValidUTF8(o.e.Output[n-maxOutput:], "")
	}
	return len(p), nil
}

func (m *Manager) List() []Tunnel {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Tunnel, 0, len(m.items))
	for _, e := range m.items {
		out = append(out, e.Tunnel)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

// Remove zatrzymuje tunel (jeśli działa) i usuwa go z listy.
func (m *Manager) Remove(id int) {
	m.mu.Lock()
	e := m.items[id]
	delete(m.items, id)
	m.mu.Unlock()
	if e != nil {
		m.stop(e)
	}
}

func (m *Manager) stop(e *entry) {
	m.mu.Lock()
	active, sid := e.Active(), e.sessionID
	m.mu.Unlock()
	if !active {
		return
	}
	e.proc.kill()
	if sid != "" && m.terminate != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// Lokalny proces już nie żyje, więc błąd oznacza tylko sesję do wygaśnięcia.
		_ = m.terminate(ctx, e.Profile, e.Region, sid)
	}
	select {
	case <-e.done:
	case <-time.After(5 * time.Second):
	}
}

// StopAll zamyka wszystkie tunele i blokuje uruchamianie nowych.
func (m *Manager) StopAll() {
	m.mu.Lock()
	m.closed = true
	all := make([]*entry, 0, len(m.items))
	for _, e := range m.items {
		all = append(all, e)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, e := range all {
		wg.Add(1)
		go func() { defer wg.Done(); m.stop(e) }()
	}
	wg.Wait()
}
