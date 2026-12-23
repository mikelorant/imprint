package compose

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var testContext = RenderContext{GeneratedAt: 1798000000, Timezone: "Australia/Sydney", Width: 800, Height: 480}

// writePackage returns a package root holding source as index.html.
func writePackage(t *testing.T, source string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "index.html"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func newTemplate(t *testing.T, source string) *HTMLTemplate {
	t.Helper()
	tmpl, err := NewHTMLTemplate(writePackage(t, source), "index.html", true, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tmpl
}

func composeHTML(t *testing.T, source string, data any) string {
	t.Helper()
	doc, err := newTemplate(t, source).Compose(t.Context(), data, testContext)
	if err != nil {
		t.Fatal(err)
	}
	return string(doc.HTML)
}

func TestHTMLTemplateComposeDocument(t *testing.T) {
	root := writePackage(t, `<h1>{{.Data.title}}</h1><p>{{.Context.Width}}x{{.Context.Height}}</p><script>var c = {{.Context}};</script>`)
	loc := time.FixedZone("test", 3600)
	tmpl, err := NewHTMLTemplate(root, "index.html", true, 3*time.Second, loc)
	if err != nil {
		t.Fatal(err)
	}
	got, err := tmpl.Compose(t.Context(), map[string]any{"title": "a < b"}, testContext)
	if err != nil {
		t.Fatal(err)
	}
	want := Document{
		HTML:       []byte(`<h1>a &lt; b</h1><p>800x480</p><script>var c = {"generatedAt":1798000000,"timezone":"Australia/Sydney","width":800,"height":480};</script>`),
		Root:       root,
		BasePath:   "index.html",
		Width:      800,
		Height:     480,
		JavaScript: true,
		Timeout:    3 * time.Second,
		Location:   loc,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Compose =\n%+v\nHTML %s\nwant\n%+v\nHTML %s", got, got.HTML, want, want.HTML)
	}
}

func TestHTMLTemplateComposeNumbers(t *testing.T) {
	huge, ok := new(big.Int).SetString("123456789012345678901234567890", 10)
	if !ok {
		t.Fatal("bad big.Int literal")
	}
	data := map[string]any{
		"decimal": json.Number("81.50"),
		"big":     huge,
		"list":    []any{json.Number("1"), 2, 2.5},
	}
	got := composeHTML(t, `<p>{{.Data.decimal}}</p><script>f({{.Data.decimal}},{{.Data.big}},{{.Data.list}},{{index .Data.list 0}});</script>`, data)
	want := `<p>81.50</p><script>f( 81.50 , 123456789012345678901234567890 ,[1,2,2.5], 1 );</script>`
	if got != want {
		t.Errorf("HTML = %s, want %s", got, want)
	}
	if _, ok := data["decimal"].(json.Number); !ok {
		t.Errorf("input was modified: decimal is %T", data["decimal"])
	}
	if _, ok := data["list"].([]any)[0].(json.Number); !ok {
		t.Errorf("input was modified: list[0] is %T", data["list"].([]any)[0])
	}
}

func TestHTMLTemplateComposeTopLevelNumber(t *testing.T) {
	got := composeHTML(t, `<script>f({{.Data}});</script>`, json.Number("7"))
	if want := `<script>f( 7 );</script>`; got != want {
		t.Errorf("HTML = %s, want %s", got, want)
	}
}

func TestHTMLTemplateComposeEscapesScript(t *testing.T) {
	const hostile = `</script><script>alert(1)//`
	got := composeHTML(t, `<script>var s = {{.Data.s}}; var o = {{.Data}};</script>`, map[string]any{"s": hostile})
	if strings.Count(got, "<script") != 1 || strings.Count(got, "</script") != 1 {
		t.Errorf("hostile string broke out of its script: %s", got)
	}
}

func TestHTMLTemplateComposeFails(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	narrow, short := testContext, testContext
	narrow.Width = 0
	short.Height = -1

	tests := []struct {
		name   string
		source string
		ctx    context.Context
		data   any
		rctx   RenderContext
		want   string
	}{
		{"missing data key", `{{.Data.absent}}`, t.Context(), map[string]any{}, testContext, "absent"},
		{"missing data key in script", `<script>{{.Data.absent}}</script>`, t.Context(), map[string]any{}, testContext, "absent"},
		{"missing context field", `{{.Context.Absent}}`, t.Context(), nil, testContext, "Absent"},
		{"canceled context", `ok`, canceled, nil, testContext, context.Canceled.Error()},
		{"zero width", `ok`, t.Context(), nil, narrow, "not positive"},
		{"negative height", `ok`, t.Context(), nil, short, "not positive"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := newTemplate(t, test.source).Compose(test.ctx, test.data, test.rctx)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("error = %v, want one containing %q", err, test.want)
			}
		})
	}
}

func TestNewHTMLTemplateFails(t *testing.T) {
	outside := writePackage(t, "outside")
	root := filepath.Join(outside, "package")
	if err := os.MkdirAll(filepath.Join(root, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "syntax.html"), []byte("{{.Data"), 0o600); err != nil {
		t.Fatal(err)
	}
	large, err := os.Create(filepath.Join(root, "large.html"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(large.Truncate(maxTemplateBytes+1), large.Close()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "index.html"), filepath.Join(root, "link.html")); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name, path, want string
	}{
		{"syntax error", "syntax.html", "unclosed action"},
		{"directory", "dir", "not a regular file"},
		{"over size limit", "large.html", "larger than"},
		{"parent escape", "../index.html", "escapes"},
		{"absolute path", filepath.Join(outside, "index.html"), "escapes"},
		{"symlink escape", "link.html", "escapes"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := NewHTMLTemplate(root, test.path, true, time.Second, nil)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("error = %v, want one containing %q", err, test.want)
			}
		})
	}
}

func TestNewHTMLTemplateMissingFile(t *testing.T) {
	_, err := NewHTMLTemplate(t.TempDir(), "absent.html", true, time.Second, nil)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error = %v, want fs.ErrNotExist", err)
	}
}
