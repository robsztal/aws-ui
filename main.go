// aws-ui to lokalny interfejs webowy do AWS: sesje SSM, tunele i CodePipeline.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/robsztal/aws-ui/internal/aws"
	"github.com/robsztal/aws-ui/internal/session"
	"github.com/robsztal/aws-ui/internal/web"
)

func main() {
	port := flag.Int("port", 8765, "port lokalny (0 = dowolny wolny)")
	noOpen := flag.Bool("no-open", false, "nie otwieraj przeglądarki")
	flag.Parse()
	if err := run(*port, !*noOpen); err != nil {
		log.Fatal(err)
	}
}

func run(port int, open bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Tylko loopback: kto otworzy to UI, działa z uprawnieniami AWS użytkownika.
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return fmt.Errorf("nie mogę nasłuchiwać na porcie %d (użyj -port): %w", port, err)
	}
	actual := ln.Addr().(*net.TCPAddr).Port

	clients := aws.New()
	tunnels := session.NewManager(clients.TerminateSession)
	defer tunnels.StopAll()

	ui, err := web.New(clients, tunnels, actual)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: ui.Handler(), ReadHeaderTimeout: 10 * time.Second}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	url := ui.LoginURL()
	fmt.Println("aws-ui działa pod adresem:", url)
	fmt.Println("Ctrl+C kończy program i zamyka tunele.")
	if open {
		if err := openBrowser(url); err != nil {
			log.Println("nie udało się otworzyć przeglądarki:", err)
		}
	}

	select {
	case <-ctx.Done():
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if srv.Shutdown(shutdown) != nil {
		srv.Close()
	}
	return nil
}

func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}
