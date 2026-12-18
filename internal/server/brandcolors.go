package server

import (
	"math"
	"strconv"
	"strings"
)

// BrandColor is one entry of the fixed colour lists offered for tags and
// drawers. The Lucio brand system lets people pick these colours only from a
// fixed list of brand tokens: no free picker, and never the semantic state
// colours (moss, info, cinnabar), which mean success, information and danger.
type BrandColor struct {
	Name string
	Hex  string
}

// Brand ink colours for labels set on a user colour.
const (
	inkGraphite = "#111114"
	inkPaper    = "#F3F1EC"
)

// tagColors are the colours a tag can take. Beam is left out because tags sit
// on paper in the light theme, where a beam fill is invisible.
var tagColors = []BrandColor{
	{"Paper 3", "#D9D6CD"},
	{"Ash light", "#A6A9B3"},
	{"Steel", "#8A94A6"},
	{"Ash", "#666A74"},
	{"Steel deep", "#3F4B60"},
	{"Beam deep", "#5E5238"},
	{"Ash dark", "#43464F"},
}

// drawerColors are the colours a drawer front can take. Drawers sit in the
// graphite cabinet in both themes, so beam is allowed here.
var drawerColors = []BrandColor{
	{"Beam", "#FFF3CF"},
	{"Paper 2", "#E9E6DF"},
	{"Ash light", "#A6A9B3"},
	{"Steel", "#8A94A6"},
	{"Ash", "#666A74"},
	{"Steel deep", "#3F4B60"},
	{"Beam deep", "#5E5238"},
	{"Ash dark", "#43464F"},
}

// parseHex reads #RRGGBB (or #RGB) into 0..1 channels.
func parseHex(hex string) (r, g, b float64, ok bool) {
	h := strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	if len(h) != 6 {
		return 0, 0, 0, false
	}
	v, err := strconv.ParseUint(h, 16, 32)
	if err != nil {
		return 0, 0, 0, false
	}
	return float64(v>>16&0xff) / 255, float64(v>>8&0xff) / 255, float64(v&0xff) / 255, true
}

func relLuminance(hex string) (float64, bool) {
	r, g, b, ok := parseHex(hex)
	if !ok {
		return 0, false
	}
	lin := func(c float64) float64 {
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(b), true
}

func contrastRatio(a, b string) float64 {
	la, _ := relLuminance(a)
	lb, _ := relLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// inkFor returns the label colour for text set on bg: graphite or paper,
// whichever contrasts more (the brand's on-colour rule). Unknown values get
// graphite.
func inkFor(bg string) string {
	if _, ok := relLuminance(bg); !ok {
		return inkGraphite
	}
	if contrastRatio(bg, inkPaper) > contrastRatio(bg, inkGraphite) {
		return inkPaper
	}
	return inkGraphite
}

func sameColor(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func isTagColor(hex string) bool {
	for _, c := range tagColors {
		if sameColor(c.Hex, hex) {
			return true
		}
	}
	return false
}

func init() {
	templateFuncs["inkFor"] = inkFor
	templateFuncs["tagColors"] = func() []BrandColor { return tagColors }
	templateFuncs["drawerColors"] = func() []BrandColor { return drawerColors }
	templateFuncs["isTagColor"] = isTagColor
	templateFuncs["sameColor"] = sameColor
}
