package generatedfile

import (
	"bytes"
	"encoding/xml"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

const svgNamespace = "http://www.w3.org/2000/svg"

var localPaint = regexp.MustCompile(`^url\(#[A-Za-z_][A-Za-z0-9_.:-]*\)$`)

// staticSVG accepts a bounded subset for downloadable vector diagrams. This
// is not a browser sanitizer: keep the plain-text and attachment policies.
func staticSVG(data []byte) bool {
	if len(data) > 1<<20 || !utf8.Valid(data) {
		return false
	}
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	depth, elements := 0, 0
	for {
		atStart := dec.InputOffset() == 0
		token, err := dec.Token()
		if err == io.EOF {
			return depth == 0 && elements > 1
		}
		if err != nil {
			return false
		}
		switch v := token.(type) {
		case xml.StartElement:
			if v.Name.Space != svgNamespace || (depth == 0 && (elements != 0 || v.Name.Local != "svg")) {
				return false
			}
			switch v.Name.Local {
			case "svg", "title", "desc", "g", "defs", "marker", "clipPath", "mask",
				"linearGradient", "radialGradient", "stop", "rect", "circle", "ellipse",
				"line", "polyline", "polygon", "path", "text", "tspan":
			default:
				return false
			}
			depth++
			elements++
			if depth > 64 || elements > 20000 || len(v.Attr) > 128 {
				return false
			}
			seen := make(map[xml.Name]bool, len(v.Attr))
			for _, attr := range v.Attr {
				if seen[attr.Name] || !staticSVGAttribute(attr) {
					return false
				}
				seen[attr.Name] = true
			}
		case xml.EndElement:
			depth--
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(v)) != 0 {
				return false
			}
		case xml.Comment:
			continue
		case xml.ProcInst:
			if !atStart || v.Target != "xml" {
				return false
			}
		default:
			return false // No DTDs, entities or external stylesheets.
		}
	}
}

func staticSVGAttribute(a xml.Attr) bool {
	if a.Name.Space != "" {
		return a.Name.Space == "http://www.w3.org/XML/1998/namespace" && a.Name.Local == "space" ||
			a.Name.Space == "xmlns" && a.Name.Local == "xlink" && a.Value == "http://www.w3.org/1999/xlink"
	}
	switch a.Name.Local {
	case "xmlns":
		return a.Value == svgNamespace
	case "viewBox", "version", "width", "height", "id", "role", "aria-label", "aria-labelledby",
		"preserveAspectRatio", "x", "y", "x1", "x2", "y1", "y2", "dx", "dy", "cx", "cy", "r", "rx", "ry",
		"d", "points", "pathLength", "transform", "rotate", "textLength", "lengthAdjust", "refX", "refY",
		"markerWidth", "markerHeight", "markerUnits", "orient", "offset", "gradientUnits", "gradientTransform",
		"fx", "fy", "spreadMethod", "clipPathUnits", "maskUnits", "maskContentUnits", "opacity",
		"stroke-width", "stroke-linecap", "stroke-linejoin", "stroke-dasharray", "stroke-dashoffset",
		"stroke-miterlimit", "stroke-opacity", "fill-rule", "fill-opacity", "clip-rule", "stop-opacity",
		"font-family", "font-size", "font-style", "font-weight", "letter-spacing", "word-spacing",
		"text-anchor", "dominant-baseline", "alignment-baseline", "baseline-shift", "writing-mode",
		"vector-effect", "shape-rendering", "text-rendering":
		return true
	case "fill", "stroke", "color", "stop-color", "marker-start", "marker-mid", "marker-end", "clip-path", "mask":
		v := strings.TrimSpace(a.Value)
		return localPaint.MatchString(v) || !strings.ContainsAny(v, "()\\/:@")
	}
	return false
}
