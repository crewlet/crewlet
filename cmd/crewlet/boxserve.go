package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/boxproto"
	"github.com/crewlet/crewlet/internal/boxserve"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// boxLeaseCheck is how often the helper asks whether its box's lease lapsed.
const boxLeaseCheck = 5 * time.Second

// runBoxServe is `crewlet box-serve`, the helper inside a kubernetes box
// (ADR-0192): it makes the box its pod's Secret describes, serves the remote
// box protocol for it over TLS, and exits once the box ended.
func runBoxServe(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("box-serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("box-serve: takes no arguments")
	}
	name, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("box-serve: reading the pod's name: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return boxServe(ctx, boxServeOptions{
		Dir: sandbox.KubeBoxDir, StateDir: sandbox.KubeBoxStateDir, Home: boxproto.Home, ID: name,
		Listen: fmt.Sprintf(":%d", sandbox.KubeBoxPort), Tick: boxLeaseCheck, Cgroup: boxserve.CgroupRoot,
	})
}

// boxServeOptions are where the helper reads its box and serves it.
type boxServeOptions struct {
	Dir, StateDir, Home, ID, Listen string
	// Tick is how often the lease is checked and the box's usage sampled.
	Tick time.Duration
	// Cgroup is where the box's cgroup v2 accounting is read.
	Cgroup string
	// ready, where set, is told the address the helper serves on.
	ready func(net.Addr)
}

func boxServe(ctx context.Context, o boxServeOptions) error {
	read := func(key string) ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(o.Dir, key))
		if err != nil {
			return nil, fmt.Errorf("box-serve: reading the box's %s: %w", key, err)
		}
		return b, nil
	}
	raw, err := read(sandbox.KubeBoxCreate)
	if err != nil {
		return err
	}
	var req boxproto.CreateBox
	if err = json.Unmarshal(raw, &req); err != nil {
		return fmt.Errorf("box-serve: the box's %s does not decode: %w", sandbox.KubeBoxCreate, err)
	}
	token, err := read(sandbox.KubeBoxToken)
	if err != nil {
		return err
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(o.Dir, sandbox.KubeBoxCert), filepath.Join(o.Dir, sandbox.KubeBoxKey))
	if err != nil {
		return fmt.Errorf("box-serve: loading the box's certificate: %w", err)
	}
	backend, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: o.StateDir, Home: o.Home})
	if err != nil {
		return fmt.Errorf("box-serve: %w", err)
	}
	usage := boxserve.NewCgroupUsage(o.Cgroup, nil)
	one, err := boxserve.NewOne(ctx, backend, o.ID, req, string(token), boxserve.OneOptions{Usage: usage.Usage})
	if err != nil {
		return fmt.Errorf("box-serve: making the box: %w", err)
	}
	ln, err := new(net.ListenConfig).Listen(ctx, "tcp", o.Listen)
	if err != nil {
		_ = one.End(ctx)
		return fmt.Errorf("box-serve: %w", err)
	}
	srv := &http.Server{
		Handler:           one.Handler(),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13},
		ReadHeaderTimeout: 30 * time.Second,
	}
	served := make(chan error, 1)
	go func() { served <- srv.ServeTLS(ln, "", "") }()
	if o.ready != nil {
		o.ready(ln.Addr())
	}
	shutdown := func() {
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(bounded)
	}
	ticker := time.NewTicker(o.Tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			// THE POD IS STOPPING: end the box's processes before the kubelet
			// kills them, so none outlives its helper.
			err := one.End(ctx)
			shutdown()
			return err
		case <-one.Done():
			shutdown()
			return nil
		case <-ticker.C:
			usage.Sample()
			one.Expire(ctx)
		case err := <-served:
			_ = one.End(ctx)
			return fmt.Errorf("box-serve: %w", err)
		}
	}
}
