//go:build !ee

package prpreview

import (
	"strings"
	"testing"
)

func TestOSSLastLookPreviewSVGRendersCleanly(t *testing.T) {
	svg := SamplePluginPreviewSVG("lastlook", Options{})
	if !strings.Contains(svg, "<svg") || !strings.Contains(svg, "LastLook") {
		t.Fatalf("expected LastLook SVG output, got: %s", svg)
	}
}
