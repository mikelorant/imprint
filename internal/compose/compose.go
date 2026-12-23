// Package compose binds normalized data and a render context to a content
// package's HTML template, producing the document a renderer draws.
package compose

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"os"
	"syscall"
	"time"
)

// RenderContext is passed into HTML templates as .Context.
type RenderContext struct {
	GeneratedAt int64  `json:"generatedAt"` // Unix seconds, captured once per invocation
	Timezone    string `json:"timezone"`    // Resolved location name (from TZ or system local)
	Width       int    `json:"width"`
	Height      int    `json:"height"`
}

// Document is the composed HTML document and its render settings.
type Document struct {
	HTML       []byte
	Root       string // Package root directory (asset root)
	BasePath   string // Package-relative template path (used for virtual base URL)
	Width      int
	Height     int
	JavaScript bool
	Timeout    time.Duration
	Location   *time.Location // Resolved timezone for JS Date (time.Local); nil keeps process time.Local
}

// Composer binds normalized data and render context into a Document.
type Composer interface {
	Compose(ctx context.Context, data any, rctx RenderContext) (Document, error)
}

// maxTemplateBytes is the size limit of a template file.
const maxTemplateBytes = 16 << 20

// HTMLTemplate is a Composer over one package-local Go html/template.
type HTMLTemplate struct {
	template   *template.Template
	root       string
	path       string
	javascript bool
	timeout    time.Duration
	location   *time.Location
}

var _ Composer = (*HTMLTemplate)(nil)

// NewHTMLTemplate reads and parses templatePath, which is relative to root and
// may not leave it, even through a symlink. The remaining arguments are copied
// into every composed Document.
func NewHTMLTemplate(root, templatePath string, javascript bool, timeout time.Duration, loc *time.Location) (*HTMLTemplate, error) {
	source, err := readTemplate(root, templatePath)
	if err != nil {
		return nil, fmt.Errorf("template %q: %w", templatePath, err)
	}
	parsed, err := template.New(templatePath).Option("missingkey=error").Parse(string(source))
	if err != nil {
		return nil, fmt.Errorf("template %q: %w", templatePath, err)
	}
	return &HTMLTemplate{
		template:   parsed,
		root:       root,
		path:       templatePath,
		javascript: javascript,
		timeout:    timeout,
		location:   loc,
	}, nil
}

func readTemplate(rootDir, path string) ([]byte, error) {
	// os.Root refuses absolute paths, ".." and symlinks that leave the root.
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	// Without O_NONBLOCK, opening a FIFO waits for a writer.
	file, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file (%s)", info.Mode().Type())
	}
	// One byte past the limit tells an over-limit file from one that fits.
	source, err := io.ReadAll(io.LimitReader(file, maxTemplateBytes+1))
	if err != nil {
		return nil, err
	}
	if len(source) > maxTemplateBytes {
		return nil, fmt.Errorf("larger than %d bytes", maxTemplateBytes)
	}
	return source, nil
}

// Compose executes the template with data as .Data and rctx as .Context. The
// Document takes its dimensions from rctx.
func (t *HTMLTemplate) Compose(ctx context.Context, data any, rctx RenderContext) (Document, error) {
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	if rctx.Width <= 0 || rctx.Height <= 0 {
		return Document{}, fmt.Errorf("template %q: dimensions %dx%d are not positive", t.path, rctx.Width, rctx.Height)
	}
	view := struct {
		Data    any
		Context RenderContext
	}{Data: jsNumbers(data), Context: rctx}
	var html bytes.Buffer
	if err := t.template.Execute(&html, view); err != nil {
		return Document{}, fmt.Errorf("template %q: %w", t.path, err)
	}
	return Document{
		HTML:       html.Bytes(),
		Root:       t.root,
		BasePath:   t.path,
		Width:      rctx.Width,
		Height:     rctx.Height,
		JavaScript: t.javascript,
		Timeout:    t.timeout,
		Location:   t.location,
	}, nil
}

// jsNumber is a json.Number that stays a number when a template puts it alone
// into a script. html/template quotes a lone json.Number because it is a
// fmt.Stringer and not a json.Marshaler.
type jsNumber string

// MarshalJSON returns the number literal, rejecting text that is not one.
func (n jsNumber) MarshalJSON() ([]byte, error) {
	return json.Marshal(json.Number(n))
}

// jsNumbers copies the maps and slices of a decoded JSON value, replacing each
// json.Number with a jsNumber. The input is not modified.
func jsNumbers(value any) any {
	switch value := value.(type) {
	case json.Number:
		return jsNumber(value)
	case map[string]any:
		object := make(map[string]any, len(value))
		for key, item := range value {
			object[key] = jsNumbers(item)
		}
		return object
	case []any:
		array := make([]any, len(value))
		for i, item := range value {
			array[i] = jsNumbers(item)
		}
		return array
	}
	return value
}
