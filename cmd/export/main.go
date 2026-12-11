/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Command export writes the custom resources describing an existing
// authentik instance, for importing it under the operator. It only reads from
// authentik. See docs/guides/importing.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"rka.sh/authentik-operator/internal/authentik"
	"rka.sh/authentik-operator/internal/export"
)

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "export:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		url        = fs.String("url", os.Getenv("AUTHENTIK_URL"), "authentik base URL (default $AUTHENTIK_URL)")
		tokenFile  = fs.String("token-file", "", "file holding the API token (default $AUTHENTIK_TOKEN)")
		caFile     = fs.String("ca-file", "", "PEM bundle to verify authentik's certificate")
		namespace  = fs.String("namespace", "", "namespace to write the resources into (required)")
		connection = fs.String("connection", "", "name of the AuthentikConnection they use (required)")
		output     = fs.String("output", "-", "file to write, or - for standard output")
		timeout    = fs.Duration("timeout", 2*time.Minute, "give up after this long")
		apps       stringList
	)
	fs.Var(&apps, "application", "export only this application slug, with its providers and bindings; repeatable")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *namespace == "" || *connection == "" || *url == "" {
		fs.Usage()
		return fmt.Errorf("-url, -namespace and -connection are required")
	}

	token := os.Getenv("AUTHENTIK_TOKEN")
	if *tokenFile != "" {
		raw, err := os.ReadFile(*tokenFile)
		if err != nil {
			return err
		}
		token = strings.TrimSpace(string(raw))
	}
	cfg := authentik.Config{BaseURL: *url, Token: token}
	if *caFile != "" {
		ca, err := os.ReadFile(*caFile)
		if err != nil {
			return err
		}
		cfg.CABundle = ca
	}
	client, err := authentik.New(cfg)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	res, err := export.Export(ctx, client, export.Options{
		Namespace: *namespace, Connection: *connection, Applications: apps,
	})
	if err != nil {
		return err
	}

	w := stdout
	if *output != "-" {
		f, err := os.Create(*output)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		w = f
	}
	if err := export.Write(w, res); err != nil {
		return err
	}
	for _, n := range res.Notes {
		_, _ = fmt.Fprintln(stderr, "note:", n)
	}
	_, _ = fmt.Fprintf(stderr, "exported %d resources\n", len(res.Objects))
	return nil
}
