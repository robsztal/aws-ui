package session

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestMain udaje aws: "parent" uruchamia "child" (plugin), który trzyma port.
func TestMain(m *testing.M) {
	switch os.Getenv("FAKE_AWS") {
	case "parent":
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), "FAKE_AWS=child")
		c.Stdout = os.Stdout
		c.Run()
		os.Exit(0)
	case "child":
		ln, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv("FAKE_PORT"))
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		fmt.Println("Starting session with SessionId: test-123")
		fmt.Println("Waiting for connections...")
		time.Sleep(time.Minute)
		ln.Close()
		os.Exit(0)
	case "fail":
		fmt.Println("TargetNotConnected")
		os.Exit(254)
	}
	os.Exit(m.Run())
}

func fake(mode string) func(Request) *exec.Cmd {
	return func(r Request) *exec.Cmd {
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), "FAKE_AWS="+mode, fmt.Sprintf("FAKE_PORT=%d", r.LocalPort))
		return c
	}
}

func waitState(t *testing.T, m *Manager, want State) Tunnel {
	t.Helper()
	for range 200 {
		if l := m.List(); len(l) > 0 && l[0].State == want {
			return l[0]
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("brak stanu %q: %+v", want, m.List())
	return Tunnel{}
}

var req = Request{Profile: "p", Region: "eu-west-1", Target: "i-0123456789abcdef0", RemotePort: 5432}

func TestStopKillsProcessTreeAndTerminatesSession(t *testing.T) {
	for _, how := range []string{"Remove", "StopAll"} {
		t.Run(how, func(t *testing.T) {
			var ended string
			m := NewManager(func(_ context.Context, _, _, id string) error { ended = id; return nil })
			m.command = fake("parent")
			if err := m.Start(req); err != nil {
				t.Fatal(err)
			}
			tun := waitState(t, m, Ready)
			addr := fmt.Sprintf("127.0.0.1:%d", tun.LocalPort)
			if c, err := net.Dial("tcp", addr); err != nil {
				t.Fatal("tunel nie nasłuchuje:", err)
			} else {
				c.Close()
			}
			if how == "Remove" {
				m.Remove(tun.ID)
			} else {
				m.StopAll()
				if m.Start(req) == nil {
					t.Error("Start po StopAll powinien się nie udać")
				}
			}
			if ended != "test-123" {
				t.Errorf("sesja w AWS niezamknięta: %q", ended)
			}
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				t.Fatal("proces potomny nadal trzyma port:", err)
			}
			ln.Close()
		})
	}
}

func TestFailureKeepsOutput(t *testing.T) {
	m := NewManager(nil)
	m.command = fake("fail")
	if err := m.Start(req); err != nil {
		t.Fatal(err)
	}
	if out := waitState(t, m, Ended).Output; !strings.Contains(out, "TargetNotConnected") {
		t.Fatalf("output: %q", out)
	}
}

func TestBusyPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	r := req
	r.LocalPort = ln.Addr().(*net.TCPAddr).Port
	if NewManager(nil).Start(r) == nil {
		t.Fatal("zajęty port powinien dać błąd")
	}
}

func TestValidateAndArgs(t *testing.T) {
	for _, change := range []func(*Request){
		func(r *Request) { r.Target = "--debug" },
		func(r *Request) { r.Host = "--x" },
		func(r *Request) { r.Host = `a","b` },
		func(r *Request) { r.RemotePort = 0 },
		func(r *Request) { r.LocalPort = 70000 },
	} {
		r := req
		change(&r)
		if r.validate() == nil {
			t.Errorf("przyjęto %+v", r)
		}
	}
	r := req
	r.Host, r.LocalPort = "db.example.internal", 15432
	if err := r.validate(); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(awsArgs(r), " ")
	for _, want := range []string{"AWS-StartPortForwardingSessionToRemoteHost", `"host":["db.example.internal"]`, `"localPortNumber":["15432"]`, "--profile p"} {
		if !strings.Contains(args, want) {
			t.Errorf("brak %s w %s", want, args)
		}
	}
}
