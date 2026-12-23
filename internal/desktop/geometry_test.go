package desktop

import "testing"

func TestLogicalSizesAndDockedShape(t *testing.T) {
	area := Rect{X: 0, Y: 0, W: 1920, H: 1040}
	cur := Rect{X: 1648, Y: 120, W: 272, H: 106}

	if w, h := logicalSize(nil, true, false); w != 560 || h != 660 {
		t.Fatalf("expanded size = %vx%v", w, h)
	}
	if w, h := logicalSize(nil, false, true); w != 216 || h != 62 {
		t.Fatalf("mini size = %vx%v", w, h)
	}

	top := "top"
	if w, h := logicalSize(&top, false, true); w != 336 || h != 56 {
		t.Fatalf("top mini logical size = %vx%v, want 336x56", w, h)
	}
	// 贴顶刘海：窗口高度减去顶部 inset（12），贴住工作区顶边 y=0，水平方向跟随锚点
	s := shapeBoundsCalc(&top, Rect{X: 784, Y: 0, W: 336, H: 44}, area, 1.0, false, true)
	if s.X != 784 || s.Y != 0 || s.W != 336 || s.H != 44 {
		t.Fatalf("top notch shape = %+v, want {784 0 336 44}", s)
	}

	left := "left"
	sl := shapeBoundsCalc(&left, cur, area, 1.0, false, true)
	if sl.X != -12 || sl.W != 216 || sl.H != 62 {
		t.Fatalf("left mini shape = %+v", sl)
	}

	right := "right"
	sr := shapeBoundsCalc(&right, cur, area, 1.0, true, false)
	// 右侧展开：x = 1920 - 560 + 12 = 1372，不会被推出屏幕
	if sr.X != 1372 || sr.W != 560 || sr.Y != 120 {
		t.Fatalf("right expanded shape = %+v, want {1372 120 560 660}", sr)
	}
}

func TestFreeDragAndClamp(t *testing.T) {
	area := Rect{X: 0, Y: 0, W: 1920, H: 1040}
	exp := freeDragTarget(Rect{X: 400, Y: 200, W: 560, H: 660}, area, 1.0, ExpandedW, ExpandedH)
	if exp.W != 560 || exp.H != 660 {
		t.Fatalf("free drag expanded size = %+v", exp)
	}
	col := freeDragTarget(Rect{X: 500, Y: 200, W: 216, H: 62}, area, 1.0, CollapsedW, CollapsedH)
	if col.W != 272 || col.H != 106 {
		t.Fatalf("free drag collapsed size = %+v", col)
	}
	clamped := freeDragTarget(Rect{X: -900, Y: 99999, W: 216, H: 62}, area, 1.0, ExpandedW, ExpandedH)
	if clamped.X < -EdgeInset || clamped.Y != area.Y+area.H-ExpandedH {
		t.Fatalf("free drag clamp = %+v", clamped)
	}
}

func TestEaseOutBackEndPoints(t *testing.T) {
	if easeOutBack(0) < -0.0001 || easeOutBack(0) > 0.0001 {
		t.Fatalf("easeOutBack(0) should be ~0, got %v", easeOutBack(0))
	}
	v := easeOutBack(1)
	if v < 0.9999 || v > 1.0001 {
		t.Fatalf("easeOutBack(1) should be 1, got %v", v)
	}
}
