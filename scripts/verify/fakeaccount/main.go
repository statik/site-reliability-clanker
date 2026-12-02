// Command fakeaccount serves the fixture account of internal/setup/awstest on this machine,
// in the wire formats of the AWS SDK, for the browser walk of the setup wizard
// (web/scripts/setup-aws-survey-check.mjs). Never use it for a real control plane. The
// wizard reaches it with AWS_ENDPOINT_URL. It reads the variables SRC_FIXTURE_* at each
// call, as the stand-ins of web/scripts/fixtures/aws-account do, so start it with the same
// ones as the wizard.
package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/statik/site-reliability-clanker/internal/setup/awstest"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:7184", "listen address, on the loopback interface")
	flag.Parse()
	if err := serve(*addr); err != nil {
		fmt.Fprintln(os.Stderr, "fakeaccount:", err)
		os.Exit(1)
	}
}

func serve(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("the address %q is not host:port: %w", addr, err)
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("the address %q is not on the loopback interface", addr)
	}
	server := &http.Server{Addr: addr, Handler: awstest.Fixture(),
		ReadHeaderTimeout: 10 * time.Second}
	fmt.Printf("fakeaccount: the fixture account answers at http://%s\n", addr)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
