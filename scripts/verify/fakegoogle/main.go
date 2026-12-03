// Command fakegoogle serves the stand-in for the Google sign-in of internal/gcpauth/gcpauthtest
// on this machine, and behind it the fixture project beta-project of internal/gcptest for
// the survey, for the browser walk of the setup wizard on Google Cloud
// (web/scripts/setup-gcp-signin-check.mjs) and for runs of `clanker gcp`. Never use it for a
// real sign-in. The wizard reaches it with CLANKER_TEST_GOOGLE_ENDPOINT. With --client-dir it
// writes the OAuth client of the stand-in there, as the Google Cloud console gives it.
package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/statik/site-reliability-clanker/internal/gcpauth/gcpauthtest"
	"github.com/statik/site-reliability-clanker/internal/gcptest"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:7185", "listen address, on the loopback interface")
	clientDir := flag.String("client-dir", "", "directory for oauth-client.json, such as "+
		"<home>/.clanker/gcp")
	flag.Parse()
	if err := serve(*addr, *clientDir); err != nil {
		fmt.Fprintln(os.Stderr, "fakegoogle:", err)
		os.Exit(1)
	}
}

func serve(addr, clientDir string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("the address %q is not host:port: %w", addr, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("the address %q is not on the loopback interface", addr)
	}
	project := &gcptest.Project{ID: "beta-project", Survey: gcptest.FixtureSurvey()}
	server, err := gcpauthtest.StartWith(addr, project.Handler())
	if err != nil {
		return err
	}
	defer server.Close()
	if clientDir != "" {
		if err := server.WriteClient(clientDir); err != nil {
			return fmt.Errorf("write the OAuth client: %w", err)
		}
	}
	fmt.Printf("fakegoogle: the stand-in for Google answers at %s\n", server.URL)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	return nil
}
