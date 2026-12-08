package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"github.com/statik/site-reliability-clanker/internal/setup"
)

// runSetup serves the first-run wizard on the loopback address and opens it in the
// browser. For the local target it also runs the control plane, in this process.
func runSetup(ctx context.Context, o options) error {
	if err := checkSetupAddr(o.setupAddr); err != nil {
		return err
	}
	if o.inApp {
		ctx = stopWithParent(ctx)
	}
	// The wizard opens the page of the access portal that approves a sign-in with IAM
	// Identity Center: in the browser of the person, also when the app shows the wizard.
	var openURL func(string)
	if !o.noBrowser {
		openURL = openBrowser
	}
	wizard, err := setup.New(ctx, setup.Config{
		OpenURL: openURL,
		DataDir: o.dataDir, Version: version, DashboardURL: "http://" + o.addr,
		InApp: o.inApp, Packs: packChoices(o), Region: o.region,
		Layers: awsLayers{o: o}, Checkout: wizardCheckout(o), Release: o.release,
		Tofu: opentofu(o), GCP: gcpWizardInstaller(o),
		StartLocal: localStarter(o),
	})
	if err != nil {
		return err
	}
	return serveWizard(ctx, o, wizard)
}

// checkSetupAddr refuses an address that is not a loopback address: the wizard acts with the
// cloud sign-in of the person, so it does not listen on other addresses.
func checkSetupAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("read --setup-addr %q: %w", addr, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("--setup-addr must be a loopback address such as 127.0.0.1:7069: "+
			"the wizard acts with your cloud sign-in, so it does not listen on %s", host)
	}
	return nil
}

// wizardCheckout returns the checkout that the wizard runs from, or an empty string. A
// released binary unpacks only the platform files, and deploys its own release on AWS. The
// checkout fills the field of a build from a checkout, for development.
func wizardCheckout(o options) string {
	if _, err := os.Stat(filepath.Join(o.sourceDir, "build", "runner", "Dockerfile")); err == nil {
		return o.sourceDir
	}
	return ""
}

// localStarter returns the function that starts the control plane of the local target in this
// process, for the wizard.
func localStarter(o options) func(ctx context.Context, env, operator string, t3Approvers int,
	packs []string) error {
	return func(ctx context.Context, env, operator string, t3Approvers int,
		packs []string) error {
		local := o
		local.env, local.cloud, local.demo = env, "local", true
		local.operator = operator
		if t3Approvers != 0 {
			local.t3Approvers = strconv.Itoa(t3Approvers)
		}
		if err := startWith(&local, packs); err != nil {
			return err
		}
		go func() {
			if err := up(ctx, local); err != nil {
				slog.Error("control plane stopped", "error", err)
			}
		}()
		return nil
	}
}

// serveWizard serves the wizard on the setup address until the context ends.
func serveWizard(ctx context.Context, o options, wizard *setup.Server) error {
	handler, err := wizard.Handler(o.setupAddr)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", o.setupAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w; another `clanker setup` may run, or set "+
			"--setup-addr", o.setupAddr, err)
	}
	address := fmt.Sprintf("http://%s/?token=%s", o.setupAddr, wizard.Token())
	fmt.Printf("The setup wizard runs. Open this address in your browser:\n\n  %s\n\n"+
		"Press Ctrl+C to stop.\n", address)
	if !o.noBrowser && !o.inApp {
		openBrowser(address)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			slog.Error("stop the wizard", "error", err)
		}
	}()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("wizard on %s: %w", o.setupAddr, err)
	}
	return nil
}

// stopWithParent returns a context that ends when the program that started this one is
// gone. The macOS app is that program: after a forced quit of the app, the wizard and the
// control plane must not stay and hold their ports.
func stopWithParent(ctx context.Context) context.Context {
	ctx, cancel := context.WithCancel(ctx)
	parent := os.Getppid()
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if os.Getppid() != parent {
					slog.Warn("the app that started the wizard is gone; stopping")
					cancel()
					return
				}
			}
		}
	}()
	return ctx
}

// openBrowser shows the address in the default browser. A failure is not an error: the
// address is printed, and the person can open it by hand.
func openBrowser(address string) {
	program, args := "xdg-open", []string{address}
	switch runtime.GOOS {
	case "darwin":
		program = "open"
	case "windows":
		program, args = "rundll32", []string{"url.dll,FileProtocolHandler", address}
	}
	if err := exec.Command(program, args...).Start(); err != nil {
		slog.Warn("could not open the browser; open the address by hand", "error", err)
	}
}
