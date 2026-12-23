// Command spike renders one package-local HTML document to a PNG, to test
// whether go-webengine can back the imprint compiler.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"
	_ "time/tzdata" // -timezone must work on hosts without a zone database

	"github.com/go-webengine/engine"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "spike:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stderr io.Writer) error {
	var opts renderOptions
	flags := flag.NewFlagSet("spike", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&opts.Dir, "dir", "", "package root directory (required)")
	flags.StringVar(&opts.HTML, "html", "index.html", "HTML document, relative to -dir")
	out := flags.String("out", "", "output PNG path (required)")
	flags.IntVar(&opts.Width, "width", 800, "output width in pixels")
	flags.IntVar(&opts.Height, "height", 480, "output height in pixels")
	dataPath := flags.String("data", "", "JSON file; renders -html as a Go template with .Data and .Context")
	generatedAt := flags.String("generated-at", "", "RFC 3339 generation time for -data (default now)")
	timezone := flags.String("timezone", "UTC", "IANA timezone for -data dates")
	flags.DurationVar(&opts.Timeout, "timeout", 15*time.Second, "render deadline; scripts get half")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if opts.Dir == "" || *out == "" {
		return fmt.Errorf("-dir and -out are required")
	}

	if *dataPath != "" {
		view, err := loadView(*dataPath, *generatedAt, *timezone, opts.Width, opts.Height)
		if err != nil {
			return err
		}
		opts.View = view
	}

	res, err := render(ctx, opts)
	for _, line := range res.Log {
		fmt.Fprintln(stderr, line)
	}
	for _, u := range res.Refused {
		fmt.Fprintln(stderr, "refused:", u)
	}
	if err != nil {
		return err
	}
	data, err := engine.EncodePNG(res.Image)
	if err != nil {
		return fmt.Errorf("encode PNG: %w", err)
	}
	return os.WriteFile(*out, data, 0o644)
}
