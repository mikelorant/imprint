package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"os"
	"time"
)

// documentView is what a -data document template sees. html/template escapes
// both fields for the context they are used in.
type documentView struct {
	Data    any
	Context renderContext
}

type renderContext struct {
	GeneratedAt int64  `json:"generatedAt"` // Unix seconds
	Timezone    string `json:"timezone"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
}

// loadView reads one JSON document and the render context. An empty timezone
// keeps time.Local, which Go takes from TZ or else the system. Any other one
// replaces time.Local, because the engine's scripts have no other way to learn
// it: their Date reads time.Local.
func loadView(dataPath, generatedAt, timezone string, width, height int) (*documentView, error) {
	raw, err := os.ReadFile(dataPath)
	if err != nil {
		return nil, fmt.Errorf("read data: %w", err)
	}
	var data any
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&data); err != nil {
		return nil, fmt.Errorf("decode data %s: %w", dataPath, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("decode data %s: more than one JSON value", dataPath)
	}

	at := time.Now()
	if generatedAt != "" {
		if at, err = time.Parse(time.RFC3339, generatedAt); err != nil {
			return nil, fmt.Errorf("-generated-at: %w", err)
		}
	}
	// LoadLocation reads "" as UTC, not as the local zone.
	if timezone != "" {
		loc, err := time.LoadLocation(timezone)
		if err != nil {
			return nil, fmt.Errorf("-timezone: %w", err)
		}
		time.Local = loc
	}

	return &documentView{
		Data:    data,
		Context: renderContext{GeneratedAt: at.Unix(), Timezone: time.Local.String(), Width: width, Height: height},
	}, nil
}

// compose executes the document as an HTML template over view.
func compose(name string, document []byte, view *documentView) ([]byte, error) {
	tmpl, err := template.New(name).Option("missingkey=error").Parse(string(document))
	if err != nil {
		return nil, fmt.Errorf("parse template: %w", err)
	}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, view); err != nil {
		return nil, fmt.Errorf("execute template: %w", err)
	}
	return out.Bytes(), nil
}
