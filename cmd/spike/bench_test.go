package main

import (
	"context"
	"testing"
	"time"
)

// BenchmarkWeightRender times composing and rendering the weight package,
// without PNG encoding. `task measure` runs it.
func BenchmarkWeightRender(b *testing.B) {
	local := time.Local
	b.Cleanup(func() { time.Local = local })
	view, err := loadView(weightInput, weightGeneratedAt, weightTimezone, 800, 480)
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		_, err := render(context.Background(), renderOptions{
			Dir: weightDir, HTML: "index.html", Width: 800, Height: 480,
			Timeout: 30 * time.Second, View: view,
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}
