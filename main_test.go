package main

import (
	"bytes"
	"io"
	"math"
	"os"
	"strings"
	"testing"
)

func countVisibleTorusChars(frame []byte) int {
	// Strip leading "\x1b[H" cursor-home sequence.
	body := bytes.TrimPrefix(frame, []byte("\x1b[H"))
	count := 0
	for _, b := range body {
		if b != ' ' && b != '\n' {
			count++
		}
	}
	return count
}

func TestDetectWindowSizeNonTTYFallback(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe failed: %v", err)
	}
	defer r.Close()
	defer w.Close()

	ws := detectWindowSize(int(w.Fd()))
	if ws.IsTTY {
		t.Fatalf("expected pipe fd IsTTY=false, got true")
	}
	if ws.Cols != defaultCols || ws.Rows != defaultRows {
		t.Fatalf("expected fallback %dx%d, got %dx%d", defaultCols, defaultRows, ws.Cols, ws.Rows)
	}
}

func TestRenderZeroPixelWinsizeNotBlank(t *testing.T) {
	// Regression test: most POSIX terminals report Col/Row with Xpixel=0, Ypixel=0.
	// Previously float64(Col)/float64(0) produced +Inf and 0*+Inf = NaN, rendering 0 characters.
	zeroPixelWS := WindowSize{Cols: 80, Rows: 24, Xpixel: 0, Ypixel: 0}
	pixelWS := WindowSize{Cols: 80, Rows: 24, Xpixel: 640, Ypixel: 384} // cellW=8, cellH=16 => aspect=2.0

	rZero := NewRenderer(zeroPixelWS)
	rPixel := NewRenderer(pixelWS)

	var bufZero, bufPixel bytes.Buffer
	if err := rZero.RenderFrame(&bufZero, 0.3, 1.1); err != nil {
		t.Fatalf("RenderFrame (zero pixel) failed: %v", err)
	}
	if err := rPixel.RenderFrame(&bufPixel, 0.3, 1.1); err != nil {
		t.Fatalf("RenderFrame (pixel) failed: %v", err)
	}

	if !bytes.Equal(bufZero.Bytes(), bufPixel.Bytes()) {
		t.Fatalf("expected zero-pixel 80x24 projection to match 2:1 cell pixel projection")
	}

	visible := countVisibleTorusChars(bufZero.Bytes())
	if visible < 150 {
		t.Fatalf("expected non-blank torus with >=150 shaded cells, got %d", visible)
	}

	body := strings.TrimPrefix(bufZero.String(), "\x1b[H")
	lines := strings.Split(body, "\n")
	if len(lines) != 24 {
		t.Fatalf("expected 24 lines, got %d", len(lines))
	}
	for idx, line := range lines {
		if len(line) != 80 {
			t.Fatalf("expected line %d length 80, got %d", idx, len(line))
		}
	}
}

func TestLuminanceCharBoundsClamping(t *testing.T) {
	if got := luminanceChar(-5.0); got != '.' {
		t.Fatalf("expected negative luminance to clamp to '.', got %q", got)
	}
	if got := luminanceChar(0.0); got != '.' {
		t.Fatalf("expected zero luminance to map to '.', got %q", got)
	}
	if got := luminanceChar(math.Sqrt2); got != '@' {
		t.Fatalf("expected max theoretical luminance sqrt(2) to clamp to '@', got %q", got)
	}
	if got := luminanceChar(999.0); got != '@' {
		t.Fatalf("expected extreme luminance to clamp to '@', got %q", got)
	}
}

func TestMultiAngleRotationAndResize(t *testing.T) {
	r := NewRenderer(WindowSize{Cols: 100, Rows: 30})
	var prev []byte
	for step := 0; step < 12; step++ {
		var buf bytes.Buffer
		A := float64(step) * 0.25
		B := 90.0 + float64(step)*0.25
		if err := r.RenderFrame(&buf, A, B); err != nil {
			t.Fatalf("step %d RenderFrame failed: %v", step, err)
		}
		if visible := countVisibleTorusChars(buf.Bytes()); visible < 200 {
			t.Fatalf("step %d rendered too few torus cells: %d", step, visible)
		}
		if step > 0 && bytes.Equal(prev, buf.Bytes()) {
			t.Fatalf("step %d produced identical frame despite angle change", step)
		}
		prev = append(prev[:0], buf.Bytes()...)
	}

	// Verify dynamic terminal resize updates buffer dimensions cleanly.
	r.Resize(WindowSize{Cols: 40, Rows: 12})
	var smallBuf bytes.Buffer
	if err := r.RenderFrame(&smallBuf, 0.5, 1.2); err != nil {
		t.Fatalf("resized RenderFrame failed: %v", err)
	}
	lines := strings.Split(strings.TrimPrefix(smallBuf.String(), "\x1b[H"), "\n")
	if len(lines) != 12 || len(lines[0]) != 40 {
		t.Fatalf("expected resized frame 40x12, got %dx%d", len(lines[0]), len(lines))
	}
}

func TestRunHeadlessBoundedFrames(t *testing.T) {
	var out bytes.Buffer
	stopCh := make(chan os.Signal, 1)
	if err := run(&out, 3, 0, 60, 20, stopCh, nil); err != nil {
		t.Fatalf("run headless failed: %v", err)
	}
	frames := strings.Count(out.String(), "\x1b[H")
	if frames != 3 {
		t.Fatalf("expected 3 cursor-home frame headers, got %d", frames)
	}
}

func BenchmarkRenderFrame80x24(b *testing.B) {
	r := NewRenderer(WindowSize{Cols: 80, Rows: 24})
	b.ReportAllocs()
	b.ResetTimer()
	A, B := 0.0, 90.0
	for i := 0; i < b.N; i++ {
		_ = r.RenderFrame(io.Discard, A, B)
		A += 0.1
		B += 0.1
	}
}
