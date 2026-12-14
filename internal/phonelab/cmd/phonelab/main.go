// Command phonelab runs the launch lab (internal/phonelab, docs/phone-local.md
// step 0) on loopback and takes its commands from the terminal.
//
//	scripts/phonelab
//
// A phone needs a trusted HTTPS origin to keep a service worker. Tailscale
// gives one in front of the lab, for as long as this runs in a second
// terminal (Ctrl-C ends it and leaves nothing configured):
//
//	tailscale serve --https=8443 7399
//
// The phone then opens https://<this machine's tailnet name>:8443/. On
// the desk, http://localhost:7399/ is a secure context by itself.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/jmckible/pneu/internal/phonelab"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:7399", "loopback address to listen on")
	out := flag.String("out", defaultOut(), "file the results are appended to, one JSON object a line")
	trace := flag.Bool("trace", false, "print each request's time and route as it arrives, and append it to trace.log beside -out")
	flag.Parse()

	// Loopback only: the lab has no identity check, and what reaches it
	// from a phone comes through tailscale serve.
	ap, err := netip.ParseAddrPort(*listen)
	if err != nil || !ap.Addr().IsLoopback() {
		log.Fatalf("phonelab: -listen must be a loopback address and port, not %q", *listen)
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o700); err != nil {
		log.Fatalf("phonelab: %v", err)
	}
	f, err := os.OpenFile(*out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		log.Fatalf("phonelab: %v", err)
	}
	defer f.Close()

	lab, err := phonelab.New(f, os.Stdout)
	if err != nil {
		log.Fatalf("phonelab: %v", err)
	}
	tracePath := filepath.Join(filepath.Dir(*out), "trace.log")
	if *trace {
		t, err := os.OpenFile(tracePath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			log.Fatalf("phonelab: %v", err)
		}
		defer t.Close()
		lab.Trace = io.MultiWriter(os.Stdout, t)
	}
	ln, err := net.Listen("tcp", ap.String())
	if err != nil {
		log.Fatalf("phonelab: %v", err)
	}
	srv := &http.Server{Handler: lab.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { log.Fatalf("phonelab: %v", srv.Serve(ln)) }()

	fmt.Printf("phonelab: http://localhost:%d/ on the desk\n", ap.Port())
	fmt.Printf("phonelab: for a phone, in another terminal: tailscale serve --https=8443 %d\n", ap.Port())
	fmt.Printf("phonelab: results are appended to %s\n", *out)
	if *trace {
		fmt.Printf("phonelab: requests are appended to %s\n", tracePath)
	}
	fmt.Printf("commands:\n%s\n", phonelab.Help)

	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		if reply := lab.Command(in.Text()); reply != "" {
			fmt.Println(reply)
		}
	}
	// No terminal (stdin closed): keep serving until killed.
	select {}
}

func defaultOut() string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "phonelab-results.jsonl"
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "pneu-phonelab", "results.jsonl")
}
