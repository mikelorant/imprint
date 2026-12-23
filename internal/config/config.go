// Package config loads a content package's pipeline.yaml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.yaml.in/yaml/v3"
)

// fileName is the configuration file at the root of a content package.
const fileName = "pipeline.yaml"

// maxFileBytes caps pipeline.yaml, which also bounds the cost of expanding its
// aliases.
const maxFileBytes = 64 << 10

// Stage timeouts used when pipeline.yaml sets none.
const (
	DefaultSourceTimeout    = 15 * time.Second
	DefaultTransformTimeout = 5 * time.Second
	DefaultRenderTimeout    = 15 * time.Second
)

// echoedURL matches where an error message starts repeating what may be a
// destination URL: anything URL-like, or an unknown or repeated key with a path
// or query in it. The match runs to the end of the message, because a YAML
// string can hold newlines.
var echoedURL = regexp.MustCompile(`(?is)((?:field|mapping key) "?)[^\n]*[/?].*|(?:https?:|://).*`)

// echoedYAMLValue matches backtick-quoted scalar values in yaml.v3 decode
// errors so plain secrets under wrong-typed fields are not echoed.
var echoedYAMLValue = regexp.MustCompile("`[^`]*`")

const (
	defaultTransformType = "identity"
	defaultBitDepth      = 2
	defaultDithering     = "none"
	defaultOverflow      = "error"
	defaultRedirectURL   = "http://127.0.0.1:9876/callback"
	defaultClientAuth    = "body"
)

// Duration is a time.Duration written in YAML as a string such as "15s".
type Duration struct{ time.Duration }

// UnmarshalYAML parses the string form accepted by time.ParseDuration.
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	var text string
	if err := node.Decode(&text); err != nil {
		return err
	}
	parsed, err := time.ParseDuration(text)
	if err != nil {
		// err quotes the text, which may be a URL under the wrong key.
		reason, _, _ := strings.Cut(err.Error(), ` "`)
		return fmt.Errorf("line %d: %s", node.Line, reason)
	}
	d.Duration = parsed
	return nil
}

// Config is a content package's pipeline.yaml.
type Config struct {
	Version     int                `yaml:"version"`
	Name        string             `yaml:"name"`
	Source      SourceConfig       `yaml:"source"`
	Transform   TransformConfig    `yaml:"transform"`
	Render      RenderConfig       `yaml:"render"`
	Encode      EncodeConfig       `yaml:"encode"`
	Destination *DestinationConfig `yaml:"destination,omitempty"`
}

// SourceConfig says where input comes from. Path, Command, Args and the HTTP
// source's URL, Headers, Query, Form, JSON string leaves and Auth ClientID,
// ClientSecret, AuthorizeParams and TokenParams keep their ${VAR} references;
// see ExpandEnv, ExpandURL and ExpandHTTP.
type SourceConfig struct {
	Type     string            `yaml:"type"`
	Path     string            `yaml:"path,omitempty"`
	Command  string            `yaml:"command,omitempty"`
	Args     []string          `yaml:"args,omitempty"`
	URL      string            `yaml:"url,omitempty"` // secret: keep out of errors and logs
	Method   string            `yaml:"method,omitempty"`
	Headers  map[string]string `yaml:"headers,omitempty"`
	Query    map[string]string `yaml:"query,omitempty"`
	Form     map[string]string `yaml:"form,omitempty"`
	JSON     any               `yaml:"json,omitempty"`
	Auth     *AuthConfig       `yaml:"auth,omitempty"`
	Timeout  *Duration         `yaml:"timeout,omitempty"`
	MaxBytes *int64            `yaml:"max_bytes,omitempty"` // nil means the source's own limit
}

// AuthConfig configures authentication for an HTTP source. ClientID,
// ClientSecret, AuthorizeParams and TokenParams keep their ${VAR} references;
// see Expand.
type AuthConfig struct {
	Type             string            `yaml:"type"`
	Name             string            `yaml:"name"`
	ClientID         string            `yaml:"client_id"`               // secret: keep out of errors and logs
	ClientSecret     string            `yaml:"client_secret,omitempty"` // secret: keep out of errors and logs
	AuthorizeURL     string            `yaml:"authorize_url"`           // secret: keep out of errors and logs
	TokenURL         string            `yaml:"token_url"`               // secret: keep out of errors and logs
	RedirectURL      string            `yaml:"redirect_url,omitempty"`
	Scope            string            `yaml:"scope,omitempty"`
	TokenParams      map[string]string `yaml:"token_params,omitempty"`
	TokenRoot        string            `yaml:"token_root,omitempty"`
	TokenStatusField string            `yaml:"token_status_field,omitempty"`
	TokenStatusOK    any               `yaml:"token_status_ok,omitempty"`
	AuthorizeParams  map[string]string `yaml:"authorize_params,omitempty"`
	ClientAuth       string            `yaml:"client_auth,omitempty"`
	PKCE             *bool             `yaml:"pkce,omitempty"` // read with PKCEEnabled
}

// PKCEEnabled reports whether PKCE (S256) is used, which is the default.
func (a AuthConfig) PKCEEnabled() bool {
	return a.PKCE == nil || *a.PKCE
}

// TransformConfig says how input is normalised.
type TransformConfig struct {
	Type    string    `yaml:"type,omitempty"`
	File    string    `yaml:"file,omitempty"`
	Expr    string    `yaml:"expr,omitempty"`
	Timeout *Duration `yaml:"timeout,omitempty"`
}

// RenderConfig says how the template becomes an image.
type RenderConfig struct {
	Type       string    `yaml:"type"`
	Backend    string    `yaml:"backend"`
	Template   string    `yaml:"template"`
	Width      int       `yaml:"width"`
	Height     int       `yaml:"height"`
	JavaScript *bool     `yaml:"javascript,omitempty"` // read with JavaScriptEnabled
	Timeout    *Duration `yaml:"timeout,omitempty"`
}

// JavaScriptEnabled reports whether page scripts run, which is the default.
func (r RenderConfig) JavaScriptEnabled() bool {
	return r.JavaScript == nil || *r.JavaScript
}

// EncodeConfig says how the rendered image is encoded.
type EncodeConfig struct {
	Format    string   `yaml:"format"`
	BitDepth  *int     `yaml:"bit_depth,omitempty"`
	Palette   []string `yaml:"palette"`
	Dithering string   `yaml:"dithering,omitempty"`
	Overflow  string   `yaml:"overflow,omitempty"`
}

// DestinationConfig says where the encoded image goes. Path and URL keep their
// ${VAR} references; see ExpandEnv and ExpandURL.
type DestinationConfig struct {
	Type    string    `yaml:"type"`
	Path    string    `yaml:"path,omitempty"`
	URL     string    `yaml:"url,omitempty"`     // secret: keep out of errors and logs
	Timeout *Duration `yaml:"timeout,omitempty"` // nil means the destination's own limit
}

// Load reads pipeline.yaml from packageDir, fills in omitted defaults, except
// MaxBytes, JavaScript and the destination's Timeout, and validates the result.
// It does not expand ${VAR} references or read the files the configuration
// names. Its errors do not repeat URLs.
func Load(packageDir string) (Config, error) {
	root, err := os.OpenRoot(packageDir)
	if err != nil {
		return Config{}, fmt.Errorf("open package: %w", err)
	}
	defer root.Close()
	data, err := readFile(root)
	if err != nil {
		return Config{}, fmt.Errorf("read %s: %w", fileName, err)
	}
	cfg, err := decode(data)
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", fileName, redactURLs(err))
	}
	cfg.applyDefaults()
	if err := cfg.validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", fileName, redactURLs(err))
	}
	return cfg, nil
}

// redactURLs returns err, or a copy of its message with URLs and YAML scalar
// values cut out.
func redactURLs(err error) error {
	message := err.Error()
	redacted := echoedURL.ReplaceAllString(message, "${1}[redacted]")
	redacted = echoedYAMLValue.ReplaceAllString(redacted, "`[redacted]`")
	if redacted == message {
		return err
	}
	return errors.New(redacted)
}

// readFile returns pipeline.yaml, which must be a regular file of at most
// maxFileBytes.
func readFile(root *os.Root) ([]byte, error) {
	// Without O_NONBLOCK, opening a FIFO waits for a writer.
	file, err := root.OpenFile(fileName, os.O_RDONLY|syscall.O_NONBLOCK, 0)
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
	// One byte past the cap tells an oversize file from one that fits.
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileBytes {
		return nil, fmt.Errorf("larger than %d bytes", maxFileBytes)
	}
	return data, nil
}

// decode parses exactly one YAML document, rejecting unknown and repeated keys.
func decode(data []byte) (Config, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var cfg Config
	if err := decoder.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return Config{}, errors.New("file is empty")
		}
		return Config{}, err
	}
	var extra yaml.Node
	switch err := decoder.Decode(&extra); {
	case err == nil:
		return Config{}, errors.New("more than one YAML document")
	case !errors.Is(err, io.EOF):
		return Config{}, err
	}
	if err := checkNodes(data); err != nil {
		return Config{}, err
	}
	if cfg.Source.Auth != nil && cfg.Source.Auth.TokenStatusOK != nil {
		switch v := cfg.Source.Auth.TokenStatusOK.(type) {
		case int:
			cfg.Source.Auth.TokenStatusOK = int64(v)
		case uint64:
			if v > math.MaxInt64 {
				return Config{}, errors.New("source.auth.token_status_ok: integer overflows int64")
			}
			cfg.Source.Auth.TokenStatusOK = int64(v)
		}
	}
	return cfg, nil
}

// checkNodes rejects what yaml.v3 would silently change: a fraction truncated
// into an int, a null dropped from a list or turned into "" in a string map,
// and non-JSON values in source.json. Only the nodes still show them.
func checkNodes(data []byte) error {
	var nodes struct {
		Version yaml.Node `yaml:"version"`
		Source  struct {
			Args     yaml.Node `yaml:"args"`
			Headers  yaml.Node `yaml:"headers"`
			Query    yaml.Node `yaml:"query"`
			Form     yaml.Node `yaml:"form"`
			JSON     yaml.Node `yaml:"json"`
			MaxBytes yaml.Node `yaml:"max_bytes"`
			Auth     struct {
				TokenParams     yaml.Node `yaml:"token_params"`
				AuthorizeParams yaml.Node `yaml:"authorize_params"`
				TokenStatusOK   yaml.Node `yaml:"token_status_ok"`
			} `yaml:"auth"`
		} `yaml:"source"`
		Render struct {
			Width  yaml.Node `yaml:"width"`
			Height yaml.Node `yaml:"height"`
		} `yaml:"render"`
		Encode struct {
			BitDepth yaml.Node `yaml:"bit_depth"`
			Palette  yaml.Node `yaml:"palette"`
		} `yaml:"encode"`
	}
	if err := yaml.Unmarshal(data, &nodes); err != nil {
		return err
	}
	for _, field := range []struct {
		name string
		node yaml.Node
	}{
		{"version", nodes.Version},
		{"source.max_bytes", nodes.Source.MaxBytes},
		{"render.width", nodes.Render.Width},
		{"render.height", nodes.Render.Height},
		{"encode.bit_depth", nodes.Encode.BitDepth},
	} {
		value := resolveAlias(&field.node)
		// An omitted or null setting is left to the defaults and validate.
		if value.IsZero() || isNull(value) {
			continue
		}
		if value.ShortTag() != "!!int" {
			return fmt.Errorf("line %d: %s: must be a whole number", field.node.Line, field.name)
		}
	}
	for _, list := range []struct {
		name string
		node yaml.Node
	}{
		{"source.args", nodes.Source.Args},
		{"encode.palette", nodes.Encode.Palette},
	} {
		for i, entry := range resolveAlias(&list.node).Content {
			if isNull(resolveAlias(entry)) {
				return fmt.Errorf("line %d: %s[%d]: must not be null", entry.Line, list.name, i)
			}
		}
	}
	for _, m := range []struct {
		name string
		node yaml.Node
	}{
		{"source.headers", nodes.Source.Headers},
		{"source.query", nodes.Source.Query},
		{"source.form", nodes.Source.Form},
		{"source.auth.token_params", nodes.Source.Auth.TokenParams},
		{"source.auth.authorize_params", nodes.Source.Auth.AuthorizeParams},
	} {
		content := resolveAlias(&m.node).Content
		for i := 0; i+1 < len(content); i += 2 {
			if isNull(resolveAlias(content[i+1])) {
				return fmt.Errorf("line %d: %s: value must not be null", content[i+1].Line, m.name)
			}
		}
	}
	if !nodes.Source.JSON.IsZero() {
		if err := checkJSONNode(&nodes.Source.JSON, "source.json"); err != nil {
			return err
		}
	}
	if !nodes.Source.Auth.TokenStatusOK.IsZero() {
		value := resolveAlias(&nodes.Source.Auth.TokenStatusOK)
		switch value.ShortTag() {
		case "!!int", "!!str", "!!bool":
		default:
			return fmt.Errorf("line %d: source.auth.token_status_ok: must be an integer, string or boolean", value.Line)
		}
	}
	return nil
}

// checkJSONNode rejects non-string map keys and NaN/Inf floats in source.json.
func checkJSONNode(node *yaml.Node, field string) error {
	node = resolveAlias(node)
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := resolveAlias(node.Content[i])
			if key.ShortTag() != "!!str" {
				return fmt.Errorf("line %d: %s: map keys must be strings", key.Line, field)
			}
			if err := checkJSONNode(node.Content[i+1], field); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for _, entry := range node.Content {
			if err := checkJSONNode(entry, field); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		if node.ShortTag() == "!!float" {
			f, err := strconv.ParseFloat(strings.TrimPrefix(node.Value, "+"), 64)
			lower := strings.ToLower(strings.TrimLeft(node.Value, "+-"))
			if lower == ".nan" || lower == ".inf" || (err == nil && (math.IsNaN(f) || math.IsInf(f, 0))) {
				return fmt.Errorf("line %d: %s: NaN and Inf are not valid JSON numbers", node.Line, field)
			}
		}
	}
	return nil
}

func isNull(node *yaml.Node) bool { return node.ShortTag() == "!!null" }

// resolveAlias returns the node that node stands for.
func resolveAlias(node *yaml.Node) *yaml.Node {
	if node.Kind == yaml.AliasNode {
		return node.Alias
	}
	return node
}

func (c *Config) applyDefaults() {
	if c.Source.Type == "http" {
		if c.Source.Method == "" {
			if c.Source.Form != nil || c.Source.JSON != nil {
				c.Source.Method = "POST"
			} else {
				c.Source.Method = "GET"
			}
		}
		if c.Source.Auth != nil {
			if c.Source.Auth.RedirectURL == "" {
				c.Source.Auth.RedirectURL = defaultRedirectURL
			}
			if c.Source.Auth.ClientAuth == "" {
				c.Source.Auth.ClientAuth = defaultClientAuth
			}
		}
	}
	if c.Transform.Type == "" {
		c.Transform.Type = defaultTransformType
	}
	defaultTimeout(&c.Source.Timeout, DefaultSourceTimeout)
	defaultTimeout(&c.Transform.Timeout, DefaultTransformTimeout)
	defaultTimeout(&c.Render.Timeout, DefaultRenderTimeout)
	if c.Encode.BitDepth == nil {
		depth := defaultBitDepth
		c.Encode.BitDepth = &depth
	}
	if c.Encode.Dithering == "" {
		c.Encode.Dithering = defaultDithering
	}
	if c.Encode.Overflow == "" {
		c.Encode.Overflow = defaultOverflow
	}
}

func defaultTimeout(timeout **Duration, fallback time.Duration) {
	if *timeout == nil {
		*timeout = &Duration{fallback}
	}
}
