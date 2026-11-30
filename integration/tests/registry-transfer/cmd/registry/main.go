// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"crypto/subtle"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	registryserver "github.com/google/go-containerregistry/pkg/registry"
)

type config struct {
	listen   string
	storage  string
	username string
	password string
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "vm-integration-registry: %v\n", err)
		os.Exit(1)
	}
}

func run(arguments []string, stdin io.Reader, stdout io.Writer) error {
	if len(arguments) > 0 && arguments[0] == "inspect" {
		return inspectRegistry(arguments[1:], stdin, stdout)
	}
	return serveRegistry(arguments)
}

func serveRegistry(arguments []string) error {
	settings := config{}
	flags := flag.NewFlagSet("vm-integration-registry", flag.ContinueOnError)
	flags.StringVar(&settings.listen, "listen", "0.0.0.0:5000", "registry listen address")
	flags.StringVar(&settings.storage, "storage", "/var/lib/vm-integration-registry", "registry blob directory")
	flags.StringVar(&settings.username, "username", "", "required basic-auth username")
	flags.StringVar(&settings.password, "password", "", "required basic-auth password")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected registry argument %q", flags.Arg(0))
	}
	if settings.username == "" || settings.password == "" {
		return errors.New("username and password are required")
	}
	if err := os.MkdirAll(settings.storage, 0o700); err != nil {
		return fmt.Errorf("create registry storage: %w", err)
	}

	blobs, err := newStreamingDiskBlobStore(settings.storage)
	if err != nil {
		return err
	}
	streaming := newStreamingUploadHandler(
		registryserver.New(
			registryserver.Logger(log.New(os.Stderr, "registry: ", log.LstdFlags)),
			registryserver.WithBlobHandler(blobs),
		),
		blobs,
	)
	handler := authenticatedRegistry(streaming, settings.username, settings.password)
	server := &http.Server{
		Addr:              settings.listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	serveErr := server.ListenAndServe()
	closeErr := streaming.Close()
	if serveErr != nil {
		serveErr = fmt.Errorf("serve registry: %w", serveErr)
	}
	return errors.Join(serveErr, closeErr)
}

func authenticatedRegistry(next http.Handler, username, password string) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		providedUser, providedPassword, ok := request.BasicAuth()
		userMatches := subtle.ConstantTimeCompare([]byte(providedUser), []byte(username)) == 1
		passwordMatches := subtle.ConstantTimeCompare([]byte(providedPassword), []byte(password)) == 1
		if !ok || !userMatches || !passwordMatches {
			response.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
			response.Header().Set("WWW-Authenticate", `Basic realm="vm integration registry"`)
			http.Error(response, "authentication required", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(response, request)
	})
}
