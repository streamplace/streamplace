package media

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"io"
	"math"
	"sort"
	"time"
)

// GIFEncoder accumulates video frames and encodes them as an animated GIF.
type GIFEncoder struct {
	// LoopCount controls GIF animation looping: 0 loops forever, -1 plays once,
	// and N > 0 loops N+1 times.
	LoopCount int

	width  int
	height int
	frames []*image.Paletted
	delays []int
}

// AddFrame quantizes img to an up-to-256-color palette (if not already paletted)
// and appends it with the given frame display duration.
func (e *GIFEncoder) AddFrame(img image.Image, delay time.Duration) error {
	if img == nil {
		return fmt.Errorf("gif encoder: nil image")
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || w > math.MaxUint16 || h > math.MaxUint16 {
		return fmt.Errorf("gif encoder: invalid dimensions %dx%d", w, h)
	}
	if len(e.frames) == 0 {
		e.width, e.height = w, h
	} else if w != e.width || h != e.height {
		return fmt.Errorf("gif encoder: frame dimensions %dx%d do not match %dx%d", w, h, e.width, e.height)
	}

	paletted, ok := img.(*image.Paletted)
	if !ok {
		pal := medianCutPalette(img, 256)
		paletted = image.NewPaletted(image.Rect(0, 0, w, h), pal)
		draw.FloydSteinberg.Draw(paletted, paletted.Bounds(), img, b.Min)
	} else if paletted.Rect.Min != (image.Point{}) {
		dst := image.NewPaletted(image.Rect(0, 0, w, h), paletted.Palette)
		draw.Draw(dst, dst.Bounds(), paletted, b.Min, draw.Src)
		paletted = dst
	}

	cs := int((delay + 5*time.Millisecond) / (10 * time.Millisecond))
	if delay > 0 && cs == 0 {
		cs = 1
	}
	if cs < 0 {
		cs = 0
	}

	e.frames = append(e.frames, paletted)
	e.delays = append(e.delays, cs)
	return nil
}

// AddRGBA appends a packed 8-bit RGBA frame (4 bytes per pixel, tightly packed rows).
func (e *GIFEncoder) AddRGBA(rgba []byte, width, height int, delay time.Duration) error {
	if width <= 0 || height <= 0 || width > math.MaxUint16 || height > math.MaxUint16 {
		return fmt.Errorf("gif encoder: invalid dimensions %dx%d", width, height)
	}
	if width > math.MaxInt/4 || height > math.MaxInt/(width*4) {
		return fmt.Errorf("gif encoder: dimensions %dx%d overflow buffer size", width, height)
	}
	want := width * height * 4
	if len(rgba) < want {
		return fmt.Errorf("gif encoder: rgba buffer too short: got %d bytes, want %d", len(rgba), want)
	}
	img := &image.RGBA{
		Pix:    rgba[:want],
		Stride: width * 4,
		Rect:   image.Rect(0, 0, width, height),
	}
	return e.AddFrame(img, delay)
}

// Encode writes the accumulated frames as an animated GIF to w.
func (e *GIFEncoder) Encode(w io.Writer) error {
	if len(e.frames) == 0 {
		return fmt.Errorf("gif encoder: no frames to encode")
	}
	return gif.EncodeAll(w, &gif.GIF{
		Image:     e.frames,
		Delay:     e.delays,
		LoopCount: e.LoopCount,
		Config: image.Config{
			ColorModel: e.frames[0].Palette,
			Width:      e.width,
			Height:     e.height,
		},
	})
}

type rgbPixel struct{ r, g, b uint8 }

// medianCutPalette builds a palette of at most maxColors from img using median-cut.
func medianCutPalette(img image.Image, maxColors int) color.Palette {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	// Subsample large frames so palette building stays fast while keeping full coverage.
	step := 1
	for (w/step)*(h/step) > 65536 {
		step++
	}
	pixels := make([]rgbPixel, 0, ((w+step-1)/step)*((h+step-1)/step))
	if rgba, ok := img.(*image.RGBA); ok {
		for y := b.Min.Y; y < b.Max.Y; y += step {
			rowOff := (y - rgba.Rect.Min.Y) * rgba.Stride
			for x := b.Min.X; x < b.Max.X; x += step {
				off := rowOff + (x-rgba.Rect.Min.X)*4
				pixels = append(pixels, rgbPixel{rgba.Pix[off], rgba.Pix[off+1], rgba.Pix[off+2]})
			}
		}
	} else {
		for y := b.Min.Y; y < b.Max.Y; y += step {
			for x := b.Min.X; x < b.Max.X; x += step {
				r, g, bl, _ := img.At(x, y).RGBA()
				pixels = append(pixels, rgbPixel{uint8(r >> 8), uint8(g >> 8), uint8(bl >> 8)})
			}
		}
	}
	if len(pixels) == 0 {
		return color.Palette{color.Black}
	}

	type bucket struct {
		pix []rgbPixel
		rng int
		ch  int
	}
	makeBucket := func(pix []rgbPixel) bucket {
		minR, maxR := pix[0].r, pix[0].r
		minG, maxG := pix[0].g, pix[0].g
		minB, maxB := pix[0].b, pix[0].b
		for _, p := range pix[1:] {
			if p.r < minR {
				minR = p.r
			} else if p.r > maxR {
				maxR = p.r
			}
			if p.g < minG {
				minG = p.g
			} else if p.g > maxG {
				maxG = p.g
			}
			if p.b < minB {
				minB = p.b
			} else if p.b > maxB {
				maxB = p.b
			}
		}
		rr, rg, rb := int(maxR-minR), int(maxG-minG), int(maxB-minB)
		ch, rng := 0, rr
		if rg > rng {
			ch, rng = 1, rg
		}
		if rb > rng {
			ch, rng = 2, rb
		}
		return bucket{pix: pix, rng: rng, ch: ch}
	}

	buckets := []bucket{makeBucket(pixels)}
	for len(buckets) < maxColors {
		best := -1
		bestRng := 0
		for i, bk := range buckets {
			if len(bk.pix) > 1 && bk.rng > bestRng {
				best = i
				bestRng = bk.rng
			}
		}
		if best < 0 {
			break
		}
		bk := buckets[best]
		sort.Slice(bk.pix, func(i, j int) bool {
			switch bk.ch {
			case 0:
				return bk.pix[i].r < bk.pix[j].r
			case 1:
				return bk.pix[i].g < bk.pix[j].g
			default:
				return bk.pix[i].b < bk.pix[j].b
			}
		})
		mid := len(bk.pix) / 2
		buckets[best] = makeBucket(bk.pix[:mid])
		buckets = append(buckets, makeBucket(bk.pix[mid:]))
	}

	pal := make(color.Palette, len(buckets))
	for i, bk := range buckets {
		var sr, sg, sb uint64
		for _, p := range bk.pix {
			sr += uint64(p.r)
			sg += uint64(p.g)
			sb += uint64(p.b)
		}
		n := uint64(len(bk.pix))
		pal[i] = color.RGBA{R: uint8(sr / n), G: uint8(sg / n), B: uint8(sb / n), A: 255}
	}
	return pal
}
