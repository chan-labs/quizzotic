// SPDX-License-Identifier: Apache-2.0

// Command devbucket is a stand-in for an S3-compatible bucket for local
// development, the docker-free alternative to Garage that `mise run dev` uses
// when docker is missing. It serves one bucket, path-style put, get and delete
// only, keeps objects in a directory and checks every request's AWS Signature
// Version 4 with its own code, so a signing bug in the client cannot hide.
// DEV ONLY: it is not part of the quizzotic binary and must never face a
// network.
//
//	DEVBUCKET_ACCESS_KEY_ID=... DEVBUCKET_SECRET_ACCESS_KEY=... \
//	go run ./tools/devbucket -listen 127.0.0.1:8098 -dir .dev/bucket
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8098", "address to listen on (keep it on loopback)")
	dir := flag.String("dir", ".dev/bucket", "directory the objects are kept in")
	name := flag.String("bucket", "quizzotic-dev", "name of the one bucket served")
	region := flag.String("region", "garage", "region requests must be signed for")
	flag.Parse()
	s := &Server{
		Dir: *dir, Bucket: *name, Region: *region,
		AccessKeyID:     os.Getenv("DEVBUCKET_ACCESS_KEY_ID"),
		SecretAccessKey: os.Getenv("DEVBUCKET_SECRET_ACCESS_KEY"),
	}
	if err := run(*listen, s); err != nil {
		fmt.Fprintln(os.Stderr, "devbucket:", err)
		os.Exit(1)
	}
}

func run(listen string, s *Server) error {
	if s.AccessKeyID == "" || s.SecretAccessKey == "" {
		return errors.New("set DEVBUCKET_ACCESS_KEY_ID and DEVBUCKET_SECRET_ACCESS_KEY")
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{Addr: listen, Handler: s, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	slog.Info("dev bucket listening", "addr", listen, "bucket", s.Bucket, "dir", s.Dir)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		return err
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
