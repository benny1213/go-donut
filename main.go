package main

import (
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	thetaSpacing   = 0.07
	phiSpacing     = 0.02
	r1             = 1.0
	r2             = 2.0
	k2             = 5.0
	defaultCols    = 80
	defaultRows    = 24
	defaultAspect  = 2.0
	luminanceChars = ".,-~:;=!*#$@"
)

// WindowSize holds character grid dimensions and optional pixel dimensions.
type WindowSize struct {
	Cols   int
	Rows   int
	Xpixel int
	Ypixel int
	IsTTY  bool
}

type thetaStep struct {
	cosTheta float64
	sinTheta float64
	circleX  float64
	circleY  float64
}

type phiStep struct {
	cosPhi float64
	sinPhi float64
}

// Renderer renders 3D ASCII torus frames with precomputed trigonometry and zero per-frame heap allocations.
type Renderer struct {
	cols       int
	rows       int
	cellAspect float64
	k1X        float64
	k1Y        float64
	thetas     []thetaStep
	phis       []phiStep
	zbuf       []float64
	frameBuf   []byte
}

func detectWindowSize(fd int) WindowSize {
	winSize, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
	if err != nil || winSize == nil || winSize.Col == 0 || winSize.Row == 0 {
		return WindowSize{
			Cols:  defaultCols,
			Rows:  defaultRows,
			IsTTY: false,
		}
	}
	return WindowSize{
		Cols:   int(winSize.Col),
		Rows:   int(winSize.Row),
		Xpixel: int(winSize.Xpixel),
		Ypixel: int(winSize.Ypixel),
		IsTTY:  true,
	}
}

func computeCellAspect(ws WindowSize) float64 {
	if ws.Xpixel > 0 && ws.Ypixel > 0 && ws.Cols > 0 && ws.Rows > 0 {
		cellW := float64(ws.Xpixel) / float64(ws.Cols)
		cellH := float64(ws.Ypixel) / float64(ws.Rows)
		if cellW > 0 && cellH > 0 {
			aspect := cellH / cellW
			if !math.IsNaN(aspect) && !math.IsInf(aspect, 0) {
				if aspect < 1.0 {
					return 1.0
				}
				if aspect > 4.0 {
					return 4.0
				}
				return aspect
			}
		}
	}
	return defaultAspect
}

func NewRenderer(ws WindowSize) *Renderer {
	var thetas []thetaStep
	for theta := 0.0; theta < 2*math.Pi; theta += thetaSpacing {
		ct := math.Cos(theta)
		st := math.Sin(theta)
		thetas = append(thetas, thetaStep{
			cosTheta: ct,
			sinTheta: st,
			circleX:  r2 + r1*ct,
			circleY:  r1 * st,
		})
	}

	var phis []phiStep
	for phi := 0.0; phi < 2*math.Pi; phi += phiSpacing {
		phis = append(phis, phiStep{
			cosPhi: math.Cos(phi),
			sinPhi: math.Sin(phi),
		})
	}

	r := &Renderer{
		thetas: thetas,
		phis:   phis,
	}
	r.Resize(ws)
	return r
}

// Resize updates projection constants and grows internal buffers only if terminal dimensions expanded.
func (r *Renderer) Resize(ws WindowSize) {
	cols := ws.Cols
	rows := ws.Rows
	if cols <= 0 {
		cols = defaultCols
	}
	if rows <= 0 {
		rows = defaultRows
	}

	aspect := computeCellAspect(ws)
	effectiveRows := math.Min(float64(rows), float64(cols)/aspect)
	k1Y := effectiveRows * k2 * 3.0 / (8.0 * (r1 + r2))
	k1X := k1Y * aspect

	r.cols = cols
	r.rows = rows
	r.cellAspect = aspect
	r.k1X = k1X
	r.k1Y = k1Y

	cells := cols * rows
	if cap(r.zbuf) < cells {
		r.zbuf = make([]float64, cells)
	} else {
		r.zbuf = r.zbuf[:cells]
	}

	// Cursor-home "\x1b[H" (3 bytes) + rows*cols characters + (rows-1) newlines.
	bufLen := 3 + cells
	if rows > 1 {
		bufLen += rows - 1
	}
	if cap(r.frameBuf) < bufLen {
		r.frameBuf = make([]byte, bufLen)
	} else {
		r.frameBuf = r.frameBuf[:bufLen]
	}
}

func luminanceChar(L float64) byte {
	idx := int(L * 8.0)
	if idx < 0 {
		idx = 0
	} else if idx >= len(luminanceChars) {
		idx = len(luminanceChars) - 1
	}
	return luminanceChars[idx]
}

// RenderFrame projects the torus at angles (A, B) into the internal frame buffer and writes it in a single syscall.
func (r *Renderer) RenderFrame(w io.Writer, A, B float64) error {
	for i := range r.zbuf {
		r.zbuf[i] = 0
	}

	// Initialize frame header ("\x1b[H") and blank lines with '\n' separators.
	r.frameBuf[0] = '\x1b'
	r.frameBuf[1] = '['
	r.frameBuf[2] = 'H'
	stride := r.cols + 1
	for row := 0; row < r.rows; row++ {
		rowStart := 3 + row*stride
		rowSlice := r.frameBuf[rowStart : rowStart+r.cols]
		for i := range rowSlice {
			rowSlice[i] = ' '
		}
		if row < r.rows-1 {
			r.frameBuf[rowStart+r.cols] = '\n'
		}
	}

	cosA, sinA := math.Cos(A), math.Sin(A)
	cosB, sinB := math.Cos(B), math.Sin(B)
	halfCols := float64(r.cols) * 0.5
	halfRows := float64(r.rows) * 0.5

	for _, t := range r.thetas {
		cosAcircleY := cosA * t.circleY
		circleYsinA := t.circleY * sinA
		cosAsinTheta := cosA * t.sinTheta
		sinAsinTheta := sinA * t.sinTheta

		for _, p := range r.phis {
			x := t.circleX*(cosB*p.cosPhi+sinA*sinB*p.sinPhi) - cosAcircleY*sinB
			y := t.circleX*(p.cosPhi*sinB-cosB*sinA*p.sinPhi) + cosAcircleY*cosB
			z := k2 + cosA*t.circleX*p.sinPhi + circleYsinA
			if z <= 0 {
				continue
			}

			ooz := 1.0 / z
			xp := int(halfCols + r.k1X*ooz*x)
			yp := int(halfRows - r.k1Y*ooz*y)

			if xp < 0 || xp >= r.cols || yp < 0 || yp >= r.rows {
				continue
			}

			L := p.cosPhi*t.cosTheta*sinB - cosA*t.cosTheta*p.sinPhi - sinAsinTheta + cosB*(cosAsinTheta-t.cosTheta*sinA*p.sinPhi)
			if L <= 0 {
				continue
			}

			cellIdx := yp*r.cols + xp
			if ooz > r.zbuf[cellIdx] {
				r.zbuf[cellIdx] = ooz
				r.frameBuf[3+yp*stride+xp] = luminanceChar(L)
			}
		}
	}

	_, err := w.Write(r.frameBuf)
	return err
}

func run(w io.Writer, maxFrames int, fps float64, width, height int, stopCh <-chan os.Signal, resizeCh <-chan os.Signal) error {
	ws := detectWindowSize(int(os.Stdout.Fd()))
	if width > 0 {
		ws.Cols = width
	}
	if height > 0 {
		ws.Rows = height
	}

	renderer := NewRenderer(ws)

	var wsMu sync.Mutex
	currentWS := ws
	hasPendingResize := false

	if resizeCh != nil && width <= 0 && height <= 0 {
		go func() {
			for range resizeCh {
				updated := detectWindowSize(int(os.Stdout.Fd()))
				wsMu.Lock()
				currentWS = updated
				hasPendingResize = true
				wsMu.Unlock()
			}
		}()
	}

	if ws.IsTTY {
		_, _ = io.WriteString(w, "\x1b[2J\x1b[?25l")
		defer func() {
			_, _ = io.WriteString(w, "\x1b[?25h\n")
		}()
	}

	var frameDelay time.Duration
	if fps > 0 {
		frameDelay = time.Duration(float64(time.Second) / fps)
	}

	A := 0.0
	B := 90.0
	for frame := 0; maxFrames <= 0 || frame < maxFrames; frame++ {
		wsMu.Lock()
		if hasPendingResize {
			renderer.Resize(currentWS)
			hasPendingResize = false
		}
		wsMu.Unlock()

		if err := renderer.RenderFrame(w, A, B); err != nil {
			return err
		}

		A += 0.1
		B += 0.1

		if maxFrames > 0 && frame+1 >= maxFrames {
			break
		}

		if frameDelay > 0 {
			select {
			case <-stopCh:
				return nil
			case <-time.After(frameDelay):
			}
		} else {
			select {
			case <-stopCh:
				return nil
			default:
			}
		}
	}

	return nil
}

func main() {
	frames := flag.Int("frames", 0, "number of frames to render before exiting (0 = infinite)")
	fps := flag.Float64("fps", 20, "target frames per second (<= 0 disables frame sleep)")
	width := flag.Int("width", 0, "override terminal width in columns (0 = auto-detect)")
	height := flag.Int("height", 0, "override terminal height in rows (0 = auto-detect)")
	flag.Parse()

	stopCh := make(chan os.Signal, 1)
	signal.Notify(stopCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stopCh)

	resizeCh := make(chan os.Signal, 1)
	signal.Notify(resizeCh, syscall.SIGWINCH)
	defer signal.Stop(resizeCh)

	if err := run(os.Stdout, *frames, *fps, *width, *height, stopCh, resizeCh); err != nil {
		fmt.Fprintln(os.Stderr, "render error:", err)
		os.Exit(1)
	}
}
