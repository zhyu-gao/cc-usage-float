package desktop

import "math"

const (
	CollapsedW, CollapsedH = 272, 106
	ExpandedW, ExpandedH   = 560, 660
	MiniW, MiniH           = 216, 62
	MiniTopW, MiniTopH     = 336, 56
	MinVisible             = 60
	EdgeInset              = 12
	SnapDistance           = 32
)

// Rect 是物理像素矩形。
type Rect struct {
	X, Y, W, H int
}

func logicalSize(edge *string, expanded, mini bool) (float64, float64) {
	if expanded {
		return ExpandedW, ExpandedH
	}
	if mini {
		if edge != nil && *edge == "top" {
			return MiniTopW, MiniTopH
		}
		return MiniW, MiniH
	}
	return CollapsedW, CollapsedH
}

func clampY(y, h int, area Rect) int {
	maxY := area.Y + area.H - h
	if area.Y > maxY {
		maxY = area.Y
	}
	if y < area.Y {
		return area.Y
	}
	if y > maxY {
		return maxY
	}
	return y
}

func clampX(x, w int, area Rect, inset int) int {
	// 与 Rust (area.x - inset).max((area.x + area.w - w + inset).min(x)) 完全等价
	lo := area.X - inset
	hi := area.X + area.W - w + inset
	v := x
	if v > hi {
		v = hi
	}
	if v < lo {
		return lo
	}
	return v
}

func freeDragTarget(cur Rect, area Rect, scale, lw, lh float64) Rect {
	w := int(math.Round(lw * scale))
	h := int(math.Round(lh * scale))
	inset := int(math.Round(float64(EdgeInset) * scale))
	return Rect{
		X: clampX(cur.X, w, area, inset),
		Y: clampY(cur.Y, h, area),
		W: w,
		H: h,
	}
}

func edgeX(edge *string, w int, area Rect, inset int) (int, bool) {
	if edge == nil {
		return 0, false
	}
	switch *edge {
	case "left":
		return area.X - inset, true
	case "right":
		return area.X + area.W - w + inset, true
	}
	return 0, false
}

func shapeBoundsCalc(edge *string, cur, area Rect, scale float64, expanded, mini bool) Rect {
	inset := int(math.Round(float64(EdgeInset) * scale))
	lw, lh := logicalSize(edge, expanded, mini)
	tw := int(math.Round(lw * scale))
	th := int(math.Round(lh * scale))

	edgeStr := ""
	if edge != nil {
		edgeStr = *edge
	}

	var x int
	if ax, ok := edgeX(edge, tw, area, inset); ok {
		x = ax
	} else if edgeStr == "top" {
		x = cur.X + cur.W/2 - tw/2
	} else {
		growLeft := cur.X+cur.W/2 > area.X+area.W/2
		if growLeft {
			x = cur.X - (tw - cur.W)
		} else {
			x = cur.X
		}
	}

	topDocked := edgeStr == "top"
	height := th
	if topDocked {
		height = th - inset
	}
	var y int
	if topDocked {
		y = area.Y
	} else {
		y = clampY(cur.Y, height, area)
	}

	h := height
	if h < 1 {
		h = 1
	}
	return Rect{
		X: clampX(x, tw, area, inset),
		Y: y,
		W: tw,
		H: h,
	}
}

func easeOutBack(p float64) float64 {
	const s = 1.1
	q := p - 1.0
	return 1.0 + (s+1.0)*q*q*q + s*q*q
}

func lerpInt(a, b int, e float64) int {
	return int(math.Round(float64(a) + float64(b-a)*e))
}
