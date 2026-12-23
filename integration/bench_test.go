package integration

import (
	"context"
	"os"
	"testing"

	"github.com/mikelorant/imprint/internal/compose"
	"github.com/mikelorant/imprint/internal/render"
	"github.com/mikelorant/imprint/internal/transform"
)

// BenchmarkWeightRender times composing and rendering the weight package,
// without PNG encoding. `task measure` runs it.
func BenchmarkWeightRender(b *testing.B) {
	loc := weightLocation(b)
	composer, err := compose.NewHTMLTemplate(weightDir, "index.html", true, weightRenderTimeout, loc)
	if err != nil {
		b.Fatal(err)
	}
	raw, err := os.ReadFile(weightInput)
	if err != nil {
		b.Fatal(err)
	}
	rawData, err := transform.DecodeJSON(raw)
	if err != nil {
		b.Fatal(err)
	}
	rctx := compose.RenderContext{
		GeneratedAt: weightGenTime(b).Unix(),
		Timezone:    weightTimezone,
		Width:       800,
		Height:      480,
	}
	renderer := &render.WebEngine{}
	for b.Loop() {
		doc, err := composer.Compose(context.Background(), rawData, rctx)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := renderer.Render(context.Background(), doc); err != nil {
			b.Fatal(err)
		}
	}
}
